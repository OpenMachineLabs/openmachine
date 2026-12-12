package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// The test process stands in for om's supervisor: it runs in a job of its own that allows
// breakaway, as the supervisor's does, so the daemons it runs start Core out of that job even
// where the job around the tests allows none, as a CI runner's. Its name is testJob.
var testJob = fmt.Sprintf(`Local\om-daemon-test-%d`, os.Getpid())

func init() {
	job, err := windows.CreateJobObject(nil, windows.StringToUTF16Ptr(testJob))
	if err == nil {
		limit := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
		_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limit)), uint32(unsafe.Sizeof(limit)))
	}
	if err == nil {
		err = windows.AssignProcessToJobObject(job, windows.CurrentProcess())
	}
	if err != nil {
		panic(err)
	}
}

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
