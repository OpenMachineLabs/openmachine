//go:build !windows

package daemon

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// coreScript writes the shell script body as Core's interpreter in home, the
// script's HOME, and returns that Core.
func coreScript(t *testing.T, home, body string) daemon.Core {
	path := filepath.Join(home, "python")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return daemon.Core{Python: path, Home: home}
}

// core returns a Core whose interpreter is a shell script with body; the
// script's HOME is its directory.
func core(t *testing.T, body string) daemon.Core {
	c := coreScript(t, t.TempDir(), body)
	c.Args = []string{"--config", "C", "--state-dir", "S"}
	return c
}

// A second daemon must be able to reuse the broker address of detached jobs.
func TestDaemonReleasesBrokerPort(t *testing.T) {
	_, srv := codeCloud(t)
	home := newHome(t)
	signIn(t, home, srv.URL, "dev_routes", make([]byte, ed25519.SeedSize))
	onHardware(t, "hardware-A", nil)
	stop := runFor(t, coreScript(t, home, `echo '{"protocol":4,"version":"1.0.0","huggingface":"include"}'`))
	file := filepath.Join(daemon.StateDir(home), "devices", "dev_routes", "huggingface-broker.json")
	var saved struct{ Port int }
	waitFor(t, 10*time.Second, "the broker's saved port", func() bool {
		b, err := os.ReadFile(file)
		return err == nil && json.Unmarshal(b, &saved) == nil && saved.Port > 0
	})
	stop()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", saved.Port))
	if err != nil {
		t.Fatalf("broker port unavailable after daemon shutdown: %v", err)
	}
	ln.Close()
}

// TestCoreFolders checks Workspace folders, which Mac and Linux have: on
// Windows Core admits Full access only.
func TestCoreFolders(t *testing.T) {
	request := []byte(`{"folders":["/Users/me/code"]}`)
	t.Run("one Core process per check, with the request on stdin", func(t *testing.T) {
		c := core(t, `read -r line; printf '{"argv":"%s","stdin":%s,"home":"%s"}\n' "$*" "$line" "$HOME"`)
		out, err := c.Folders(request)
		var got struct {
			Argv, Home string
			Stdin      json.RawMessage
		}
		if err != nil || json.Unmarshal(out, &got) != nil {
			t.Fatalf("Folders = %s, %v", out, err)
		}
		if got.Argv != "-I -m openmachine_access --config C --state-dir S folders" || string(got.Stdin) != string(request) || got.Home != c.Home {
			t.Fatalf("Core ran with %+v", got)
		}
	})

	t.Run("Core's refusal is its answer", func(t *testing.T) {
		out, err := core(t, `echo '{"error":{"code":"folder_missing","index":0}}'`).Folders(request)
		if err != nil || string(out) != `{"error":{"code":"folder_missing","index":0}}` {
			t.Fatalf("Folders = %s, %v", out, err)
		}
	})

	t.Run("an answer up to 64 KiB is returned, and a larger one fails", func(t *testing.T) {
		fill := func(n int) string {
			return fmt.Sprintf(`printf '{"a":"'; head -c %d /dev/zero | tr '\0' x; printf '"}'`, n-8)
		}
		if out, err := core(t, fill(64<<10)).Folders(request); err != nil || len(out) != 64<<10 {
			t.Fatalf("64 KiB answer: %d bytes, %v", len(out), err)
		}
		if out, err := core(t, fill(64<<10+1)).Folders(request); err == nil {
			t.Fatalf("an answer over 64 KiB returned %d bytes", len(out))
		}
	})

	for name, body := range map[string]string{
		"a failed launcher":          `echo '{"folders":[]}'; exit 3`,
		"no JSON object":             `echo '[1]'`,
		"invalid JSON":               `echo '{"folders":'`,
		"no output":                  `exit 0`,
		"a launcher that cannot run": `exec /nonexistent`,
	} {
		t.Run(name+" fails", func(t *testing.T) {
			if out, err := core(t, body).Folders(request); err == nil {
				t.Fatalf("Folders = %s, want an error", out)
			}
		})
	}
}

