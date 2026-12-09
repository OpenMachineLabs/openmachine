package daemon

import "testing"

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
