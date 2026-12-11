package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// A broker whose first request to the Hub failed starts once the Hub answers, within HubRetry, not
// at Core's next answer.
func TestHuggingFaceStartsOnceTheHubAnswers(t *testing.T) {
	defer func(every time.Duration) { daemon.HubRetry = every }(daemon.HubRetry)
	daemon.HubRetry = 200 * time.Millisecond
	var heads atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if heads.Add(1) == 1 {
			panic(http.ErrAbortHandler) // the first request gets no answer
		}
	}))
	defer hub.Close()
	defer func(origin string) { daemon.HubOrigin = origin }(daemon.HubOrigin)
	daemon.HubOrigin = hub.URL
	_, srv := codeCloud(t)
	home := runDaemon(t, srv.URL, "dev_hub", `case "$*" in *" capabilities") ;; *) exit 1 ;; esac
printf '{"protocol":4,"version":"1.0.0","huggingface":"include","policies":{"full_access":"available","read_only":"sandbox_unavailable","workspace":"sandbox_unavailable"}}\n'
`)
	waitFor(t, 10*time.Second, "the broker's bundle", func() bool {
		_, err := os.Stat(filepath.Join(daemon.StateDir(home), "huggingface-routing", "ca.pem"))
		return err == nil
	})
}
