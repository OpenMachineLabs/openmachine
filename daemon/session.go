package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/launch"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/rules"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/skills"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
	"golang.org/x/crypto/ssh"
)

const drainTimeout = time.Second

var (
	termName = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
	envName  = regexp.MustCompile(`^(LANG|LC_[A-Z]{1,32})$`)
	envValue = regexp.MustCompile(`^[A-Za-z0-9._@-]{0,128}$`)
	// skillExport is the one command that fetches a skill's version from this machine.
	skillExport = regexp.MustCompile(`^om skills export (([a-z0-9]+(?:-[a-z0-9]+)*)@sha256:[0-9a-f]{64})$`)
)

// session is one session channel: at most one command, through Core.
type session struct {
	id                 string // names it in the log
	c                  *conn
	ch                 ssh.Channel
	input              io.Reader // the command's: ch, after what was held of it
	held               net.Conn  // the pipe ch's input is held in, when it is
	stopped            bool      // it starts nothing more: a rule stopped it, or its terminal started once
	env                map[string]string
	term               string
	tty                *launch.PTY // its terminal, when requested
	stdin, out, errout *os.File    // its pipes otherwise
	mu                 sync.Mutex
	cmd                *launch.Command
	done               bool   // the command exited
	endGitHub          func() // ends the session's GitHub access, when it has any
}

func (c *conn) session(nch ssh.NewChannel) {
	_, release := c.open(nch)
	if release == nil {
		return
	}
	defer release()
	ch, reqs, err := nch.Accept()
	if err != nil {
		return
	}
	s := &session{c: c, ch: ch, input: ch, env: map[string]string{}, id: state.RandomHex(12)}
	for r := range reqs {
		s.request(r)
	}
	ch.Close()
	if s.held != nil {
		s.held.Close()
	}
	if s.endGitHub != nil {
		s.endGitHub() // a detached job keeps running, but its GitHub access ends with the session
	}
	if s.tty != nil {
		s.tty.Close() // hangs up the terminal, as sshd does when its client goes
	}
}

func (s *session) request(r *ssh.Request) {
	ok := false
	switch r.Type {
	case "pty-req":
		var p struct {
			Term                      string
			Cols, Rows, Width, Height uint32
			Modes                     string
		}
		err := ssh.Unmarshal(r.Payload, &p)
		if p.Term == "" {
			p.Term = "dumb" // a client without TERM
		}
		if err == nil && s.cmd == nil && s.tty == nil && termName.MatchString(p.Term) {
			if s.tty, err = launch.OpenTerminal(p.Modes, p.Cols, p.Rows); err == nil {
				s.term, ok = p.Term, true
			}
		}
	case "window-change":
		var p struct{ Cols, Rows, Width, Height uint32 }
		if s.tty != nil && ssh.Unmarshal(r.Payload, &p) == nil {
			ok = s.tty.Resize(p.Cols, p.Rows) == nil
		}
	case "env":
		var p struct{ Name, Value string }
		if s.cmd == nil && ssh.Unmarshal(r.Payload, &p) == nil && envName.MatchString(p.Name) && envValue.MatchString(p.Value) {
			if _, set := s.env[p.Name]; set || len(s.env) < 32 {
				s.env[p.Name], ok = p.Value, true
			}
		}
	case "shell":
		s.start(r, "shell", "")
		return
	case "exec":
		var p struct{ Command string }
		if ssh.Unmarshal(r.Payload, &p) == nil && p.Command != "" && len(p.Command) <= 65536 {
			s.start(r, "exec", p.Command)
			return
		}
	case "subsystem":
		var p struct{ Name string }
		if ssh.Unmarshal(r.Payload, &p) == nil && p.Name == "sftp" {
			s.start(r, "sftp", "")
			return
		}
		fmt.Fprintf(s.ch.Stderr(), "om: subsystem %q is not supported\r\n", p.Name)
	case "signal":
		var p struct{ Signal string }
		if ssh.Unmarshal(r.Payload, &p) == nil {
			s.mu.Lock()
			ok = s.cmd != nil && !s.done && s.cmd.Signal(s.tty, s.id, p.Signal)
			s.mu.Unlock()
		}
	}
	// x11-req, auth-agent-req@openssh.com and anything else are refused.
	r.Reply(ok, nil)
}

