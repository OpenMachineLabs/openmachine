//go:build windows

package headless

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/headless"
	"golang.org/x/sys/windows"
)

// This test binary is also the installer, om and omw.exe the tests run:
// copied as OpenMachine-Setup.exe or om.exe, it records how it was run in
// OM_STUB_DIR; om.exe daemon stands in for om's daemon. OM_STUB_FAIL makes the
// installer (setup), om (om) or the daemon (daemon) fail. The script starts
// the installer elevated, which keeps this environment only in an elevated
// test, as on CI. The tests run in a job of their own, OM_TEST_JOB, that
// allows breakaway, as om's supervisor's does, so that om update starts the
// installer out of it even where the job around the tests allows none.
func TestMain(m *testing.M) {
	self, _ := os.Executable()
	switch strings.ToLower(filepath.Base(self)) {
	case "openmachine-setup.exe":
		os.Exit(stubSetup())
	case "om.exe":
		if len(os.Args) > 1 && os.Args[1] == "daemon" {
			os.Exit(stubDaemon())
		}
		os.Exit(stubOM())
	case "omw.exe":
		os.Exit(headless.Main(os.Args[1:], os.Stdout, os.Stderr))
	}
	name := fmt.Sprintf(`Local\om-headless-test-%d`, os.Getpid())
	job, err := windows.CreateJobObject(nil, windows.StringToUTF16Ptr(name))
	// The update worker test instead models Task Scheduler's outer job.
	if err == nil && os.Getenv("OM_TEST_SCHEDULER") == "" {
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
	os.Setenv("OM_TEST_JOB", name)
	os.Exit(m.Run())
}

// stubSetup records its arguments and whether it runs in the tests' job.
func stubSetup() int {
	record(filepath.Join(os.Getenv("OM_STUB_DIR"), "setup"), strings.Join(os.Args[1:], "\n"))
	record(filepath.Join(os.Getenv("OM_STUB_DIR"), "setup-job"), fmt.Sprint(inJob(os.Getenv("OM_TEST_JOB"))))
	if os.Getenv("OM_STUB_FAIL") != "setup" {
		return 0
	}
	for _, arg := range os.Args[1:] {
		if result, ok := strings.CutPrefix(arg, "/RESULT="); ok {
			record(result, "Open Machine could not be installed: the stub failed.\r\n")
		}
	}
	return 3
}

// inJob reports whether this process runs in the job named name.
func inJob(name string) bool {
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	job, _, _ := kernel.NewProc("OpenJobObjectW").Call(0x0004, 0, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(name)))) // JOB_OBJECT_QUERY
	if job == 0 {
		return false
	}
	defer windows.CloseHandle(windows.Handle(job))
	var in int32
	kernel.NewProc("IsProcessInJob").Call(uintptr(windows.CurrentProcess()), job, uintptr(unsafe.Pointer(&in)))
	return in != 0
}

// stubDaemon appends when it started, its arguments and its proxy setting to
// OM_STUB_DIR's daemons, then runs until it is ended, or fails at once.
func stubDaemon() int {
	f, err := os.OpenFile(filepath.Join(os.Getenv("OM_STUB_DIR"), "daemons"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	fmt.Fprintf(f, "%d %d %s TS_DISABLE_FEATURE=%s\n", time.Now().UnixMilli(), os.Getpid(), strings.Join(os.Args[2:], " "), os.Getenv("TS_DISABLE_FEATURE"))
	f.Close()
	if os.Getenv("OM_STUB_FAIL") == "daemon" {
		fmt.Fprintln(os.Stderr, "the daemon failed")
		return 3
	}
	for {
		time.Sleep(time.Hour)
	}
}

// stubOM records its command line and arguments, and the key file's content and DACL.
func stubOM() int {
	file := os.Args[len(os.Args)-1]
	key, err := os.ReadFile(file)
	if err != nil {
		panic(err)
	}
	sd, err := windows.GetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		panic(err)
	}
	record(filepath.Join(os.Getenv("OM_STUB_DIR"), "om"),
		strings.Join([]string{windows.UTF16PtrToString(windows.GetCommandLine()), strings.Join(os.Args[1:], " "), string(key), sd.String()}, "\n"))
	if os.Getenv("OM_STUB_FAIL") == "om" {
		fmt.Fprintln(os.Stderr, "om: this key cannot connect a machine.")
		return 1
	}
	fmt.Println("Connected: stub")
	return 0
}

func record(path, text string) {
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		panic(err)
	}
}

