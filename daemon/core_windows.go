package daemon

import (
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Both runtimes run with -X utf8: -I ignores PYTHONUTF8, and without it Python
// writes pipes in the system code page.
var coreFlags = []string{"-I", "-X", "utf8", "-m", "openmachine_access"}

// prepare runs a Core command hidden, outside the supervisor's job, in the
// profile folder, with the account's own environment and nothing of this
// daemon's.
func (c Core) prepare(cmd *exec.Cmd) {
	env, err := c.environment()
	if err != nil {
		cmd.Err = err
	}
	cmd.Env, cmd.Dir = env, c.Home
	cmd.SysProcAttr = detached()
}

// detached is how the daemon starts every process: with a hidden console, and
// out of the supervisor's job, so that ending the supervisor or the daemon
// ends none of them.
func detached() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_BREAKAWAY_FROM_JOB}
}

// group does nothing: om runs no folder check on Windows, where Core has
// only Full access.
func group(*exec.Cmd) {}

// environment is a session's environment, and Core's: the account's own,
// made from its token so that PATH changes since om started reach new
// sessions, with the bundled bash first on PATH and its MSYS without noglob,
// with which the runtime would split a quoted argument.
func (c Core) environment() ([]string, error) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE, &token); err != nil {
		return nil, err
	}
	env, err := token.Environ(false)
	token.Close()
	if err != nil {
		return nil, err
	}
	path := ""
	set := []string{
		"HOME=" + c.Home,
		"MSYSTEM=UCRT64",
		"MSYS2_PATH_TYPE=inherit",
		"MSYS2_ARG_CONV_EXCL=/p:;/t:;/m:;/v:",
		"PYTHONUTF8=1",
		"BASH_ENV=" + filepath.Join(c.Bash, `etc\profile.d\om.sh`),
	}
	env = slices.DeleteFunc(env, func(kv string) bool {
		name, value, _ := strings.Cut(kv, "=")
		if strings.EqualFold(name, "PATH") {
			path = value
			return true
		}
		return slices.ContainsFunc(set, func(s string) bool { return strings.EqualFold(name, s[:strings.IndexByte(s, '=')]) })
	})
	path = filepath.Join(c.Bash, `ucrt64\bin`) + ";" + filepath.Join(c.Bash, `usr\bin`) + ";" + path
	for i, kv := range env {
		if name, value, _ := strings.Cut(kv, "="); strings.EqualFold(name, "MSYS") {
			env[i] = name + "=" + strings.Join(slices.DeleteFunc(strings.Fields(value), func(o string) bool { return strings.EqualFold(o, "noglob") }), " ")
		}
	}
	return append(append(env, "PATH="+path), set...), nil
}