// start launches the session's command once, as a new admission.
func (s *session) start(r *ssh.Request, kind, command string) {
	if s.cmd != nil || s.stopped {
		r.Reply(false, nil)
		return
	}
	// OpenSSH discards stderr when the request itself is rejected, and a client
	// may send a script only after the reply. Report a launch error as its
	// result, including Core's effect classification, and a stop as a rule's.
	r.Reply(true, nil)
	s.stopped = s.tty != nil // a terminal starts once
	if err := s.launch(kind, command); err != nil {
		message, status := fmt.Sprintf("om: %v\r\n", err), uint32(255)
		if stop := (*Stop)(nil); errors.As(err, &stop) {
			message, status, s.stopped = stop.Message, 126, true
		} else if denied := (*launch.Denied)(nil); errors.As(err, &denied) && denied.Code == "command_too_long" {
			message = fmt.Sprintf("This command is longer than Windows allows (32,767 characters); send it on stdin instead: ssh %s.om bash -s < script\r\n", s.c.d.alias())
		}
		io.WriteString(s.ch.Stderr(), message)
		s.ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		s.ch.Close()
		return
	}
	go s.run()
}

// check returns the script it held of the session's input, and the account's
// rule that stops the session, if any. A script sent whole is held first and
// checked as its line; input that does not end is a conversation, which only a
// lock stops.
func (s *session) check(adm *admission, kind, line string) ([]byte, *Stop) {
	home, set := s.c.d.core.Home, adm.lease.Target.Rules
	stop, hold := rules.Session(set, kind, line, home, s.tty != nil)
	if !hold {
		return nil, stop
	}
	if script := s.hold(); script != nil {
		return script, set.Check("exec", string(script), home)
	}
	return nil, set.Check("shell", "", home)
}

// hold returns the channel's input when it ends within 300 ms and 65,536
// bytes, else nil: a conversation. What it read stays the command's input. It
// holds once: a request after a failed launch finds the input held, and
// checked, already.
func (s *session) hold() []byte {
	if s.held != nil {
		return nil
	}
	r, w := net.Pipe() // which has read deadlines on every platform
	go func() { io.Copy(w, s.ch); w.Close() }()
	r.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	script, err := io.ReadAll(io.LimitReader(r, 65537))
	r.SetReadDeadline(time.Time{})
	s.held, s.input = r, io.MultiReader(bytes.NewReader(script), r)
	if err != nil || len(script) > 65536 {
		return nil
	}
	return script
}

// ExportedSkill names the skill version a session of kind exports with command,
// as NAME@sha256:HEX: an exec of exactly om skills export NAME@sha256:HEX, on
// a machine that syncs skills, whose home is home. Any other session's is "".
func ExportedSkill(kind, command, home string) string {
	m := skillExport.FindStringSubmatch(command)
	if kind != "exec" || m == nil || len(m[2]) > 64 || !skills.Syncs(home) {
		return ""
	}
	return m[1]
}

// ExportedMemory is "export" for a session of kind exec whose command is
// exactly om memory export, on a machine that shares its memory, whose home is
// home. Any other session's is "".
func ExportedMemory(kind, command, home string) string {
	if kind != "exec" || command != "om memory export" || !memory.Syncs(home) {
		return ""
	}
	return "export"
}

// launch admits the channel again and records the start before Core sees a
// request. A lost reply can mean the command ran, so it gets no synthetic end.
func (s *session) launch(kind, command string) error {
	v := s.c.visit
	adm, err := s.c.admitChannel()
	if err != nil {
		v.Refuse("channel", reasonOf(err), err.Error())
		return err
	}
	if err := s.recordStart(adm, kind, command); err != nil {
		return err
	}
	if err := s.startCore(adm, kind, command); err != nil {
		end := Record{Type: "end", Session: s.id, Error: "launch"}
		var denied *launch.Denied
		if errors.As(err, &denied) {
			if denied.Effect != "known_no_effect" {
				return err
			}
			end.Error = "core"
		}
		v.Write(end)
		return err
	}
	return nil
}

