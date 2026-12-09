package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// coreScript writes the shell script body in home, the script's HOME, and
// returns a Core whose interpreter, python.cmd, runs it with the bash of
// OM_BASH, a Git for Windows or MSYS2 folder in place of the bundled bash.
func coreScript(t *testing.T, home, body string) daemon.Core {
	bash := os.Getenv("OM_BASH")
	if bash == "" {
		t.Skip("NOT RUN: Core's stand-in is a shell script, which needs OM_BASH")
	}
	cmd := `@"` + filepath.Join(bash, `usr\bin\bash.exe`) + `" "%~dp0python" %*` + "\r\n"
	for name, content := range map[string]string{"python": "#!/bin/sh\n" + body, "python.cmd": cmd} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return daemon.Core{Python: filepath.Join(home, "python.cmd"), Home: home, Bash: bash}
}