// session starts one channel's command and returns it once Core admitted it:
// on tty through om pty-host, which holds its pseudo console, or else with
// stdio as Core's standard handles and a hidden console of its own. Core runs
// in a job of the session's own, which never kills on close, and the command
// and what it starts inherit it. Nothing may leave it, as bash's runtime would
// for each program it starts, so pty-host keeps the console while one runs.
func (c Core) session(r coreRequest, tty *pty, stdio [3]*os.File) (*launched, error) {
	job, err := windows.CreateJobObject(inheritable(), nil)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(job)
	env, err := c.environment()
	if err != nil {
		return nil, err
	}
	add, notice := SessionProxy(env)
	control, client, err := controlPipe()
	if err != nil {
		return nil, err
	}
	defer control.Close()
	argv := c.argv("session", "--control-handle", handle(client), "--bash", c.Bash)
	inherit := []syscall.Handle{syscall.Handle(client)}
	var cmd *exec.Cmd
	stderr := stdio[2]
	if tty == nil {
		io.WriteString(stdio[2], notice)
		cmd = exec.Command(argv[0], argv[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio[0], stdio[1], stdio[2]
	} else {
		ends, err := tty.pipes()
		if err != nil {
			windows.CloseHandle(client)
			return nil, err
		}
		defer func() {
			for _, f := range ends {
				f.Close()
			}
		}()
		stderr = ends[1]
		io.WriteString(ends[1], notice)
		self, err := os.Executable()
		if err != nil {
			windows.CloseHandle(client)
			return nil, err
		}
		cmd = exec.Command(self, slices.Concat([]string{"pty-host", "-cols", strconv.Itoa(int(tty.cols)), "-rows", strconv.Itoa(int(tty.rows)),
			"-in", handle(windows.Handle(ends[0].Fd())), "-out", handle(windows.Handle(ends[1].Fd())), "-control", handle(windows.Handle(ends[2].Fd())),
			"-job", handle(job), "-core", handle(client), "--"}, argv)...)
		for _, f := range ends {
			inherit = append(inherit, syscall.Handle(f.Fd()))
		}
		inherit = append(inherit, syscall.Handle(job))
	}
	cmd.Env, cmd.Dir = append(env, add...), c.Home
	cmd.SysProcAttr = detached()
	cmd.SysProcAttr.AdditionalInheritedHandles = inherit
	// Before any process is in the job, so that each one counts as the session's.
	unwatch, err := watchSession(job, stderr)
	if err != nil {
		windows.CloseHandle(client)
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			unwatch()
		}
	}()
	err = cmd.Start()
	windows.CloseHandle(client)
	if err != nil {
		return nil, errLauncher
	}
	if tty == nil {
		if err := assign(job, cmd.Process.Pid); err != nil {
			cmd.Process.Kill() // before any request reached it
			cmd.Wait()
			return nil, errLauncher
		}
	}
	pid, err := admit(control, r, cmd)
	if err != nil {
		return nil, err
	}
	go cmd.Wait() // Core exits once control closes, and pty-host once the session's job is empty
	// Core holds the command until control closes, so pid names it.
	process, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err == nil && tty != nil {
		if err = tty.attach(process, cmd.Process.Pid); err != nil {
			windows.CloseHandle(process)
		}
	}
	if err != nil {
		return nil, &coreDenied{"launch_unverified", fmt.Sprintf("the command Core started could not be opened (%v); it may be running in its lifetime", err), "effect_unknown"}
	}
	started = true
	return &launched{process, unwatch}, nil
}

// controlPipe returns om's end of a new duplex pipe of one instance that
// only SYSTEM and this account can open, and its client end, which om opens
// now and Core inherits.
func controlPipe() (*os.File, windows.Handle, error) {
	sa, err := accountOnly()
	if err != nil {
		return nil, 0, err
	}
	name, _ := windows.UTF16PtrFromString(`\\.\pipe\openmachine-core-` + random())
	server, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_BYTE|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, sa)
	if err != nil {
		return nil, 0, err
	}
	client, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, inheritable(), windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		windows.CloseHandle(server)
		return nil, 0, err
	}
	return os.NewFile(uintptr(server), "control"), client, nil
}

// accountSDDL is a DACL that grants only SYSTEM and this account.
func accountSDDL() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return "D:P(A;;GA;;;SY)(A;;GA;;;" + u.User.Sid.String() + ")", nil
}

func accountOnly() (*windows.SecurityAttributes, error) {
	sddl, err := accountSDDL()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func inheritable() *windows.SecurityAttributes {
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
}

// handle is h as a command-line argument.
func handle(h windows.Handle) string { return strconv.FormatUint(uint64(h), 10) }

// assign puts the process pid in job.
func assign(job windows.Handle, pid int) error {
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(p)
	return windows.AssignProcessToJobObject(job, p)
}

// RootOM is the om.exe on PATH, a link to the current version's, which every
// file om writes for another program names.
func RootOM() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	return filepath.Join(dir, "OpenMachine", "om.exe"), err
}

// hookOM is the om that memory setup writes into agents' hooks: the root om.exe, with /.
func hookOM(string) string {
	om, err := omClient()
	if err != nil {
		log.Printf("native: memory sync: %v", err)
	}
	return om
}

// omClient is the om other programs run: the root om.exe, with /.
func omClient() (string, error) {
	exe, err := RootOM()
	return filepath.ToSlash(exe), err
}