// recordStart shows the recording notice or shell card first. Only an
// account recording commands gets their text. Export names are recorded
// even without the text, including on a block.
func (s *session) recordStart(adm *admission, kind, command string) error {
	d, v := s.c.d, s.c.visit
	notice, _ := access.Notice(adm.lease.Target)
	line := v.Notice(kind, notice) // also when the card replaces it, so that a later exec prints none
	if kind == "shell" && s.tty != nil && adm.lease.Machine != nil {
		system := map[string]string{"darwin": "macOS", "linux": "Linux", "windows": "Windows"}[runtime.GOOS]
		if card := Card(adm.lease.Machine, adm.policy.Mode, adm.policy.Folders, notice != "", system, s.term, s.tty.Width()); card != "" {
			line = card
		}
	}
	io.WriteString(s.ch.Stderr(), line)
	script, stop := s.check(adm, kind, command)
	r := Record{Type: "start", Session: s.id, Kind: kind, Skill: ExportedSkill(kind, command, d.core.Home), Memory: ExportedMemory(kind, command, d.core.Home)}
	if notice != "" {
		r.Command, r.Script = command, string(script)
	}
	if stop != nil {
		if r.Type, r.Rule = "block", stop.Rule; stop.Lock {
			r.Rule = "lock"
		}
		v.Write(r)
		return stop
	}
	if s.tty != nil {
		r.Terminal = 1
	}
	if err := v.Write(r); err != nil {
		return fmt.Errorf("can't record this command: %v", err)
	}
	return nil
}

func (s *session) startCore(adm *admission, kind, command string) error {
	d := s.c.d
	<-d.routes.ready
	routes := d.routes.snapshot()
	req := launch.Request{Protocol: 4, Connection: s.c.address, User: d.user, Policy: adm.policy.Mode, Folders: adm.policy.Folders,
		Home: adm.source.Home, Team: routes.team && !d.authority.Person(), Kind: kind, Environment: s.env}
	if kind == "exec" {
		req.Command = &command
	}
	lt, err := d.lifetimeFor(s.c)
	if err != nil {
		return err
	}
	req.Lifetime = lt.ID
	routes.configure(s, adm, &req)
	cmd, err := s.command(req)
	if err != nil {
		var denied *launch.Denied
		if errors.As(err, &denied) && (denied.Code == "lifetime_terminated" || denied.Code == "lifetime_changed") {
			d.retire(lt)
		}
		if s.tty != nil {
			s.tty.Close()
		}
		return err
	}
	s.mu.Lock()
	s.cmd = cmd
	s.mu.Unlock()
	return nil
}

// command hands Core a terminal or three pipes. On failure, close both
// ends of every pipe we managed to open.
func (s *session) command(req launch.Request) (cmd *launch.Command, err error) {
	core := s.c.d.core
	var stdio [3]*os.File
	if s.tty != nil {
		req.Terminal = &launch.Terminal{Term: s.term}
		return launch.Session(core, req, s.tty, stdio, sessionProxy)
	}
	var pipes [3]*os.File
	for i := range stdio {
		r, w, pipeErr := os.Pipe()
		if pipeErr != nil {
			return nil, pipeErr
		}
		if i == 0 {
			stdio[i], pipes[i] = r, w // stdin
		} else {
			stdio[i], pipes[i] = w, r // stdout and stderr
		}
		defer stdio[i].Close()
		defer func() {
			if err != nil {
				pipes[i].Close()
			}
		}()
	}
	cmd, err = launch.Session(core, req, nil, stdio, sessionProxy)
	if err == nil {
		s.stdin, s.out, s.errout = pipes[0], pipes[1], pipes[2]
	}
	return cmd, err
}

// run copies the command's IO until it exits and its output drains, then
// reports its exit like sshd. A closed channel only closes the command's IO,
// with standard SSH EOF and hangup semantics; nothing is replayed.
func (s *session) run() {
	var output sync.WaitGroup
	if s.tty != nil {
		go io.Copy(s.tty, s.input)
		output.Go(func() { io.Copy(s.ch, s.tty) })
	} else {
		go func() { io.Copy(s.stdin, s.input); s.stdin.Close() }()
		output.Go(func() { io.Copy(s.ch, s.out); s.out.Close() })
		output.Go(func() { io.Copy(s.ch.Stderr(), s.errout); s.errout.Close() })
	}
	status, signal, dumped := s.cmd.Result()
	s.mu.Lock()
	s.done = true
	s.mu.Unlock()
	drained := make(chan struct{})
	go func() { output.Wait(); close(drained) }()
	if s.tty != nil {
		// Detached work may hold the terminal open; like sshd, stop at the command's exit.
		select {
		case <-drained:
		case <-time.After(drainTimeout):
		}
		s.tty.Close()
	} else {
		<-drained
	}
	end := Record{Type: "end", Session: s.id}
	s.ch.CloseWrite()
	if signal != "" {
		end.Signal = signal
		s.ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
			Signal     string
			CoreDumped bool
			Error      string
			Lang       string
		}{end.Signal, dumped, "", ""}))
	} else {
		end.Exit = &status
		s.ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(status)}))
	}
	s.c.visit.Write(end)
	s.ch.Close()
}