// TestInstallScript runs scripts/install.ps1 against a local download storage, and om in a Program Files of its own.
func TestInstallScript(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("NOT RUN: the script starts the installer elevated, which asks unless the test is elevated")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	release, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	programFiles := filepath.Join(dir, "Program Files")
	os.MkdirAll(filepath.Join(programFiles, "OpenMachine"), 0o755)
	if err := os.WriteFile(filepath.Join(programFiles, "OpenMachine", "om.exe"), release, 0o755); err != nil {
		t.Fatal(err)
	}
	var served []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/windows/0.0.16/OpenMachine-Setup.exe" {
			http.NotFound(w, r)
			return
		}
		w.Write(served)
	}))
	defer server.Close()
	downloads := server.URL + "/windows"
	source, err := os.ReadFile("../../scripts/install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	const key = "omkey_secret"

	or := func(installer string) []byte {
		if installer == "" {
			return release
		}
		return []byte(installer)
	}
	shells := []string{"powershell.exe"}
	if _, err := exec.LookPath("pwsh.exe"); err == nil {
		shells = append(shells, "pwsh.exe")
	}
	for _, c := range []struct {
		name, key, fail  string
		iex              bool   // run as the person does, through Invoke-Expression, rather than as a file
		served, released string // the installer the storage serves and the one Cloud verified; the release's when ""
		code             int
		stdout, stderr   string // stderr "*" is any one line of the script's
		setup, om        bool   // whether the installer and om ran
	}{
		{name: "a wrong hash is refused", key: key, served: "another installer", code: 1,
			stderr: "The downloaded installer does not match the release; nothing was installed.\n"},
		{name: "a failing installer's line and code", key: key, fail: "setup", code: 3,
			stderr: "Open Machine could not be installed: the stub failed.\n", setup: true},
		{name: "through iex the shell stays open", iex: true, fail: "setup", code: 3, stdout: "still open\n",
			stderr: "Open Machine could not be installed: the stub failed.\n", setup: true},
		{name: "an installer that does not start", key: key, served: "MZ", released: "MZ", code: 1, stderr: "*"},
		{name: "no key installs only", setup: true},
		{name: "om connects with the key", key: key, stdout: "Connected: stub\n", setup: true, om: true},
		{name: "om's refusal and code", key: key, fail: "om", code: 1, stderr: "om: this key cannot connect a machine.\n", setup: true, om: true},
	} {
		for _, shell := range shells {
			t.Run(shell+"/"+c.name, func(t *testing.T) {
				served = or(c.served)
				sum := sha256.Sum256(or(c.released))
				script := strings.NewReplacer("@VERSION@", "0.0.16", "@CHANNEL@", "staging", "@DOWNLOADS@", downloads,
					"@SERVER@", "https://mcp.example", "@SHA256@", hex.EncodeToString(sum[:])).Replace(string(source))
				path, stubs, temp := filepath.Join(t.TempDir(), "install.ps1"), t.TempDir(), t.TempDir()
				if err := os.WriteFile(path, []byte(script), 0o644); err != nil {
					t.Fatal(err)
				}
				// Windows sets ProgramFiles in every process it starts, so PowerShell sets it before it runs the script.
				run := fmt.Sprintf("& '%s'", path)
				if c.iex {
					run = fmt.Sprintf("Get-Content -Raw '%s' | Invoke-Expression; 'still open'", path)
				}
				cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
					fmt.Sprintf("$env:ProgramFiles = '%s'; %s; exit $LASTEXITCODE", programFiles, run))
				cmd.Env = append(os.Environ(), "TEMP="+temp, "TMP="+temp, "OM_KEY="+c.key,
					"OM_STUB_DIR="+stubs, "OM_STUB_FAIL="+c.fail)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				cmd.Run()
				out, got := strings.ReplaceAll(stdout.String(), "\r\n", "\n"), strings.ReplaceAll(stderr.String(), "\r\n", "\n")
				if c.stderr == "*" && strings.HasPrefix(got, "install.ps1: ") && strings.Count(got, "\n") == 1 {
					got = "*"
				}
				if code := cmd.ProcessState.ExitCode(); code != c.code || out != c.stdout || got != c.stderr {
					t.Errorf("exit code %d, stdout %q, stderr %q; want %d, %q, %q", code, out, got, c.code, c.stdout, c.stderr)
				}
				if left, _ := filepath.Glob(filepath.Join(temp, "openmachine-*")); len(left) != 0 {
					t.Errorf("left behind: %v", left)
				}

				setup, err := os.ReadFile(filepath.Join(stubs, "setup"))
				if (err == nil) != c.setup {
					t.Fatalf("the installer ran: %v, want %v", err == nil, c.setup)
				}
				if c.setup {
					args := strings.Split(string(setup), "\n")
					if len(args) != 7 {
						t.Fatalf("installer arguments %q", args)
					}
					folder := filepath.Dir(strings.TrimPrefix(args[3], "/RESULT="))
					want := []string{"/S", "/NS", "/R", "/RESULT=" + folder + `\result.txt`, "/SERVER=https://mcp.example",
						"/CHANNEL=staging", "/DOWNLOADS=" + downloads}
					if !slices.Equal(args, want) || !strings.HasPrefix(filepath.Base(folder), "openmachine-") {
						t.Errorf("installer arguments %q", args)
					}
				}
				om, err := os.ReadFile(filepath.Join(stubs, "om"))
				if (err == nil) != c.om {
					t.Fatalf("om ran: %v, want %v", err == nil, c.om)
				}
				if c.om {
					// om runs with the key in a file only this account can use, as written: no BOM or line end.
					lines := strings.Split(string(om), "\n")
					file := strings.TrimPrefix(lines[1], "up -key-file ")
					// A protected DACL (P), perhaps marked auto-inherited (AI), with one ACE: full control for this account.
					// SDDL writes well-known accounts by alias, such as LA for the built-in Administrator.
					ace := strings.TrimPrefix(strings.TrimPrefix(lines[3], "D:P"), "AI")
					sd, _ := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")")
					if want := strings.TrimPrefix(sd.String(), "D:P"); !strings.HasPrefix(filepath.Base(filepath.Dir(file)), "openmachine-") ||
						lines[2] != key || !strings.HasPrefix(lines[3], "D:P") || ace != want {
						t.Errorf("om ran with %q, a key file holding %q with %s; want D:P%s", lines[1], lines[2], lines[3], want)
					}
					if strings.Contains(string(setup), key) || strings.Contains(lines[0], key) {
						t.Error("the key is on a command line")
					}
				}
			})
		}
	}
}
