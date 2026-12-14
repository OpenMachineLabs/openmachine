package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"github.com/tailscale/go-winio"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// On Windows the daemon starts om pty-host for each terminal.
func init() { om["pty-host"] = daemon.PtyHost }

// TestWindowsSessions runs Windows' own OpenSSH, as an agent on this PC runs ssh target.om, into a target whose
// Core runs commands in Git for Windows' bash. What that client cannot send, a window change, a signal or a
// command longer than its own command line, an SSH client in this test sends through the client's daemon.
func TestWindowsSessions(t *testing.T) {
	h := startWindows(t)

	t.Run("pipe", func(t *testing.T) {
		// Another account's process, here the anonymous account's, cannot open om's pipe.
		name, err := os.ReadFile(filepath.Join(daemon.StateDir(h.client), "pipe"))
		if err != nil {
			t.Fatal(err)
		}
		if err := anonymously(func() error {
			p, err := windows.UTF16PtrFromString(string(name))
			if err != nil {
				return err
			}
			pipe, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
			if err == nil {
				windows.CloseHandle(pipe)
			}
			return err
		}); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Errorf("the anonymous account opening om's pipe: %v", err)
		}
		// Administrators own it, and only SYSTEM and the account may open it.
		timeout := 5 * time.Second
		c, err := winio.DialPipe(string(name), &timeout)
		if err != nil {
			t.Fatal(err)
		}
		sd, err := windows.GetSecurityInfo(windows.Handle(c.(interface{ Fd() uintptr }).Fd()), windows.SE_KERNEL_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		c.Close()
		// Parsed and printed again, as Windows prints an account it has a name for, such as LA.
		want, _ := windows.SecurityDescriptorFromString("O:BAD:P(A;;FA;;;SY)(A;;FA;;;" + account(t).String() + ")")
		if err != nil || sd.String() != want.String() {
			t.Errorf("om's pipe has %v, %v; want %v", sd, err, want)
		}
		// om proxy refuses a pipe that neither Administrators nor SYSTEM own, as another account's would be.
		sid := account(t).String()
		dir, pipe := t.TempDir(), fmt.Sprintf(`\\.\pipe\openmachine-om-%032x`, time.Now().UnixNano())
		ln, err := winio.ListenPipe(pipe, &winio.PipeConfig{SecurityDescriptor: "O:" + sid + "D:P(A;;GA;;;" + sid + ")"})
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go ln.Accept() // a pipe takes a client only while its server accepts
		if err := os.WriteFile(filepath.Join(dir, "pipe"), []byte(pipe), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := daemon.Proxy(dir, "target.om", strings.NewReader(""), io.Discard); err == nil || err.Error() != "om's pipe is not owned by Administrators or SYSTEM" {
			t.Errorf("om proxy through a pipe this account owns: %v", err)
		}
	})

	t.Run("exec", func(t *testing.T) {
		for _, c := range []struct {
			command, stdin, out, errout string
			code                        int
		}{
			{"echo out; echo err >&2; exit 3", "", "out\n", "err\n", 3},
			{"cat; echo end", "in", "inend\n", "", 0},
		} {
			if out, errout, code := output(t, h.command("ssh", "target.om", c.command), c.stdin); out != c.out || errout != c.errout || code != c.code {
				t.Errorf("ssh target.om %q = %q, %q, exit %d; want %q, %q, exit %d", c.command, out, errout, code, c.out, c.errout, c.code)
			}
		}
		// Each command reaches bash as it was sent, and its output comes back in UTF-8.
		echo := `printf %s "$BASH_EXECUTION_STRING"`
		for _, command := range []string{echo + " # it's", echo + ` # "a b"`, echo + ` # \"`, echo + " # *", "@x 2>/dev/null; " + echo, echo + " # 张三"} {
			if out, errout, code := output(t, h.command("ssh", "target.om", command), ""); out != command || code != 0 {
				t.Errorf("ssh target.om %q = %q, %q, exit %d", command, out, errout, code)
			}
		}
		// A command Windows cannot take is refused with how to send it instead, and runs nothing.
		ch, status := channel(t, h.dial(t))
		send(t, ch, "exec", ssh.Marshal(struct{ Command string }{"cd && printf x > long # " + strings.Repeat("x", 32767)}))
		if errout, _ := io.ReadAll(ch.Stderr()); string(errout) !=
			"This command is longer than Windows allows (32,767 characters); send it on stdin instead: ssh target.om bash -s < script\r\n" {
			t.Errorf("a command too long for Windows printed %q", errout)
		}
		if code := <-status; code != 255 {
			t.Errorf("a command too long for Windows exited %d", code)
		}
		if _, err := os.Stat(filepath.Join(h.target, "long")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a command too long for Windows ran: %v", err)
		}
		// A terminal starts once: a shell sent after a start that failed starts nothing.
		hosts := ptyHosts(t)
		ch, _ = channel(t, h.dial(t))
		send(t, ch, "pty-req", ssh.Marshal(struct {
			Term                      string
			Cols, Rows, Width, Height uint32
			Modes                     string
		}{"xterm", 80, 24, 0, 0, ""}))
		ch.SendRequest("exec", false, ssh.Marshal(struct{ Command string }{strings.Repeat("x", 32768)}))
		ch.SendRequest("shell", false, nil)
		time.Sleep(3 * time.Second)
		for _, pid := range ptyHosts(t) {
			if p, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid); err == nil && !slices.Contains(hosts, pid) {
				if ev, _ := windows.WaitForSingleObject(p, 30000); ev != windows.WAIT_OBJECT_0 {
					t.Errorf("a shell after a terminal's failed start left pty-host %d running", pid)
					windows.TerminateProcess(p, 1)
				}
				windows.CloseHandle(p)
			}
		}
		// A file the command creates is the account's, not Administrators'.
		if _, errout, code := output(t, h.command("ssh", "target.om", "cd && printf x > owned"), ""); code != 0 {
			t.Fatalf("ssh target.om: exit %d, %s", code, errout)
		}
		sd, err := windows.GetNamedSecurityInfo(filepath.Join(h.target, "owned"), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		if owner, _, err := sd.Owner(); err != nil || !owner.Equals(account(t)) {
			t.Errorf("the command's file is owned by %v, %v", owner, err)
		}
	})

	t.Run("blocked file", func(t *testing.T) {
		// Two sessions wait for their stdin; each prints its bash's Windows process ID first.
		type waiting struct {
			ch     ssh.Channel
			pid    uint32
			status <-chan int
		}
		var sessions [2]waiting
		for i := range sessions {
			ch, status := channel(t, h.dial(t))
			send(t, ch, "exec", ssh.Marshal(struct{ Command string }{"cat /proc/$$/winpid; read x"}))
			line, err := bufio.NewReader(ch).ReadString('\n')
			pid, perr := strconv.Atoi(strings.TrimSpace(line))
			if err != nil || perr != nil {
				t.Fatalf("the session printed %q, %v", line, err)
			}
			sessions[i] = waiting{ch, uint32(pid), status}
		}
		// Code Integrity names the volume's device, which om prints as the drive.
		device := make([]uint16, windows.MAX_PATH)
		if _, err := windows.QueryDosDevice(windows.StringToUTF16Ptr("C:"), &device[0], uint32(len(device))); err != nil {
			t.Fatal(err)
		}
		sid := account(t).String()
		event := func(pid uint32, user, policy, guid string) []byte {
			return []byte(fmt.Sprintf(blockEvent, pid, user, windows.UTF16ToString(device)+`\Users\me\hello.exe`, policy, guid))
		}
		smart := "Open Machine: Smart App Control blocked C:\\Users\\me\\hello.exe. Someone at this PC can turn it off in Windows Security; Open Machine never does."
		daemon.ReportBlock(event(sessions[0].pid, sid, "VerifiedAndReputableDesktop", "{0283ac0f-fff1-49ae-ada1-8a933130cad6}"))
		daemon.ReportBlock(event(sessions[0].pid, sid, "VerifiedAndReputableDesktop", "{0283ac0f-fff1-49ae-ada1-8a933130cad6}"))
		if got := daemon.LastBlock(); got != smart {
			t.Errorf("the last block is %q, want %q", got, smart)
		}
		// Windows' own policies and other accounts' processes are not the agents'.
		daemon.ReportBlock(event(sessions[1].pid, "S-1-5-18", "Contoso", "{11111111-2222-3333-4444-555555555555}"))
		daemon.ReportBlock(event(sessions[1].pid, sid, "Microsoft Windows Virtualization Based Security Policy", "{a072029f-588b-4b5e-b7f9-05aad67df687}"))
		if got := daemon.LastBlock(); got != smart {
			t.Errorf("after Windows' own blocks the last block is %q, want %q", got, smart)
		}
		// A process in no session, such as this test, shows only in om status.
		daemon.ReportBlock(event(uint32(os.Getpid()), sid, "Contoso", "{11111111-2222-3333-4444-555555555555}"))
		appControl := "Open Machine: this PC's App Control policy blocked C:\\Users\\me\\hello.exe; ask whoever manages this PC."
		if got := daemon.LastBlock(); got != appControl {
			t.Errorf("the last block is %q, want %q", got, appControl)
		}
		// om status reads it from the daemon's status.
		c, err := dialSocket(daemon.StateDir(h.target))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(c, "status")
		var reply struct {
			Blocked    *string
			KeepOnline *bool `json:"keep_online"`
		}
		err = json.NewDecoder(c).Decode(&reply)
		c.Close()
		if reply.KeepOnline == nil {
			t.Error("status lost the machine settings when a file was blocked")
		}
		if err != nil || reply.Blocked == nil || *reply.Blocked != appControl {
			t.Errorf("status's blocked = %v, %v; want %q", reply.Blocked, err, appControl)
		}
		for i, s := range sessions {
			s.ch.Write([]byte("\n"))
			errout, _ := io.ReadAll(s.ch.Stderr())
			if want := []string{smart + "\r\n", ""}[i]; string(errout) != want {
				t.Errorf("session %d's stderr is %q, want %q", i, errout, want)
			}
			if code := <-s.status; code != 0 {
				t.Errorf("session %d exited %d", i, code)
			}
		}
	})

	t.Run("TERM", func(t *testing.T) {
		ch, status := channel(t, h.dial(t))
		send(t, ch, "exec", ssh.Marshal(struct{ Command string }{"echo started; sleep 2; echo ended"}))
		out := bufio.NewReader(ch)
		if line, err := out.ReadString('\n'); line != "started\n" {
			t.Fatalf("the command printed %q, %v", line, err)
		}
		if ok, err := ch.SendRequest("signal", true, ssh.Marshal(struct{ Signal string }{"TERM"})); ok || err != nil {
			t.Errorf("a TERM request answered %v, %v; want false", ok, err)
		}
		if rest, _ := io.ReadAll(out); string(rest) != "ended\n" {
			t.Errorf("after TERM the command printed %q", rest)
		}
		if code := <-status; code != 0 {
			t.Errorf("after TERM the command exited %d", code)
		}
	})

	t.Run("sftp", func(t *testing.T) {
		dir := t.TempDir()
		local, remote := filepath.Join(dir, "本地.txt"), msys(h.target)+"/名前.txt"
		if err := os.WriteFile(local, []byte("文字\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, errout, code := output(t, h.command("scp", local, "target.om:"+remote), ""); code != 0 {
			t.Fatalf("scp: exit %d, %s", code, errout)
		}
		if b, err := os.ReadFile(filepath.Join(h.target, "名前.txt")); string(b) != "文字\n" {
			t.Errorf("scp wrote %q, %v", b, err)
		}
		batch, back := filepath.Join(dir, "batch"), filepath.Join(dir, "取回.txt")
		if err := os.WriteFile(batch, []byte("get "+remote+" "+filepath.ToSlash(back)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, errout, code := output(t, h.command("sftp", "-b", batch, "target.om"), ""); code != 0 {
			t.Fatalf("sftp: exit %d, %s", code, errout)
		}
		if b, err := os.ReadFile(back); string(b) != "文字\n" {
			t.Errorf("sftp got %q, %v", b, err)
		}
	})

	t.Run("environment", func(t *testing.T) {
		late := addPath(t, t.TempDir()) // as an installer adds a folder after om started
		out, errout, code := output(t, h.command("ssh", "target.om",
			`cygpath -w "$HOME"; IFS=:; set -- $PATH; cygpath -w "$1" "$2"; cmd //c echo /p:x; echo "$PYTHONUTF8"; `+
				`case ":$PATH:" in *":$(cygpath -u '`+late+`'):"*) echo late ;; esac`), "")
		got := strings.Split(strings.TrimSuffix(strings.ReplaceAll(out, "\r\n", "\n"), "\n"), "\n")
		want := []string{h.target, filepath.Join(h.core.Bash, `ucrt64\bin`), filepath.Join(h.core.Bash, `usr\bin`), "/p:x", "1", "late"}
		if code != 0 || !slices.EqualFunc(got, want, strings.EqualFold) {
			t.Errorf("HOME, PATH's first two folders, cmd //c echo /p:x, PYTHONUTF8 and a PATH entry added later = %q, %s, exit %d; want %q",
				got, errout, code, want)
		}
		// The account's MSYS keeps its options but noglob, with which the runtime would split a quoted argument.
		accountEnv(t, "MSYS", "winsymlinks:nativestrict noglob")
		if out, errout, code := output(t, h.command("ssh", "target.om", `printf '%s|' "a b" "$MSYS"`), ""); out != "a b|winsymlinks:nativestrict|" || code != 0 {
			t.Errorf("with MSYS=noglob a quoted argument and MSYS = %q, %s, exit %d", out, errout, code)
		}
	})

	t.Run("ssh config", func(t *testing.T) {
		if config, err := os.ReadFile(filepath.Join(h.client, ".ssh", "config")); !strings.HasPrefix(string(config), `Include "~/.local/state/openmachine-om/ssh_config"`+"\n") {
			t.Errorf("~/.ssh/config = %q, %v", config, err)
		}
		out, errout, code := output(t, h.command("ssh", "-G", "target.om"), "")
		root, err := daemon.RootOM()
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
		proxy := fmt.Sprintf(`proxycommand "%s" proxy -state "%s" target.om`, filepath.ToSlash(root), filepath.ToSlash(daemon.StateDir(h.client)))
		known := slices.ContainsFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, "userknownhostsfile ") && strings.HasSuffix(filepath.ToSlash(line), "/.local/state/openmachine-om/known_hosts")
		})
		if code != 0 || !slices.Contains(lines, proxy) || !known {
			t.Errorf("ssh -G target.om lacks %q or the known hosts in om's state: exit %d, %s\n%s", proxy, code, errout, out)
		}
		if out, errout, code := output(t, h.command("ssh", "target.om", "echo hi"), ""); out != "hi\n" || code != 0 {
			t.Errorf("ssh target.om echo hi = %q, %q, exit %d", out, errout, code)
		}
	})

	t.Run("shell", func(t *testing.T) {
		hosts := ptyHosts(t)
		term := h.terminal(t)
		tips := "MSYS_NO_PATHCONV=1 keeps /x arguments; run a .bat with cmd //c x.bat; python may be the Microsoft Store stub; servers on 127.0.0.1 avoid the firewall prompt"
		waitFor(t, 30*time.Second, "the card", func() bool { return strings.Contains(term.errout.String(), tips) })
		var host windows.Handle
		for _, pid := range ptyHosts(t) {
			if !slices.Contains(hosts, pid) {
				p, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
				if err != nil {
					t.Fatal(err)
				}
				defer windows.CloseHandle(p)
				host = p
			}
		}
		if host == 0 {
			t.Fatal("no pty-host started for the terminal")
		}
		for _, line := range []string{"Personal · Windows", "bash; PowerShell: powershell -NoProfile -Command '…'; cmd: cmd //c …", "om screen"} {
			if !strings.Contains(term.errout.String(), line) {
				t.Errorf("the card lacks %q: %q", line, term.errout.String())
			}
		}
		term.run(t, "uname -s", "_NT-")
		term.run(t, "om screen shot", "om screen shot writes a PNG; redirect it to a file: om screen shot > shot.png")
		send(t, term.ch, "window-change", ssh.Marshal(struct{ Cols, Rows, Width, Height uint32 }{100, 30, 0, 0}))
		term.run(t, "stty size | tr ' ' x", "30x100")
		// INT interrupts sleep: the next command runs long before sleep would end.
		term.run(t, "echo sleeping-$((2+3)); sleep 120", "sleeping-5")
		time.Sleep(time.Second) // for sleep to start
		shown := len(term.out.String())
		send(t, term.ch, "signal", ssh.Marshal(struct{ Signal string }{"INT"}))
		// An interrupt drops what was typed before bash reads it, as in any terminal: type at its next prompt.
		// The prompt's last line is $, which Windows 10 draws with no space after it.
		waitFor(t, 30*time.Second, "a prompt after INT", func() bool { return strings.Contains(term.out.String()[shown:], "\n$") })
		term.run(t, "echo woke-$((6*7))", "woke-42")
		// A disconnect ends the shell with 129, while its & job and its foreground command keep running, and
		// pty-host exits once both have ended.
		term.run(t, "cat /proc/$$/winpid > ~/hangup.pid; "+job("hangup")+" echo started-$((3+4)); "+waits("front"), "started-7")
		// The echo can show before bash has started its two programs, and ending bash first loses them.
		h.started(t, "hangup")
		h.started(t, "front")
		shell := h.process(t, "hangup")
		term.client.Close()
		if code := exitCode(t, shell); code != 129 {
			t.Errorf("a disconnect ended the shell with %d", code)
		}
		time.Sleep(3 * time.Second) // for Core to end too, when an empty job would let pty-host close the console
		h.answers(t, "hangup")
		h.answers(t, "front")
		if ev, err := windows.WaitForSingleObject(host, 30000); ev != windows.WAIT_OBJECT_0 {
			t.Errorf("pty-host still runs once the shell's programs have ended: %v", err)
		}
	})

	t.Run("restart", func(t *testing.T) {
		// A program left running survives its channel's close and an om restart.
		if _, errout, code := output(t, h.command("ssh", "target.om", job("restart")), ""); code != 0 {
			t.Fatalf("ssh target.om: exit %d, %s", code, errout)
		}
		h.stop()
		h.stop = runFor(t, h.core)
		h.reached(t)
		h.answers(t, "restart")
		// Killing om, here ending the target's daemon, ends an open shell with 129, while its & job keeps running.
		term := h.terminal(t)
		term.run(t, "cat /proc/$$/winpid > ~/kill.pid; "+job("kill")+" echo started-$((4+4))", "started-8")
		h.started(t, "kill")
		shell := h.process(t, "kill")
		h.stop()
		if code := exitCode(t, shell); code != 129 {
			t.Errorf("ending om ended the shell with %d", code)
		}
		time.Sleep(3 * time.Second)
		h.answers(t, "kill")
	})
}

// startWindows starts the sessions with Core, the target in a new HOME and the client in this account's profile,
// where Windows' OpenSSH reads ~, with the root om.exe that the client's ssh_config names built from ./cmd/om.
// It skips where it would change a real install, and removes or puts back what it changes.
func startWindows(t *testing.T) *sessions {
	python, bash := os.Getenv("OM_CORE_PYTHON"), os.Getenv("OM_BASH")
	if python == "" || bash == "" {
		t.Skip("NOT RUN: set OM_CORE_PYTHON to a Python with Core installed and OM_BASH to Git for Windows' folder")
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("NOT RUN: om runs elevated on Windows; run the tests elevated")
	}
	// A Hub that never answers the request that exports Windows' roots, which sessions do not wait for.
	var asked, ended atomic.Bool
	hub := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked.Store(true)
		<-r.Context().Done()
		ended.Store(true)
	}))
	t.Cleanup(func() { hub.CloseClientConnections(); hub.Close() })
	saved := daemon.HubOrigin
	daemon.HubOrigin = hub.URL
	t.Cleanup(func() { daemon.HubOrigin = saved })
	n := startNetwork(t)
	profile, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := daemon.RootOM()
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(profile, ".local/state/openmachine-connector")
	for _, p := range []string{root, daemon.StateDir(profile), identity} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Skipf("NOT RUN: %s exists, and these tests never change an installed om", p)
		}
	}
	t.Cleanup(func() { os.RemoveAll(daemon.StateDir(profile)); os.RemoveAll(identity) })
	// The target stands in for another account, whose profile is its HOME: Core reads the profile, and the
	// routing folders under it, from USERPROFILE, which a .pth file in Core's Python sets to HOME.
	site, err := exec.Command(python, "-I", "-c", "import sysconfig; print(sysconfig.get_path('purelib'))").Output()
	if err != nil {
		t.Fatal(err)
	}
	pth := filepath.Join(strings.TrimSpace(string(site)), "om-test-profile.pth")
	if err := os.WriteFile(pth, []byte(`import os; os.environ["USERPROFILE"] = os.environ.get("HOME", os.environ["USERPROFILE"])`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(pth) })
	config := filepath.Join(profile, ".ssh", "config") // which the client's daemon adds its Include to
	switch saved, err := os.ReadFile(config); {
	case err == nil:
		t.Cleanup(func() { os.WriteFile(config, saved, 0o600) })
	case errors.Is(err, os.ErrNotExist):
		t.Cleanup(func() { os.Remove(config) })
	default:
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(root); os.Remove(filepath.Dir(root)) })
	if out, err := exec.Command("go", "build", "-o", root, "github.com/OpenMachineLabs/openmachine/cmd/om").CombinedOutput(); err != nil {
		t.Fatalf("go build om: %v\n%s", err, out)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	login := u.Username[strings.LastIndex(u.Username, `\`)+1:] // DOMAIN\name
	h := startSessions(t, n, daemon.Core{Python: python, Args: []string{"--state-dir", t.TempDir()}, Login: login, Bash: bash}, profile)
	if ended.Load() {
		t.Fatal("ssh target.om ran only once om's request to the Hub ended")
	}
	waitFor(t, time.Minute, "om's request to the Hub", asked.Load)
	return h
}

// dial connects to target.om as the client's ssh does, through the client's daemon.
func (h *sessions) dial(t *testing.T) *ssh.Client {
	ours, theirs := net.Pipe()
	go func() {
		daemon.Proxy(daemon.StateDir(h.client), "target.om", theirs, theirs)
		theirs.Close()
	}()
	c, chans, reqs, err := ssh.NewClientConn(ours, "target.om", &ssh.ClientConfig{User: h.core.Login, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		t.Fatal(err)
	}
	client := ssh.NewClient(c, chans, reqs)
	t.Cleanup(func() { client.Close() })
	return client
}

// channel opens a session channel, and returns it and what its command exits with, -1 for no exit status.
func channel(t *testing.T, c *ssh.Client) (ssh.Channel, <-chan int) {
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		t.Fatal(err)
	}
	status := make(chan int, 1)
	go func() {
		code := -1
		for r := range reqs {
			var p struct{ Status uint32 }
			if r.Type == "exit-status" && ssh.Unmarshal(r.Payload, &p) == nil {
				code = int(p.Status)
			}
		}
		status <- code
	}()
	return ch, status
}

// send sends the channel request name with payload, which the target must accept.
func send(t *testing.T, ch ssh.Channel, name string, payload []byte) {
	t.Helper()
	if ok, err := ch.SendRequest(name, true, payload); !ok || err != nil {
		t.Fatalf("%s answered %v, %v", name, ok, err)
	}
}

// terminal is an interactive shell on the target, on a connection of its own.
type terminal struct {
	client      *ssh.Client
	ch          ssh.Channel
	out, errout syncBuffer // what the terminal shows, and the card
}

// terminal opens a shell in an 80 by 24 xterm on the target.
func (h *sessions) terminal(t *testing.T) *terminal {
	term := &terminal{client: h.dial(t)}
	term.ch, _ = channel(t, term.client)
	send(t, term.ch, "pty-req", ssh.Marshal(struct {
		Term                      string
		Cols, Rows, Width, Height uint32
		Modes                     string
	}{"xterm", 80, 24, 0, 0, ""}))
	send(t, term.ch, "shell", nil)
	go io.Copy(&term.out, term.ch)
	go io.Copy(&term.errout, term.ch.Stderr())
	return term
}

// run types line into the terminal and waits until it shows want.
func (term *terminal) run(t *testing.T, line, want string) {
	t.Helper()
	if _, err := io.WriteString(term.ch, line+"\r"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(term.out.String(), want); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%q did not print %q; the terminal shows %q", line, want, term.out.String())
		}
	}
}

// waits is a bash command that writes name.started in the target's HOME as it starts, then name.alive once the
// test writes name.go there, for a few minutes at most, in a bash of its own: a program bash starts, as `sleep 600`
// is. job runs it in the background.
func waits(name string) string {
	return fmt.Sprintf(`bash -c 'cd && : > %[1]s.started; for i in $(seq 600); do [ -e %[1]s.go ] && { : > %[1]s.alive; break; }; sleep 0.2; done' >/dev/null 2>&1`, name)
}

func job(name string) string { return waits(name) + " &" }

// ptyHosts are the process IDs of the om pty-host processes the daemons in this test process started.
func ptyHosts(t *testing.T) []uint32 {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snap)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var hosts []uint32
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ParentProcessID == uint32(os.Getpid()) && strings.EqualFold(windows.UTF16ToString(e.ExeFile[:]), filepath.Base(self)) {
			hosts = append(hosts, e.ProcessID)
		}
	}
	return hosts
}

// started waits until the job name has started.
func (h *sessions) started(t *testing.T, name string) {
	t.Helper()
	waitFor(t, 30*time.Second, "the job "+name+" to start", func() bool {
		_, err := os.Stat(filepath.Join(h.target, name+".started"))
		return err == nil
	})
}

// answers checks that the job name still runs: it answers once told to.
func (h *sessions) answers(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.target, name+".go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "the job "+name+" to answer", func() bool {
		_, err := os.Stat(filepath.Join(h.target, name+".alive"))
		return err == nil
	})
}

// process opens the shell whose Windows process ID it wrote to name.pid in the target's HOME.
func (h *sessions) process(t *testing.T, name string) windows.Handle {
	b, _ := os.ReadFile(filepath.Join(h.target, name+".pid"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	p, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatalf("the shell %q: %v", b, err)
	}
	t.Cleanup(func() { windows.CloseHandle(p) })
	return p
}

// exitCode waits for the process p to end and returns its exit code.
func exitCode(t *testing.T, p windows.Handle) uint32 {
	t.Helper()
	if ev, err := windows.WaitForSingleObject(p, 30000); ev != windows.WAIT_OBJECT_0 {
		t.Fatalf("the shell is still running: %v", err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p, &code); err != nil {
		t.Fatal(err)
	}
	return code
}

// account is this account's SID.
func account(t *testing.T) *windows.SID {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return u.User.Sid
}

var impersonateAnonymousToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateAnonymousToken")

// anonymously runs f on a thread that acts as the anonymous account.
func anonymously(f func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if ok, _, err := impersonateAnonymousToken.Call(uintptr(windows.CurrentThread())); ok == 0 {
		return err
	}
	defer windows.RevertToSelf()
	return f()
}

// msys is how Git for Windows' programs name the Windows path p: /c/Users/... for C:\Users\....
func msys(p string) string { return "/" + strings.ToLower(p[:1]) + filepath.ToSlash(p[2:]) }

// accountEnv sets the account's own variable name in the registry to value until t ends.
func accountEnv(t *testing.T, name, value string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { k.Close() })
	switch old, _, err := k.GetStringValue(name); {
	case errors.Is(err, registry.ErrNotExist):
		t.Cleanup(func() { k.DeleteValue(name) })
	case err != nil:
		t.Fatal(err)
	default:
		t.Cleanup(func() { k.SetStringValue(name, old) })
	}
	if err := k.SetStringValue(name, value); err != nil {
		t.Fatal(err)
	}
}

// addPath adds dir to the account's own PATH in the registry until t ends, and returns it.
func addPath(t *testing.T, dir string) string {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { k.Close() })
	old, kind, err := k.GetStringValue("Path")
	switch {
	case errors.Is(err, registry.ErrNotExist):
		t.Cleanup(func() { k.DeleteValue("Path") })
		err = k.SetExpandStringValue("Path", dir)
	case err != nil:
	case kind == registry.EXPAND_SZ:
		t.Cleanup(func() { k.SetExpandStringValue("Path", old) })
		err = k.SetExpandStringValue("Path", old+";"+dir)
	default:
		t.Cleanup(func() { k.SetStringValue("Path", old) })
		err = k.SetStringValue("Path", old+";"+dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// blockEvent is an event 3077 that Code Integrity wrote on a PC with Smart App Control on, with its process ID,
// account, file, policy name and policy GUID left out.
const blockEvent = `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System>` +
	`<Provider Name='Microsoft-Windows-CodeIntegrity' Guid='{4ee76bd8-3cf4-44a0-a0ac-3937643e37a3}'/><EventID>3077</EventID>` +
	`<Version>5</Version><Level>2</Level><Task>18</Task><Opcode>111</Opcode><Keywords>0x8000000000000000</Keywords>` +
	`<TimeCreated SystemTime='2026-12-08T10:50:12.1234567Z'/><EventRecordID>580</EventRecordID>` +
	`<Correlation ActivityID='{36968b8c-8788-0001-178d-a3368887dd01}'/><Execution ProcessID='%d' ThreadID='32032'/>` +
	`<Channel>Microsoft-Windows-CodeIntegrity/Operational</Channel><Computer>pc</Computer><Security UserID='%s'/></System>` +
	`<EventData><Data Name='FileNameLength'>52</Data><Data Name='File Name'>%s</Data><Data Name='ProcessNameLength'>53</Data>` +
	`<Data Name='Process Name'>\Device\HarddiskVolume3\Program Files\Git\usr\bin\bash.exe</Data>` +
	`<Data Name='Requested Signing Level'>2</Data><Data Name='Validated Signing Level'>1</Data><Data Name='Status'>0xc0e90002</Data>` +
	`<Data Name='USN'>0</Data><Data Name='SI Signing Scenario'>1</Data><Data Name='PolicyNameLength'>27</Data>` +
	`<Data Name='PolicyName'>%s</Data><Data Name='PolicyIDLength'>17</Data><Data Name='PolicyID'>27555.1000.240208</Data>` +
	`<Data Name='PolicyGUID'>%s</Data><Data Name='UserWriteable'>false</Data></EventData></Event>`
