package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/launch"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/local"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/skills"
)

// proxyGrace bounds a ProxyCommand's stream once its side has ended, as when
// ssh is killed: SSH needs no half-close, and a vanished target answers none.
const proxyGrace = 5 * time.Second

// SocketDeadline bounds a request on the daemon's socket until its answer, or
// its folder check, starts; tests shorten it before a daemon starts.
var SocketDeadline = 30 * time.Second

// shareWait bounds a skill share on both ends of the socket, past Cloud's 30 seconds.
const shareWait = 35 * time.Second

// serveProxy answers "dial HOST" with "ok" and the SSH stream, or "error
// REASON", "status" with one JSON line, "folders" followed by a JSON object up
// to EOF with Core's folder check, "watch" with the account view as one
// JSON line now and one after every change, until the client closes, and
// "decide" with Cloud's answer to the person's decision, "skill-share" with
// Cloud's answer to sharing a skill with the team, and on Windows
// "update" with "ok" once om update starts, for processes of this user only.
func (d *daemon) serveProxy(ln net.Listener, deadline time.Duration) {
	for {
		uc, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		} else if err != nil {
			time.Sleep(100 * time.Millisecond) // such as too many open files: keep serving
			continue
		}
		go d.serveRequest(uc, deadline)
	}
}

func (d *daemon) serveRequest(uc net.Conn, deadline time.Duration) {
	defer uc.Close()
	if !local.SameUser(uc) {
		return
	}
	uc.SetDeadline(time.Now().Add(deadline))
	r := bufio.NewReaderSize(uc, 512)
	b, err := r.ReadSlice('\n') // at most 512 bytes
	if err != nil {
		return
	}
	line := string(b[:len(b)-1])
	switch line {
	case "folders":
		uc.Write(d.folders(uc, r))
	case "status":
		reply := map[string]any{"connected": true, "in_use": d.connected()}
		if reason := d.authority.Status(); reason != "" {
			reply["connected"], reply["reason"] = false, reason
		}
		d.addStatus(reply)
		json.NewEncoder(uc).Encode(reply)
	case "memory-share":
		json.NewEncoder(uc).Encode(d.sharer())
	case "watch":
		d.watchView(uc, r)
	default:
		if name, ok := strings.CutPrefix(line, "dial "); ok {
			d.proxy(uc, name)
		} else if decision, ok := strings.CutPrefix(line, "decide "); ok {
			uc.Write(d.decide(uc, decision))
		} else if request, ok := strings.CutPrefix(line, "skill-share "); ok {
			json.NewEncoder(uc).Encode(d.shareSkill(uc, request))
		} else if reply := d.answer(line); reply != nil {
			uc.Write(reply)
		}
	}
}

// A one-shot local read avoids starting a watch (which polls Cloud).
// Give the exporter only personal devices and public profile fields.
func (d *daemon) sharer() memory.Sharer {
	var view struct {
		Live    bool
		Account struct {
			Provider, Login string
			Name            string `json:"display_name"`
		}
		Devices []ViewDevice
	}
	data, _ := d.authority.View()
	if json.Unmarshal(data, &view) != nil || !view.Live || d.authority.Held() == nil || d.id.Admission() != nil {
		return memory.Sharer{}
	}
	var s memory.Sharer
	switch view.Account.Provider {
	case "github":
		s.Name, s.Login = view.Account.Name, view.Account.Login
	case "google", "email": // A login can be a private email address.
	default:
		return s
	}
	s.Device = d.id.DeviceID
	for _, dev := range view.Devices {
		if dev.Team == nil {
			s.Own = append(s.Own, dev.DeviceID)
		}
	}
	return s
}

// shareSkill previews or confirms sharing one skill with the team, within 35
// seconds. It never repeats a request whose answer was lost.
func (d *daemon) shareSkill(uc net.Conn, line string) skills.ShareReply {
	uc.SetDeadline(time.Now().Add(shareWait))
	var r skills.ShareRequest
	if json.Unmarshal([]byte(line), &r) != nil {
		return skills.ShareReply{Error: "invalid_fields", Message: "The share request could not be read."}
	}
	m := syncMachine{d}
	if lease := m.Lease(); lease == nil || lease.Target == nil || !m.Person() || r.Device != d.id.DeviceID {
		return skills.ShareReply{Error: "not_connected", Message: "This must be your personal machine, signed in and connected."}
	}
	r.Device = ""
	var reply skills.ShareReply
	err := d.id.api().PostJSON(context.Background(), "skills/share", r, &reply)
	var ce *cloudError
	switch {
	case err == nil:
		return reply
	case errors.As(err, &ce) && ce.Code != "" && ce.Status < 500:
		return skills.ShareReply{Error: ce.Code, Message: ce.Message}
	case r.Confirm != "": // Cloud may have shared it before the answer was lost
		return skills.ShareReply{Error: "cloud_unavailable", Message: "Cloud did not confirm the share, so it may have gone through. Run the command again without --confirm to check."}
	}
	return skills.ShareReply{Error: "cloud_unavailable", Message: "Cloud could not check the share. Nothing was changed."}
}

