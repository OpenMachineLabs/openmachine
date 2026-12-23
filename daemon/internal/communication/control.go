package communication

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/local"
	"golang.org/x/term"
)

type setting struct {
	Team      string `json:"team"`
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
	Revision  string `json:"revision"`
}
type status struct {
	DeviceID  string    `json:"device_id"`
	Supported bool      `json:"supported"`
	Teams     []setting `json:"teams"`
	Error     string    `json:"error,omitempty"`
}

type settingRequest struct {
	Op       string `json:"op"`
	Team     string `json:"team"`
	Revision string `json:"revision"`
}

func (m *Service) status() status {
	s := status{Teams: []setting{}}
	if m == nil {
		return s
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s.DeviceID = m.device
	s.Supported = !m.disabled && (m.negotiated || len(m.prefs.Teams) > 0)
	live := m.live()
	for k, t := range m.teams {
		c, ok := m.prefs.Teams[k]
		s.Teams = append(s.Teams, setting{k, host.PlainText(t.Name), m.enabled(t), live && (!ok || c.On), t.Grant})
	}
	for k, c := range m.prefs.Teams {
		if _, ok := m.teams[k]; !ok && c.On {
			s.Teams = append(s.Teams, setting{k, c.Name, true, false, c.Grant})
		}
	}
	slices.SortFunc(s.Teams, func(a, b setting) int { return strings.Compare(a.Team, b.Team) })
	return s
}

func (m *Service) change(q settingRequest) error {
	if m == nil {
		return errors.New("AI messages are unavailable for this user")
	}
	m.mu.Lock()
	t := m.teams[q.Team]
	c, exists := m.prefs.Teams[q.Team]
	if t.Team == "" && exists {
		t = teamGrant{Team: q.Team, Membership: c.Membership, Name: c.Name, Grant: c.Grant}
	}
	if q.Revision == "" || q.Revision != t.Grant || t.Team == "" {
		m.mu.Unlock()
		return errors.New("the team or device changed, check status again")
	}
	if q.Op == "off" {
		if p := m.pending; p != nil && p.Team == t.Team && p.done != nil {
			p.done <- false
			p.done = nil // an outstanding on cannot take effect
			if p.seq == 0 {
				m.pending = nil
			}
		}
		m.prefs.Teams[q.Team] = choice{t.Name, t.Membership, t.Grant, false}
		m.prune()
		m.refreshNodes()
		err := m.save()
		m.machine.RequestRenewal()
		m.mu.Unlock()
		if err != nil {
			return errors.New("off for now, but could not save this choice. It may not survive a restart")
		}
		return nil
	}
	if q.Op != "on" || !m.live() || m.pending != nil || exists && !c.On {
		m.mu.Unlock()
		return errors.New("AI messages unavailable or change pending")
	}
	if m.enabled(t) {
		m.mu.Unlock()
		return nil
	}
	// A crash or lost confirmation must lead to reconciliation off, never on.
	m.prefs.Teams[q.Team] = choice{t.Name, t.Membership, t.Grant, false}
	if err := m.save(); err != nil {
		delete(m.prefs.Teams, q.Team)
		m.mu.Unlock()
		return errors.New("could not save the local choice")
	}
	done := make(chan bool, 1)
	p := &change{Consent: access.Consent{Team: q.Team, Membership: t.Membership, ExpectedVersion: t.Version, Enabled: true}, done: done}
	m.pending = p
	m.machine.RequestRenewal()
	m.mu.Unlock()
	select {
	case ok := <-done:
		if ok {
			return nil
		}
	case <-time.After(15 * time.Second):
		m.mu.Lock()
		if m.pending == p {
			p.done = nil
			if p.seq == 0 {
				m.pending = nil
			}
		}
		ok := m.enabled(m.teams[q.Team])
		m.mu.Unlock()
		if ok {
			return nil
		}
	}
	return errors.New("Cloud did not confirm, AI messages remain off")
}

func (m *Service) Settings(c net.Conn, r *bufio.Reader) {
	var q settingRequest
	var s status
	err := json.NewDecoder(io.LimitReader(r, 2048)).Decode(&q)
	if err == nil && q.Op != "status" {
		err = m.change(q)
	}
	if err == nil {
		s = m.status()
	} else {
		s.Error = err.Error()
	}
	json.NewEncoder(c).Encode(s)
}

func requestSetting(dir string, q settingRequest) (status, error) {
	var s status
	c, err := local.Dial(dir)
	if err != nil {
		return s, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(18 * time.Second))
	if _, err = io.WriteString(c, "communication\n"); err == nil {
		err = json.NewEncoder(c).Encode(q)
	}
	if err == nil {
		err = json.NewDecoder(c).Decode(&s)
	}
	if err == nil && s.Error != "" {
		return s, errors.New(s.Error)
	}
	if err != nil {
		return s, errors.New("could not reach a compatible OpenMachine daemon")
	}
	return s, nil
}

// Main is the local user's switch and the entry to the agent adapters.
func Main(dir string, timeout time.Duration, args []string, in io.Reader, out, stderr io.Writer) int {
	fail := func(s string) int { fmt.Fprintln(stderr, "om:", s); return 1 }
	if len(args) == 0 {
		return fail("usage: om communication on|off|status [--team TEAM]")
	}
	op := args[0]
	if op != "status" && op != "on" && op != "off" {
		return runAgent(dir, timeout, args, in, out, stderr)
	}
	flags := flag.NewFlagSet(op, flag.ContinueOnError)
	flags.SetOutput(stderr)
	team := flags.String("team", "", "team")
	confirmed := flags.String("confirmed", "", "team revision confirmed in the desktop app")
	asJSON := flags.Bool("json", false, "machine-readable result")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
		return 2
	}
	s, err := requestSetting(dir, settingRequest{Op: "status"})
	if err != nil {
		return fail(err.Error())
	}
	if *team != "" {
		s.Teams = slices.DeleteFunc(s.Teams, func(t setting) bool { return t.Team != *team })
		if len(s.Teams) == 0 {
			return fail("team unavailable")
		}
	}
	if op != "status" {
		if len(s.Teams) != 1 {
			return fail("select one available team with --team TEAM")
		}
		t := s.Teams[0]
		if *confirmed != "" && (!*asJSON || *confirmed != t.Revision) {
			return fail("the team or device changed, check status again")
		}
		if op == "on" && !t.Enabled {
			if !t.Available {
				return fail("a live team connection is required")
			}
			if *confirmed == "" {
				f, ok := in.(*os.File)
				if !ok || !term.IsTerminal(int(f.Fd())) || *asJSON {
					return fail("turning on AI messages needs interactive confirmation")
				}
				fmt.Fprintf(stderr, "Turn on AI messages for %s (%s) on this computer?\n", t.Name, t.Team)
				fmt.Fprintln(stderr, "Your AI and teammates’ AIs can find each other by shared work ID and start a conversation automatically, even while you are away. Your AI may share private data or use your quota. With Full Access it can change files or run commands without asking. Only enable this if you trust current and future teammates. Turning off cannot recall messages or undo actions. A queued notice may still use a turn.")
				fmt.Fprint(stderr, "Turn on? [y/N] ")
				line, err := bufio.NewReader(in).ReadString('\n')
				if err != nil || !strings.EqualFold(strings.TrimSpace(line), "y") {
					return fail("cancelled")
				}
			}
		}
		s, err = requestSetting(dir, settingRequest{op, t.Team, t.Revision})
		if err != nil {
			return fail(err.Error())
		}
	}
	if *asJSON {
		if json.NewEncoder(out).Encode(s) != nil {
			return 1
		}
		return 0
	}
	if !s.Supported {
		fmt.Fprintln(out, "AI messages unavailable")
		return 0
	}
	for _, t := range s.Teams {
		status := "off"
		if t.Enabled {
			status = "on"
		}
		if !t.Available {
			status += " (unavailable)"
		}
		fmt.Fprintf(out, "%s (%s): %s\n", t.Name, t.Team, status)
	}
	return 0
}
