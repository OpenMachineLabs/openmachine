package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// TestAppProcess is a process of TestAppOnWindows's tree, as OM_TEST_APP names it: an app,
// which runs ssh, or ssh, which prints the app that ran it, as om proxy finds it.
func TestAppProcess(t *testing.T) {
	switch os.Getenv("OM_TEST_APP") {
	case "app":
		self, _ := os.Executable()
		ssh := exec.Command(self, "-test.run=^TestAppProcess$")
		ssh.Env, ssh.Stdout = append(os.Environ(), "OM_TEST_APP=ssh"), os.Stdout
		if ssh.Run() != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "ssh":
		fmt.Print(daemon.App(os.Getpid(), daemon.Process))
		os.Exit(0)
	}
}

// An app label from a claude.exe parent, and from a parent whose command line starts with Codex.EXE.
func TestAppOnWindows(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, c := range []struct{ image, argv0, want string }{
		{"claude.exe", "", "Claude Code"},
		{"node.exe", `C:\Tools\Codex.EXE`, "Codex"},
	} {
		path := filepath.Join(dir, c.image)
		if err := os.WriteFile(path, b, 0o755); err != nil {
			t.Fatal(err)
		}
		app := exec.Command(path, "-test.run=^TestAppProcess$")
		if c.argv0 != "" {
			app.Args[0] = c.argv0
		}
		app.Env = append(os.Environ(), "OM_TEST_APP=app")
		if out, err := app.Output(); err != nil || string(out) != c.want {
			t.Errorf("the app of ssh under %s %q is %q, %v; want %s", c.image, c.argv0, out, err, c.want)
		}
	}
}
