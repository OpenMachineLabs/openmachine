package daemon

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// Services lists a test listener, on IPv4 and IPv6, by its image's name, and not System's or
// svchost's, which listen on every Windows; the ephemeral range is Windows' default.
func TestListeningOnWindows(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var want []daemon.Listener
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0"} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		want = append(want, daemon.Listener{Addr: netip.MustParseAddrPort(ln.Addr().String()), PID: os.Getpid(),
			Name: strings.TrimSuffix(filepath.Base(self), ".exe")})
	}
	ls, first, last, err := daemon.Listening(context.Background())
	if err != nil || first != 49152 || last != 65535 {
		t.Fatalf("Listening: %v, the range %d-%d", err, first, last)
	}
	for _, l := range want {
		if !slices.Contains(ls, l) {
			t.Errorf("%+v is not listed in %+v", l, ls)
		}
	}
	for _, l := range ls {
		if l.PID == 4 || strings.EqualFold(l.Name, "svchost") {
			t.Errorf("%+v is listed", l)
		}
	}
}

// localhost:11400 answers this account's processes and refuses another account's: SYSTEM's,
// which a scheduled task runs. Both ask with the same curl.exe, at 127.0.0.1 and [::1].
func TestLocalRefusesAnotherAccount(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go daemon.NewLocal(&computer{}, "dev-self", port).Serve(ctx, port)
	waitFor(t, 10*time.Second, "the entry on both addresses", func() bool {
		for _, host := range []string{"127.0.0.1", "[::1]"} {
			res, err := http.Get("http://" + host + ":" + port + "/")
			if err != nil {
				return false
			}
			res.Body.Close()
		}
		return true
	})

	dir := t.TempDir()
	script, answers := filepath.Join(dir, "ask.cmd"), filepath.Join(dir, "answers")
	if err := os.WriteFile(script, []byte(strings.NewReplacer("PORT", port, "OUT", answers).Replace(
		`"%SystemRoot%\System32\curl.exe" -s -g -o NUL -o NUL -w "%%{http_code} " http://127.0.0.1:PORT/ http://[::1]:PORT/ > "OUT.tmp"`+"\r\n"+
			`move /y "OUT.tmp" "OUT" > NUL`+"\r\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func(who string) string {
		waitFor(t, time.Minute, who+"'s answers", func() bool { _, err := os.Stat(answers); return err == nil })
		b, _ := os.ReadFile(answers)
		os.Remove(answers)
		return string(b)
	}
	if out, err := exec.Command("cmd", "/c", script).CombinedOutput(); err != nil {
		t.Fatalf("ask.cmd: %v\n%s", err, out)
	}
	if got := read("this account"); got != "404 404 " {
		t.Fatalf("this account's process got %q, want 404 at both", got)
	}

	task := "om-test-" + strconv.Itoa(os.Getpid())
	schtasks := func(args ...string) {
		if out, err := exec.Command("schtasks", args...).CombinedOutput(); err != nil {
			t.Fatalf("schtasks %v: %v\n%s", args, err, out)
		}
	}
	schtasks("/Create", "/TN", task, "/TR", `"`+script+`"`, "/SC", "ONCE", "/ST", "00:00", "/RU", "SYSTEM", "/F")
	t.Cleanup(func() { exec.Command("schtasks", "/Delete", "/TN", task, "/F").Run() })
	schtasks("/Run", "/TN", task)
	if got := read("SYSTEM"); got != "000 000 " {
		t.Fatalf("SYSTEM's process got %q, want no answer at either", got)
	}
}