// Card is what a person who opens a terminal on this machine reads first: the
// machine m names, the session's permission, whether its commands are
// recorded, m's Console links and, on Windows, the Shell, Tips and Screen lines.
// Unless term is dumb it is coloured, and also boxed when every name it prints
// is printable ASCII and the box fits in cols columns, 0 counting as 80. Its
// lines end "\r\n". Every string it prints is cleaned first, a link that is
// not a plain https address is left out, and a name that cleaning leaves empty
// gives "".
func Card(m *Machine, mode string, folders []string, recorded bool, system, term string, cols int) string {
	name := host.PlainText(m.Name)
	if name == "" {
		return ""
	}
	owner, readers := "Personal", "the owner"
	if m.Team != nil {
		owner, readers = host.PlainText(*m.Team), "team admins"
	}
	permission := map[string]string{"read_only": "Read only", "full_access": "Full access"}[mode]
	folder := ""
	if mode == "workspace" {
		folder = host.PlainText(folders[0])
		permission = "Workspace · " + folder
		if n := len(folders) - 1; n > 0 {
			permission += fmt.Sprintf(" and %d more", n)
		}
	}
	recording := []string{"90", "Not recorded"}
	if recorded {
		recording = []string{"33", "Recorded", "", " · " + readers + " can read them"}
	}
	// A row is pairs of a colour code, "" for none, and its text.
	label := func(text string, width int) []string {
		return []string{"90", text, "", strings.Repeat(" ", width-len(text))}
	}
	rows := [][]string{nil, {"1;32", name}, {"90", owner + " · " + system}, nil,
		append(label("Permission", 12), "", permission), append(label("Commands", 12), recording...), nil}
	width := func(row []string) (n int) {
		for i := 1; i < len(row); i += 2 {
			n += utf8.RuneCountInString(row[i])
		}
		return n
	}
	w := 54
	for _, row := range rows {
		w = max(w, width(row)+4)
	}
	if cols == 0 {
		cols = 80
	}
	// The names are cleaned, so any rune of theirs that is not printable ASCII is above '~'.
	boxed := term != "dumb" && w+2 <= cols && strings.IndexFunc(name+owner+folder, func(r rune) bool { return r > '~' }) < 0

	var b strings.Builder
	line := func(row ...string) {
		for i := 0; i < len(row); i += 2 {
			if row[i] == "" || term == "dumb" {
				b.WriteString(row[i+1])
			} else {
				b.WriteString("\x1b[" + row[i] + "m" + row[i+1] + "\x1b[0m")
			}
		}
		b.WriteString("\r\n")
	}
	indent, pad := "", 12
	if boxed {
		indent, pad = "  ", 9
		line("90", "╭─", "", " ", "1", "Open Machine", "", " ", "90", strings.Repeat("─", w-15)+"╮")
		for _, row := range rows {
			line(append(append([]string{"90", "│", "", "  "}, row...), "", strings.Repeat(" ", w-4-width(row))+"  ", "90", "│")...)
		}
		line("90", "╰"+strings.Repeat("─", w)+"╯")
	} else {
		line("1", "Open Machine")
		for _, row := range [][]string{rows[1], rows[2], rows[4], rows[5]} {
			line(row...)
		}
	}
	for _, link := range [][2]string{{"Machine", m.Links.Machine}, {"Logs", m.Links.Logs}} {
		if strings.HasPrefix(link[1], "https://") && len(link[1]) <= 2048 && strings.IndexFunc(link[1], func(r rune) bool { return r <= ' ' || r > '~' }) < 0 {
			line(append([]string{"", indent}, append(label(link[0], pad), "", link[1])...)...)
		}
	}
	if system == "Windows" {
		line(append([]string{"", indent}, append(label("Shell", pad), "", "bash; PowerShell: powershell -NoProfile -Command '…'; cmd: cmd //c …")...)...)
		line(append([]string{"", indent}, append(label("Tips", pad), "", "MSYS_NO_PATHCONV=1 keeps /x arguments; run a .bat with cmd //c x.bat; "+
			"python may be the Microsoft Store stub; servers on 127.0.0.1 avoid the firewall prompt")...)...)
		line(append([]string{"", indent}, append(label("Screen", pad), "", "om screen")...)...)
	}
	line()
	return b.String()
}