func (d *daemon) watchView(uc net.Conn, r io.Reader) {
	uc.SetDeadline(time.Time{})
	gone := make(chan struct{})
	go func() { io.Copy(io.Discard, r); close(gone) }()
	defer d.watching()()
	var last []byte
	for {
		view, changed := d.authority.View()
		if !bytes.Equal(view, last) {
			if _, err := uc.Write(view); err != nil {
				return
			}
			last = view
		}
		select {
		case <-changed:
		case <-gone:
			return
		}
	}
}

func (d *daemon) proxy(uc net.Conn, name string) {
	host, err := d.host(name)
	if err != nil {
		fmt.Fprintf(uc, "error %s\n", err)
		return
	}
	held, end := d.hold(host.DeviceID)
	defer end()
	target, err := d.dial(name, host)
	if err != nil {
		fmt.Fprintf(uc, "error %s\n", err)
		return
	}
	defer target.release() // splice owns the underlying connection
	select {               // its hold's post, briefly
	case <-held:
	case <-time.After(HoldWait):
	}
	uc.SetDeadline(time.Time{})
	if _, err := io.WriteString(uc, "ok\n"); err != nil {
		target.Conn.Close()
		return
	}
	splice(uc, target.Conn, proxyGrace)
}

// folders runs Core's folder check on the JSON object r holds up to EOF,
// after any other check has ended. From then on uc has Core's time and one
// second to answer, so a check that waited still gets its answer. It needs no
// lease: it is local and reads only metadata. Any failure answers
// folders_unavailable.
func (d *daemon) folders(uc net.Conn, r io.Reader) []byte {
	request, err := io.ReadAll(io.LimitReader(r, launch.MaxFolders+1))
	if err == nil && len(request) <= launch.MaxFolders {
		d.foldersMu.Lock()
		uc.SetDeadline(time.Now().Add(launch.FoldersTimeout + time.Second))
		var out json.RawMessage
		out, err = d.core.Folders(request)
		d.foldersMu.Unlock()
		if err == nil {
			return append(out, '\n')
		}
	}
	return []byte(`{"error":{"code":"folders_unavailable"}}` + "\n")
}

// Ask sends the daemon whose state is in dir one request line and returns its
// one-line reply.
func Ask(dir, request string) ([]byte, error) {
	return ask(dir, request, 5*time.Second)
}

func ask(dir, request string, wait time.Duration) ([]byte, error) {
	c, err := local.Dial(dir)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(wait))
	if _, err := fmt.Fprintln(c, request); err != nil {
		return nil, err
	}
	return bufio.NewReader(c).ReadBytes('\n')
}

// Proxy is the ProxyCommand: it asks the local daemon, over its owner-only
// socket, for an SSH stream to host and copies it between stdin and stdout.
// It starts no network node of its own; stdout carries SSH bytes only. Before
// ssh's bytes it tells the target which app ran ssh,
// in a line an older target's SSH server skips.
func Proxy(state, host string, stdin io.Reader, stdout io.Writer) error {
	c, err := local.Dial(state)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(40 * time.Second))
	if _, err := fmt.Fprintf(c, "dial %s\n", host); err != nil {
		return err
	}
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	if reason, failed := strings.CutPrefix(line, "error "); failed {
		return errors.New(strings.TrimSpace(reason))
	}
	if err != nil || line != "ok\n" {
		return errors.New("the Open Machine Code service did not answer")
	}
	if _, err := fmt.Fprintf(c, "OM-APP %s\r\n", App(os.Getppid(), Process)); err != nil {
		return err
	}
	c.SetDeadline(time.Time{})
	go func() {
		io.Copy(c, stdin)
		c.CloseWrite()
	}()
	_, err = io.Copy(stdout, r)
	return err
}
