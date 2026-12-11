package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// A session's client verifies huggingface.co with the bundle the broker exports from Windows' ROOT
// store. It needs the network, as the broker's start does on Windows.
func TestHuggingFaceRootsOnWindows(t *testing.T) {
	_, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	m.start(t)
	res, err := m.client(t).Head("https://huggingface.co")
	if err != nil {
		t.Fatalf("huggingface.co with the exported roots: %v", err)
	}
	res.Body.Close()
}

// hubDaemon runs om with a Core whose answer starts the Hugging Face broker, and hub as the Hub, which
// om asks again each 200 ms while it does not answer.
func hubDaemon(t *testing.T, hub http.HandlerFunc) string {
	every, origin := daemon.HubRetry, daemon.HubOrigin
	t.Cleanup(func() { daemon.HubRetry, daemon.HubOrigin = every, origin })
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	daemon.HubRetry, daemon.HubOrigin = 200*time.Millisecond, srv.URL
	_, cloud := codeCloud(t)
	return runDaemon(t, cloud.URL, "dev_hub", `case "$*" in *" capabilities") ;; *) exit 1 ;; esac
printf '{"protocol":4,"version":"1.0.0","huggingface":"include","policies":{"full_access":"available","read_only":"sandbox_unavailable","workspace":"sandbox_unavailable"}}\n'
`)
}

// A broker whose first request to the Hub failed starts once the Hub answers, within HubRetry, not
// at Core's next answer.
func TestHuggingFaceStartsOnceTheHubAnswers(t *testing.T) {
	var heads atomic.Int32
	home := hubDaemon(t, func(http.ResponseWriter, *http.Request) {
		if heads.Add(1) == 1 {
			panic(http.ErrAbortHandler) // the first request gets no answer
		}
	})
	waitFor(t, 10*time.Second, "the broker's bundle", func() bool {
		_, err := os.Stat(filepath.Join(daemon.StateDir(home), "huggingface-routing", "ca.pem"))
		return err == nil
	})
}

// A broker that fails once the Hub answered waits for Core's next answer: om does not ask the Hub
// again each HubRetry.
func TestHuggingFaceRetriesOnlyTheHub(t *testing.T) {
	var heads atomic.Int32
	asked, answer := make(chan struct{}), make(chan struct{})
	home := hubDaemon(t, func(http.ResponseWriter, *http.Request) {
		if heads.Add(1) == 1 {
			close(asked)
			<-answer
		}
	})
	reply := sync.OnceFunc(func() { close(answer) })
	t.Cleanup(reply)
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("om did not ask the Hub")
	}
	if err := os.WriteFile(filepath.Join(daemon.StateDir(home), "devices", "dev_hub", "huggingface-passes.json"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	reply()
	time.Sleep(10 * daemon.HubRetry)
	if n := heads.Load(); n != 1 {
		t.Errorf("om asked the Hub %d times, want once", n)
	}
}
