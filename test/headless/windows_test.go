//go:build windows

package headless

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/headless"
	"golang.org/x/sys/windows"
)

// pc is a Windows PC for in-process om commands: a profile and an install
// folder of their own, whose om.exe is version's.
type pc struct {
	t                  *testing.T
	home, folder, self string
}

func newPC(t *testing.T, version string) *pc {
	dir := t.TempDir()
	p := &pc{t: t, home: filepath.Join(dir, "home"), folder: filepath.Join(dir, "OpenMachine")}
	p.self = filepath.Join(p.folder, "versions", version, "connector", "om.exe")
	os.MkdirAll(filepath.Dir(p.self), 0o755)
	os.MkdirAll(p.state(), 0o700)
	os.WriteFile(p.self, nil, 0o755)
	t.Setenv("USERPROFILE", p.home)
	executable, folder, saved := headless.Executable, headless.Folder, headless.Version
	headless.Executable = func() (string, error) { return p.self, nil }
	headless.Folder = func() string { return p.folder }
	headless.Version = version
	t.Cleanup(func() { headless.Executable, headless.Folder, headless.Version = executable, folder, saved })
	return p
}

func (p *pc) state() string { return filepath.Join(p.home, `.local\state\openmachine-om`) }

// installed writes headless.json of an installed version.
func (p *pc) installed(version, downloads string) {
	b := fmt.Appendf(nil, `{"format":1,"release":{"version":%q,"channel":"stable","downloads":%q},"login":"tester","auto_update":true}`, version, downloads)
	if err := os.WriteFile(filepath.Join(p.state(), "headless.json"), b, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pc) om(args ...string) (string, string, int) {
	var out, errOut bytes.Buffer
	code := headless.Main(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestKeepOnlineUnreadableRecord(t *testing.T) {
	p := newPC(t, "0.3.20")
	p.installed("0.3.20", "")
	file := filepath.Join(p.state(), "power.json")
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, code := p.om("set", "keep-online", "off")
	if b, err := os.ReadFile(file); err != nil || string(b) != "{" || out != "" || code == 0 {
		t.Fatalf("off with damaged record: exit %d, %q, record %q: %v", code, out, b, err)
	}
}

func me(t *testing.T) *windows.SID {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := u.User.Sid.Copy()
	return sid
}

// TestInstallCheck: om install -check refuses each failing condition with its
// line, the Administrator protection one before the account's, and takes a deleted local account's owner as none.
func TestInstallCheck(t *testing.T) {
	const (
		unsupported  = "Open Machine needs Windows 11 or Windows 10 22H2 on an x64 PC.\n"
		otherSession = "Open Machine installs only for the signed-in Windows account, which must approve the installer as an administrator itself, not with another account's password. Sign in as an administrator, or make this account one, then run the installer again.\n"
		otherOwner   = "Open Machine is installed for another account on this PC; only that account can uninstall it, in Settings › Apps.\n"
		protected    = "Open Machine does not work with Administrator protection. Turn it off in Windows Security, then restart Windows.\n"
		newer        = "Open Machine 0.4.0 is newer than this installer; nothing was changed. Download the latest from openmachine.app.\n"
	)
	name, _ := windows.ComputerName()
	machine, _, _, err := windows.LookupSID("", name)
	if err != nil {
		t.Fatal(err)
	}
	system, _ := windows.StringToSid("S-1-5-18")
	saved := []any{headless.X64, headless.Build, headless.SignedIn, headless.AdminProtection}
	t.Cleanup(func() {
		headless.X64, headless.Build = saved[0].(func() bool), saved[1].(func() uint32)
		headless.SignedIn, headless.AdminProtection = saved[2].(func() (*windows.SID, error)), saved[3].(func() bool)
	})
	for _, c := range []struct {
		name      string
		x64       bool
		build     uint32
		admin     bool   // Administrator protection
		other     bool   // another account is signed in
		owner     string // the SID in owner, "me" for this account's
		installed string
		want      string
	}{
		{name: "an ARM PC", build: 22631, want: unsupported},
		{name: "Windows 10 21H2", x64: true, build: 19044, want: unsupported},
		{name: "Administrator protection before the account", x64: true, build: 22631, admin: true, other: true, want: protected},
		{name: "another account's elevation", x64: true, build: 22631, other: true, want: otherSession},
		{name: "installed for another account", x64: true, build: 22631, owner: "S-1-5-32-544", want: otherOwner},
		{name: "a newer version installed", x64: true, build: 22631, owner: "me", installed: "0.4.0", want: newer},
		{name: "Windows 10 22H2, first install", x64: true, build: 19045},
		{name: "a deleted account's install", x64: true, build: 26100, owner: machine.String() + "-4242"},
		{name: "this account's older install", x64: true, build: 22631, owner: "me", installed: "0.3.19"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPC(t, "0.3.20")
			headless.X64 = func() bool { return c.x64 }
			headless.Build = func() uint32 { return c.build }
			headless.AdminProtection = func() bool { return c.admin }
			headless.SignedIn = func() (*windows.SID, error) {
				if c.other {
					return system, nil
				}
				return me(t), nil
			}
			if c.owner == "me" {
				c.owner = me(t).String()
			}
			if c.owner != "" {
				os.WriteFile(filepath.Join(p.folder, "owner"), []byte(c.owner), 0o644)
			}
			if c.installed != "" {
				p.installed(c.installed, "https://downloads.example/windows")
			}
			out, errOut, code := p.om("install", "-check")
			if out != "" || errOut != c.want || code != map[bool]int{true: 0, false: 1}[c.want == ""] {
				t.Fatalf("om install -check = %d, %q, %q; want %q", code, out, errOut, c.want)
			}
		})
	}
	for sam, login := range map[string]string{"alice": "alice", "a.b-c_1": "a.b-c_1", "张三": "user", "John Smith": "user", "root": "user", ".hidden": "user"} {
		if got := headless.LoginName(sam); got != login {
			t.Errorf("LoginName(%q) = %q, want %q", sam, got, login)
		}
	}
}

// supervisor is omw.exe supervise of version, with its stub daemon, in a
// copy of the install folder.
type supervisor struct {
	t                     *testing.T
	home, versions, stubs string
}

func newSupervisor(t *testing.T) *supervisor {
	self, _ := os.Executable()
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	// The long form of the folder, as the supervisor reads its own path, not the 8.3 one TEMP may hold.
	dir := t.TempDir()
	long := make([]uint16, windows.MAX_LONG_PATH)
	if n, err := windows.GetLongPathName(windows.StringToUTF16Ptr(dir), &long[0], uint32(len(long))); err == nil {
		dir = windows.UTF16ToString(long[:n])
	}
	s := &supervisor{t: t, home: filepath.Join(dir, "home"), versions: filepath.Join(dir, "OpenMachine", "versions"), stubs: filepath.Join(dir, "stubs")}
	connector := filepath.Join(s.versions, "0.3.20", "connector")
	for _, d := range []string{connector, s.stubs, filepath.Join(s.home, `.local\state\openmachine-om`)} {
		os.MkdirAll(d, 0o700)
	}
	for _, name := range []string{"om.exe", "omw.exe"} {
		if err := os.WriteFile(filepath.Join(connector, name), program, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(s.path("headless.json"), []byte(`{"format":1,"release":{"version":"0.3.20","channel":"stable"},"login":"tester"}`), 0o600)
	return s
}

func (s *supervisor) path(name string) string {
	return filepath.Join(s.home, `.local\state\openmachine-om`, name)
}

// start starts a supervisor, ended with the test, with fail as OM_STUB_FAIL.
func (s *supervisor) start(fail string) *exec.Cmd {
	cmd := exec.Command(filepath.Join(s.versions, "0.3.20", "connector", "omw.exe"), "supervise")
	cmd.Env = append(os.Environ(), "TS_DISABLE_FEATURE=", "USERPROFILE="+s.home, "OM_STUB_DIR="+s.stubs, "OM_STUB_FAIL="+fail)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd
}

// daemons are the daemons the supervisors started: when, their PID and their arguments.
func (s *supervisor) daemons() (started []time.Time, pids []int, lines []string) {
	b, _ := os.ReadFile(filepath.Join(s.stubs, "daemons"))
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if fields := strings.SplitN(line, " ", 3); len(fields) == 3 {
			ms, _ := strconv.ParseInt(fields[0], 10, 64)
			pid, _ := strconv.Atoi(fields[1])
			started, pids, lines = append(started, time.UnixMilli(ms)), append(pids, pid), append(lines, fields[2])
		}
	}
	return
}

// await waits up to limit for n daemons to have started.
func (s *supervisor) await(n int, limit time.Duration) []int {
	s.t.Helper()
	for end := time.Now().Add(limit); ; time.Sleep(20 * time.Millisecond) {
		if _, pids, _ := s.daemons(); len(pids) >= n {
			return pids
		} else if time.Now().After(end) {
			s.t.Fatalf("%d daemons started in %v, want %d", len(pids), limit, n)
		}
	}
}

func exited(t *testing.T, cmd *exec.Cmd, limit time.Duration) int {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode()
	case <-time.After(limit):
		t.Fatalf("%s still runs after %v", cmd.Args, limit)
		return 0
	}
}

func kill(t *testing.T, pid int) {
	p, err := os.FindProcess(pid)
	if err == nil {
		err = p.Kill()
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestSupervise: one supervisor runs this version's daemon and restarts it
// with a growing wait, removes older versions no program uses, and exits once
// Open Machine is uninstalled.
func TestSupervise(t *testing.T) {
	t.Run("a killed daemon is back, a second supervisor exits, uninstalled it exits", func(t *testing.T) {
		s := newSupervisor(t)
		version := filepath.Join(s.versions, "0.3.20")
		first := s.start("")
		pid := s.await(1, 10*time.Second)[0]
		_, _, lines := s.daemons()
		want := fmt.Sprintf(`-core-python %s\core\python\python.exe -bash %s\bash -login tester TS_DISABLE_FEATURE=useproxy`, version, version)
		if lines[0] != want {
			t.Fatalf("the daemon ran with %q, want %q", lines[0], want)
		}
		second := s.start("")
		if code := exited(t, second, 5*time.Second); code != 0 {
			t.Fatalf("a second supervisor exited %d", code)
		}
		kill(t, pid)
		s.await(2, 2*time.Second)
		if _, err := os.Stat(s.path("daemon.crash")); err != nil {
			t.Fatalf("a killed daemon's daemon.crash: %v", err)
		}
		os.Remove(s.path("headless.json"))
		_, pids, _ := s.daemons()
		kill(t, pids[1])
		if code := exited(t, first, 5*time.Second); code != 0 {
			t.Fatalf("the supervisor exited %d once uninstalled", code)
		}
		if _, pids, _ := s.daemons(); len(pids) != 2 {
			t.Fatalf("a daemon started after uninstall: %v", pids)
		}
	})

	t.Run("the wait doubles while the daemon fails at once", func(t *testing.T) {
		s := newSupervisor(t)
		s.start("daemon")
		s.await(4, 15*time.Second)
		started, _, _ := s.daemons()
		for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
			if gap := started[i+1].Sub(started[i]); gap < want || gap > want+time.Second {
				t.Errorf("restart %d after %v, want %v", i+1, gap, want)
			}
		}
		if b, _ := os.ReadFile(s.path("daemon.crash")); !strings.Contains(string(b), "the daemon failed") {
			t.Errorf("daemon.crash holds %q", b)
		}
	})

	t.Run("older versions no program uses are removed", func(t *testing.T) {
		s := newSupervisor(t)
		for _, v := range []string{"0.3.18", "0.3.19", "0.3.21", "0.3.10.delete"} {
			os.MkdirAll(filepath.Join(s.versions, v, "connector"), 0o755)
		}
		used, err := os.Create(filepath.Join(s.versions, "0.3.18", "connector", "om.exe"))
		if err != nil {
			t.Fatal(err)
		}
		defer used.Close()
		s.start("")
		s.await(1, 10*time.Second)
		entries, _ := os.ReadDir(s.versions)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if got := strings.Join(names, " "); got != "0.3.18 0.3.20 0.3.21" {
			t.Fatalf("versions left: %s", got)
		}
	})

	t.Run("a running image keeps its whole version until the next idle start", func(t *testing.T) {
		s := newSupervisor(t)
		old := filepath.Join(s.versions, "0.3.19")
		bin := filepath.Join(old, "bash", "usr", "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		program, err := os.ReadFile(filepath.Join(s.versions, "0.3.20", "connector", "om.exe"))
		if err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(bin, "om.exe")
		if err := os.WriteFile(exe, program, 0o755); err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(bin, "other.txt")
		if err := os.WriteFile(other, []byte("needed"), 0o600); err != nil {
			t.Fatal(err)
		}
		child := exec.Command(exe, "daemon")
		child.Env = append(os.Environ(), "OM_STUB_DIR="+s.stubs)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { child.Process.Kill(); child.Wait() })
		s.await(1, 10*time.Second)
		first := s.start("")
		s.await(2, 10*time.Second)
		if b, err := os.ReadFile(other); err != nil || string(b) != "needed" {
			t.Fatalf("running version lost a sibling file: %q, %v", b, err)
		}
		for _, cmd := range []*exec.Cmd{child, first} {
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			cmd.Wait()
		}
		s.start("")
		s.await(3, 10*time.Second)
		for _, path := range []string{old, old + ".delete"} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("unused version left at %s: %v", path, err)
			}
		}
	})
}

// TestWindowsUpdate: om update verifies the release, refuses an installer
// that does not match it, and runs a matching one silently outside om's job;
// a failing installer is reported until an update succeeds.
func TestWindowsUpdate(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("NOT RUN: om update installs only elevated")
	}
	self, _ := os.Executable()
	// Exercise both the direct command and a detached daemon worker in
	// Task Scheduler's outer job, which does not allow another breakaway.
	scheduled := os.Getenv("OM_TEST_SCHEDULER") != ""
	args := []string{"update"}
	if scheduled {
		args = append(args, "-from-daemon")
	} else {
		t.Run("scheduled worker", func(t *testing.T) {
			cmd := exec.Command(self, "-test.run=^TestWindowsUpdate$")
			cmd.Env = append(os.Environ(), "OM_TEST_SCHEDULER=1")
			cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("scheduled update: %v\n%s", err, b)
			}
		})
	}
	installer, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	public, key, _ := ed25519.GenerateKey(rand.Reader)
	files := map[string][]byte{}
	put := func(path string, b []byte) {
		files["/windows/"+path], files["/windows/"+path+".sig"] = b, ed25519.Sign(key, b)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			w.Write(b)
		} else {
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	saved := headless.ReleaseKey
	headless.ReleaseKey = base64.StdEncoding.EncodeToString(public)
	t.Cleanup(func() { headless.ReleaseKey = saved })
	put("stable.json", []byte(`{"format":1,"channel":"windows-stable","version":"0.3.21"}`))
	files["/windows/0.3.21/OpenMachine-Setup.exe"] = installer
	publish := func(sum []byte) {
		put("0.3.21/manifest.json", fmt.Appendf(nil, `{"format":1,"product":"openmachine-windows","version":"0.3.21","artifacts":{"x86_64":{"file":"OpenMachine-Setup.exe","sha256":%q,"bytes":%d}}}`,
			hex.EncodeToString(sum), len(installer)))
	}
	good := sha256.Sum256(installer)
	const (
		installing = "Installing Open Machine 0.3.21. om restarts in a few seconds; running programs keep running.\n"
		failed     = "Open Machine 0.3.21 did not install (installer exit code 3); 0.3.20 keeps running. Run om update again.\n"
		mismatch   = "The downloaded installer does not match the release; nothing was installed.\n"
	)
	p := newPC(t, "0.3.20")
	p.installed("0.3.20", server.URL+"/windows")
	stubs := t.TempDir()
	t.Setenv("OM_STUB_DIR", stubs)
	run := func(fail, wantOut, wantErr string) {
		t.Helper()
		os.Remove(filepath.Join(stubs, "setup"))
		t.Setenv("OM_STUB_FAIL", fail)
		out, errOut, _ := p.om(args...)
		if out != wantOut || errOut != wantErr {
			t.Fatalf("om update printed %q, %q; want %q, %q", out, errOut, wantOut, wantErr)
		}
		if kept, _ := filepath.Glob(filepath.Join(p.folder, "update-*")); len(kept) > 0 {
			t.Fatal("the download was kept")
		}
	}

	publish(bytes.Repeat([]byte{1}, 32))
	run("", "", mismatch)
	if _, err := os.Stat(filepath.Join(stubs, "setup")); err == nil {
		t.Fatal("an installer that does not match ran")
	}

	publish(good[:])
	run("setup", installing, failed)
	if line := headless.UpdateFailure(p.state(), "0.3.20"); line+"\n" != failed || headless.UpdateFailure(p.state(), "0.3.21") != "" {
		t.Fatalf("installer failure readback: %q", line)
	}
	run("", installing, "")
	setup, _ := os.ReadFile(filepath.Join(stubs, "setup"))
	job, _ := os.ReadFile(filepath.Join(stubs, "setup-job"))
	if string(setup) != "/S\n/NS\n/R" || string(job) != strconv.FormatBool(scheduled) {
		t.Fatalf("the installer ran with %q, in the test job: %s", setup, job)
	}
	if _, err := os.Stat(filepath.Join(p.state(), `updates\last.json`)); err == nil {
		t.Fatal("a successful update kept the failed one's record")
	}
}