// TestFolderSocket runs a daemon whose Core echoes a folder check's request
// as its answer, and fails a request holding "fail", while $HOME/hold exists
// after recording it in $HOME/requests. Its Cloud refuses everything: the
// check needs neither a lease nor a connection.
func TestFolderSocket(t *testing.T) {
	saved := daemon.SocketDeadline
	daemon.SocketDeadline = time.Second
	t.Cleanup(func() { daemon.SocketDeadline = saved })
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) }))
	defer cloud.Close()
	home := runDaemon(t, cloud.URL, "dev_folders", `case "$*" in *" folders") ;; *) exit 1 ;; esac
body=$(cat)
echo x >> "$HOME/requests"
while [ -e "$HOME/hold" ]; do sleep 0.05; done
case "$body" in *fail*) exit 3 ;; esac
printf '%s' "$body"
`)
	requests := func() int { b, _ := os.ReadFile(filepath.Join(home, "requests")); return bytes.Count(b, []byte("x")) }
	// check sends raw in one write and ends its side, as a client does, and returns the whole answer.
	check := func(raw string) chan string {
		answer := make(chan string, 1)
		go func() {
			c, err := dialSocket(daemon.StateDir(home))
			if err != nil {
				answer <- err.Error()
				return
			}
			defer c.Close()
			io.WriteString(c, raw)
			c.CloseWrite()
			b, _ := io.ReadAll(c)
			answer <- string(b)
		}()
		return answer
	}
	answer := func(t *testing.T, raw, want string) {
		t.Helper()
		select {
		case got := <-check(raw):
			if got != want {
				t.Fatalf("answer to %.40q = %.80q, want %.80q", raw, got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no answer to %.40q", raw)
		}
	}
	const unavailable = `{"error":{"code":"folders_unavailable"}}` + "\n"

	t.Run("the body after the first line reaches Core and its answer, refusal included, comes back", func(t *testing.T) {
		answer(t, "folders\n"+`{"folders":["/Users/me/code"]}`, `{"folders":["/Users/me/code"]}`+"\n")
		answer(t, "folders\n"+`{"error":{"code":"folder_access_denied","index":1}}`, `{"error":{"code":"folder_access_denied","index":1}}`+"\n")
	})

	t.Run("a body up to 64 KiB is checked, and a larger one or a failed Core is unavailable", func(t *testing.T) {
		pad := func(n int) string { return `{"a":"` + strings.Repeat("x", n-8) + `"}` }
		answer(t, "folders\n"+pad(64<<10), pad(64<<10)+"\n")
		before := requests()
		answer(t, "folders\n"+pad(64<<10+1), unavailable)
		if requests() != before {
			t.Fatal("Core ran for a body over 64 KiB")
		}
		answer(t, "folders\n"+`{"fail":true}`, unavailable)
		answer(t, "folders\n[1]", unavailable)
		answer(t, "folders extra\n{}", "")
	})

	t.Run("checks run one at a time, and a second one waits", func(t *testing.T) {
		os.WriteFile(filepath.Join(home, "hold"), nil, 0o600)
		before := requests()
		first := check("folders\n" + `{"n":1}`)
		waitFor(t, 10*time.Second, "the first check to reach Core", func() bool { return requests() == before+1 })
		second := check("folders\n" + `{"n":2}`)
		time.Sleep(500 * time.Millisecond)
		if requests() != before+1 {
			t.Fatal("a second check started while the first ran")
		}
		os.Remove(filepath.Join(home, "hold"))
		if a, b := <-first, <-second; a != `{"n":1}`+"\n" || b != `{"n":2}`+"\n" {
			t.Fatalf("answers %q, %q", a, b)
		}
	})

	t.Run("a check, and one that waited for it, outlive the deadline of dial and status", func(t *testing.T) {
		os.WriteFile(filepath.Join(home, "hold"), nil, 0o600)
		before := requests()
		slow := check("folders\n" + `{"n":3}`)
		waitFor(t, 10*time.Second, "the slow check to reach Core", func() bool { return requests() == before+1 })
		waiting := check("folders\n" + `{"n":4}`)
		time.Sleep(daemon.SocketDeadline + 2*time.Second)
		os.Remove(filepath.Join(home, "hold"))
		if a, b := <-slow, <-waiting; a != `{"n":3}`+"\n" || b != `{"n":4}`+"\n" {
			t.Fatalf("answers after the deadline = %q, %q", a, b)
		}
	})
}
