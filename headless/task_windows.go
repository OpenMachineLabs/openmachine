package headless

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

const taskName = `\OpenMachine\om`

// taskXML is the task: the account's, elevated, started at its logon,
// unlock, console and remote connect and every 5 minutes, one at a time, on
// battery too and without a time limit, running omw.exe supervise.
const taskXML = `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Triggers>
    <LogonTrigger><UserId>%[1]s</UserId></LogonTrigger>
    <SessionStateChangeTrigger><StateChange>SessionUnlock</StateChange><UserId>%[1]s</UserId></SessionStateChangeTrigger>
    <SessionStateChangeTrigger><StateChange>ConsoleConnect</StateChange><UserId>%[1]s</UserId></SessionStateChangeTrigger>
    <SessionStateChangeTrigger><StateChange>RemoteConnect</StateChange><UserId>%[1]s</UserId></SessionStateChangeTrigger>
    <TimeTrigger><StartBoundary>2026-01-01T00:00:00</StartBoundary><Repetition><Interval>PT5M</Interval></Repetition></TimeTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author"><UserId>%[1]s</UserId><LogonType>InteractiveToken</LogonType><RunLevel>HighestAvailable</RunLevel></Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>5</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec><Command>%[2]s</Command><Arguments>supervise</Arguments></Exec>
  </Actions>
</Task>
`

func schtasks(args ...string) ([]byte, error) {
	out, err := exec.Command("schtasks", args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("schtasks %s: %v: %s", args[0], err, bytes.TrimSpace(out))
	}
	return out, nil
}

// registerTask registers the task for this version, replacing any.
func (m *machine) registerTask() error {
	me, err := account()
	if err != nil {
		return err
	}
	var command bytes.Buffer
	xml.EscapeText(&command, []byte(filepath.Join(m.bundle, "omw.exe")))
	text := utf16.Encode([]rune("\ufeff" + fmt.Sprintf(taskXML, me.String(), command.String())))
	b := make([]byte, 2*len(text))
	for i, c := range text {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	// Only administrators can change a file in the install folder, so the task is the one written.
	f, err := os.CreateTemp(Folder(), "task-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		_, err = schtasks("/Create", "/TN", taskName, "/XML", f.Name(), "/F")
	}
	return err
}

// taskState is "missing" when the task is not registered, "off" when it is
// disabled, else "".
func taskState() string {
	if _, err := os.Stat(filepath.Join(os.Getenv("SystemRoot"), `System32\Tasks\OpenMachine\om`)); errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	out, err := schtasks("/Query", "/TN", taskName, "/XML")
	if err != nil {
		return ""
	}
	var task struct {
		Settings struct{ Enabled string }
	}
	d := xml.NewDecoder(bytes.NewReader(out))
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil } // schtasks writes it in the console's code page
	if d.Decode(&task) == nil && task.Settings.Enabled == "false" {
		return "off"
	}
	return ""
}

// repairTask registers a missing task again, enables a disabled one, and
// runs it, which does nothing while it runs.
func (m *machine) repairTask() error {
	switch taskState() {
	case "missing":
		if err := m.registerTask(); err != nil {
			return err
		}
	case "off":
		if _, err := schtasks("/Change", "/TN", taskName, "/ENABLE"); err != nil {
			return err
		}
	}
	_, err := schtasks("/Run", "/TN", taskName)
	return err
}

// endTask ends the task's supervisor, and with it the daemon, and waits up
// to 10 s for its lock to be free.
func (m *machine) endTask() error {
	schtasks("/End", "/TN", taskName) // fails when it is not running
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		f, err := os.OpenFile(m.path("supervise.lock"), os.O_RDWR|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err == nil {
			free := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}) == nil
			f.Close()
			if free {
				return nil
			}
		}
	}
	return errors.New("Open Machine's supervisor did not stop within 10 seconds")
}

// restartTask restarts om on the version the task now names.
func (m *machine) restartTask() error {
	if err := m.endTask(); err != nil {
		return err
	}
	_, err := schtasks("/Run", "/TN", taskName)
	return err
}

// stopTask disables and ends the task, so that om stays stopped.
func (m *machine) stopTask() error {
	if taskState() != "missing" {
		if _, err := schtasks("/Change", "/TN", taskName, "/DISABLE"); err != nil {
			return err
		}
	}
	if err := m.endTask(); err != nil {
		return errors.Join(err, m.repairTask())
	}
	return nil
}

// deleteTask removes the task, if it is there.
func deleteTask() error {
	if taskState() == "missing" {
		return nil
	}
	_, err := schtasks("/Delete", "/TN", taskName, "/F")
	return err
}
