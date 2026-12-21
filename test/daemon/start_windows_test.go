package daemon

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// This test binary is also om update and om move for the daemon, which
// starts its own executable: each records its command line, its input and
// whether it runs in the tests' job, OM_STUB_JOB, in OM_STUB_DIR.
func init() {
	om["update"], om["move"] = started, started
}

func started([]string) int {
	input, _ := io.ReadAll(os.Stdin)
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	var in int32
	if job, _, _ := kernel.NewProc("OpenJobObjectW").Call(0x0004, 0, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(os.Getenv("OM_STUB_JOB"))))); job != 0 { // JOB_OBJECT_QUERY
		kernel.NewProc("IsProcessInJob").Call(uintptr(windows.CurrentProcess()), job, uintptr(unsafe.Pointer(&in)))
		windows.CloseHandle(windows.Handle(job))
	}
	line := fmt.Sprintf("%s\n%s\nin the tests' job: %v", windows.UTF16PtrToString(windows.GetCommandLine()), input, in != 0)
	os.WriteFile(filepath.Join(os.Getenv("OM_STUB_DIR"), os.Args[1]), []byte(line), 0o600)
	return 0
}

// TestStartOutsideTheJob: the daemon starts om update and om move out of its
// supervisor's job, so that they outlive it, and gives a move's secret only on
// its input.
func TestStartOutsideTheJob(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OM_STUB_DIR", dir)
	t.Setenv("OM_STUB_JOB", testJob)
	const secret = "ommove_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	if !daemon.StartUpdate() || !daemon.StartMove(secret) {
		t.Fatal("om update or om move did not start")
	}
	for command, input := range map[string]string{"update": "", "move": secret} {
		var b []byte
		waitFor(t, 10*time.Second, "om "+command, func() bool {
			var err error
			b, err = os.ReadFile(filepath.Join(dir, command))
			return err == nil
		})
		lines := strings.Split(string(b), "\n")
		want := command
		if command == "update" {
			want += " -from-daemon"
		}
		if !strings.HasSuffix(lines[0], " "+want) || lines[1] != input || lines[2] != "in the tests' job: false" {
			t.Errorf("om %s ran as %q", command, lines)
		}
	}
}
