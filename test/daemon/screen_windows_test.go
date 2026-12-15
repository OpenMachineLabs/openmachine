package daemon

import (
	"bufio"
	"bytes"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

func TestScreenKeys(t *testing.T) {
	for name, presses := range map[string]int{"enter": 2, "ESC": 2, "f5": 2, "f24": 2, "a": 2, "9": 2, "win": 2, "ctrl+s": 4, "alt+f4": 4, "ctrl+shift+s": 6} {
		if in, err := daemon.ParseKeys(name); err != nil || len(in) != presses {
			t.Errorf("key %q: %d inputs, %v; want %d", name, len(in), err, presses)
		}
	}
	for _, name := range []string{"", "f0", "f25", "ctrl+", "+a", "hyper+a", "enterx", "ctrl+ab"} {
		if _, err := daemon.ParseKeys(name); err == nil {
			t.Errorf("key %q parsed", name)
		}
	}
}

// Run with an animated exclusive full-screen application in front. A maximized window
// alone doesn't reproduce the stale desktop that Windows can leave behind.
func TestScreenExclusive(t *testing.T) {
	if os.Getenv("OM_DESKTOP") != "1" {
		t.Skip("NOT RUN: set OM_DESKTOP=1 on an unlocked desktop")
	}
	var state uint32
	query := windows.NewLazySystemDLL("shell32.dll").NewProc("SHQueryUserNotificationState")
	if hr, _, _ := query.Call(uintptr(unsafe.Pointer(&state))); hr != 0 || state != 3 {
		t.Skip("NOT RUN: no exclusive full-screen application")
	}
	id := strconv.FormatUint(uint64(windows.GetForegroundWindow()), 10)
	if out, msg, code := omScreen(t, "shot", id); code != 1 || out != "" || !strings.Contains(msg, "whole screen") {
		t.Errorf("shot %s: exit %d, %d bytes, %q; want a window-only refusal", id, code, len(out), msg)
	}
	out, msg, code := omScreen(t, "shot")
	pic, err := png.Decode(bytes.NewReader([]byte(out)))
	metrics := user32.NewProc("GetSystemMetrics")
	width, _, _ := metrics.Call(78)  // SM_CXVIRTUALSCREEN
	height, _, _ := metrics.Call(79) // SM_CYVIRTUALSCREEN
	if code != 0 || err != nil || pic.Bounds().Dx() != int(width) || pic.Bounds().Dy() != int(height) {
		t.Fatalf("whole screen: exit %d, %q, %v; want a %dx%d PNG", code, msg, err, width, height)
	}
	if next, msg, code := omScreen(t, "shot"); code != 0 || next == out {
		t.Errorf("second shot: exit %d, %q; want a new frame from the animated desktop", code, msg)
	}
}

// TestScreen drives test windows on this session's desktop, locks the screen and opens Windows' own security
// windows, so it runs only when asked: in a signed-in desktop session, elevated, with OM_DESKTOP=1. Someone or
// something must unlock the screen within five minutes of the lock.
func TestScreen(t *testing.T) {
	if os.Getenv("OM_DESKTOP") != "1" {
		t.Skip("NOT RUN: set OM_DESKTOP=1 in an elevated process on a signed-in desktop; this test locks the screen")
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("run elevated")
	}
	if out, _, _ := omScreen(t, "status"); out != "Unlocked.\n" && out != "In a remote desktop session.\n" {
		t.Fatalf("om screen status = %q; start unlocked", out)
	}

	t.Run("windows and shots", func(t *testing.T) {
		box := messageBox(t, "OK")
		out, _, code := omScreen(t, "windows")
		if code != 0 || !strings.HasPrefix(out, "ID") || !strings.Contains(out, box.title) {
			t.Errorf("om screen windows = %q, exit %d; want the test window", out, code)
		}
		img, _, code := omScreen(t, "shot", box.id)
		r := windowRect(t, box.hwnd)
		if p, err := png.Decode(bytes.NewReader([]byte(img))); code != 0 || err != nil || p.Bounds().Dx() != int(r.Right-r.Left) || p.Bounds().Dy() != int(r.Bottom-r.Top) {
			t.Errorf("om screen shot %s: exit %d, %v; want a PNG of the window's %dx%d", box.id, code, err, r.Right-r.Left, r.Bottom-r.Top)
		}
		if img, _, code := omScreen(t, "shot"); code != 0 || !bytes.HasPrefix([]byte(img), []byte("\x89PNG")) {
			t.Errorf("om screen shot: exit %d", code)
		}
	})

	t.Run("press, click, key and type", func(t *testing.T) {
		box := messageBox(t, "OKCancel")
		if _, errout, code := omScreen(t, "press", box.id, "Cancel"); code != 0 {
			t.Errorf("om screen press: exit %d, %s", code, errout)
		}
		box.answered(t, "Cancel")
		box = messageBox(t, "OKCancel")
		button := windowRect(t, child(t, box.hwnd, "OK"))
		r := windowRect(t, box.hwnd)
		x, y := strconv.Itoa(int((button.Left+button.Right)/2-r.Left)), strconv.Itoa(int((button.Top+button.Bottom)/2-r.Top))
		if _, errout, code := omScreen(t, "click", box.id, x, y); code != 0 {
			t.Errorf("om screen click: exit %d, %s", code, errout)
		}
		box.answered(t, "OK")
		box = messageBox(t, "OKCancel")
		if _, errout, code := omScreen(t, "key", box.id, "esc"); code != 0 {
			t.Errorf("om screen key: exit %d, %s", code, errout)
		}
		box.answered(t, "Cancel")
		form := textForm(t)
		if _, errout, code := omScreen(t, "type", form.id, "héllo 张三"); code != 0 {
			t.Errorf("om screen type: exit %d, %s", code, errout)
		}
		if _, errout, code := omScreen(t, "key", form.id, "alt+f4"); code != 0 {
			t.Errorf("om screen key alt+f4: exit %d, %s", code, errout)
		}
		form.answered(t, "héllo 张三")
	})

	t.Run("click on a focused window", func(t *testing.T) {
		// A program that samples input once a frame needs a distinct down interval.
		// Use message timestamps, independent of how quickly PowerShell dispatches them.
		form := showWindow(t, func(title string) string {
			return `Add-Type -AssemblyName System.Windows.Forms
Add-Type 'using System.Runtime.InteropServices; public class Clock { [DllImport("user32.dll")] public static extern int GetMessageTime(); }'
$f = New-Object Windows.Forms.Form
$f.Text = '` + title + `'
$f.Add_KeyDown({
    if ($_.KeyCode -eq 'F5') { $script:extra = $false }
    if ($_.KeyCode -eq 'F24') { $script:extra = $true }
})
$f.Add_MouseDown({ $script:down = [Clock]::GetMessageTime() })
$f.Add_MouseUp({
    $ms = [Clock]::GetMessageTime() - $script:down
    if ($ms -ge 40 -and $script:extra -eq $false) { [Console]::Out.Write('passed') }
    else { [Console]::Out.Write("down for $ms ms, extra key: $script:extra") }
    $f.Close()
})
[void]$f.ShowDialog()`
		})
		if _, msg, code := omScreen(t, "key", form.id, "f5"); code != 0 {
			t.Fatalf("focus: %s", msg)
		}
		if _, msg, code := omScreen(t, "click", form.id, "100", "100"); code != 0 {
			t.Fatalf("click: %s", msg)
		}
		form.answered(t, "passed")
	})

	t.Run("a window that stays behind", func(t *testing.T) {
		form := textForm(t)
		hidden, err := windows.UTF16PtrFromString("STATIC")
		if err != nil {
			t.Fatal(err)
		}
		h, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(hidden)), 0, 0, 0, 0, 100, 100, 0, 0, 0, 0)
		if h == 0 {
			t.Fatal(err)
		}
		defer destroyWindow.Call(h)
		if _, errout, code := omScreen(t, "key", form.id, "end"); code != 0 { // the form in front gets the x if om sends it anyway
			t.Fatalf("om screen key end: exit %d, %s", code, errout)
		}
		id := strconv.FormatUint(uint64(h), 10)
		_, errout, code := omScreen(t, "type", id, "x")
		if want := "Windows did not bring window " + id + " to the front, so nothing was sent; try again, or use om screen press for a button.\n"; code != 1 || errout != want {
			t.Errorf("om screen type on a hidden window: exit %d, %q; want %q", code, errout, want)
		}
		omScreen(t, "key", form.id, "alt+f4")
		form.answered(t, "")
	})

	t.Run("Windows' own security windows", func(t *testing.T) {
		root, err := windows.GetSystemWindowsDirectory()
		if err != nil {
			t.Fatal(err)
		}
		// Windows Security can use a different language from the system dialogs.
		title, err := exec.Command("powershell", "-NoProfile", "-Command",
			`[Console]::OutputEncoding=[Text.Encoding]::UTF8; (Get-StartApps | Where-Object AppID -like '*SecHealthUI*!*').Name`).Output()
		if err != nil || len(bytes.TrimSpace(title)) == 0 {
			t.Fatalf("Windows Security app name: %q, %v", title, err)
		}
		for _, c := range []struct {
			start []string
			title string
			args  []string
		}{
			{[]string{filepath.Join(root, `System32\UserAccountControlSettings.exe`)}, "User Account Control Settings", []string{"press", "", "OK"}},
			{[]string{filepath.Join(root, "explorer.exe"), "windowsdefender:"}, strings.TrimSpace(string(title)), []string{"click", "", "10", "10"}},
		} {
			if err := exec.Command(c.start[0], c.start[1:]...).Start(); err != nil {
				t.Fatal(err)
			}
			var id string
			waitFor(t, 30*time.Second, c.title, func() bool { id = windowID(t, c.title); return id != "" })
			c.args[1] = id
			// A minimized app's content leaves its frame; om must still see whose it is.
			const sysCommand, minimize = 0x0112, 0xF020
			h, _ := strconv.ParseUint(id, 10, 64)
			postMessage.Call(uintptr(h), sysCommand, minimize, 0)
			time.Sleep(time.Second)
			if _, errout, code := omScreen(t, c.args...); code != 1 || errout != "om screen does not act on Windows' own security windows; someone at this PC must.\n" {
				t.Errorf("om screen %s on %s: exit %d, %q", c.args[0], c.title, code, errout)
			}
			const close = 0x0010
			postMessage.Call(uintptr(h), close, 0, 0)
		}
	})

	t.Run("a window that is not responding", func(t *testing.T) {
		// A window of this test that takes its messages for a second, then none until the subtest ends. Listing
		// windows would wait on it, as Windows asks a window of the same process for its title.
		created, thaw, done := make(chan uintptr), make(chan struct{}), make(chan struct{})
		go func() {
			runtime.LockOSThread()
			defer close(done)
			class, name := windows.StringToUTF16Ptr("STATIC"), windows.StringToUTF16Ptr("om screen test, not responding")
			const visible, overlapped = 0x10000000, 0x00CF0000
			h, _, _ := createWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)), visible|overlapped, 100, 100, 300, 200, 0, 0, 0, 0)
			var msg [48]byte // MSG
			for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				for r, _, _ := peekMessage.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0, 1); r != 0; r, _, _ = peekMessage.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0, 1) {
					dispatchMessage.Call(uintptr(unsafe.Pointer(&msg[0])))
				}
			}
			created <- h
			<-thaw
			destroyWindow.Call(h)
		}()
		h := <-created
		defer func() { close(thaw); <-done }()
		if h == 0 {
			t.Fatal("no window")
		}
		// Windows counts a window as not responding once its messages wait for five seconds; until then, om
		// would wait on it too.
		const null = 0x0000
		postMessage.Call(h, null, 0, 0)
		waitFor(t, 30*time.Second, "Windows to count the window as not responding", func() bool { r, _, _ := isHungAppWindow.Call(h); return r != 0 })
		id := strconv.FormatUint(uint64(h), 10)
		want := "Window " + id + " is not responding, so nothing was done; try again later.\n"
		for _, args := range [][]string{{"shot", id}, {"click", id, "10", "10"}} {
			if _, errout, code := omScreen(t, args...); code != 1 || errout != want {
				t.Errorf("om screen %s on a window not responding: exit %d, %q", args[0], code, errout)
			}
		}
	})

	t.Run("a window that runs as administrator", func(t *testing.T) {
		// This test's windows run elevated; om, started through Explorer, does not, unless Explorer is elevated too.
		var shell uint32
		windows.GetWindowThreadProcessId(windows.GetShellWindow(), &shell)
		p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, shell)
		if err != nil {
			t.Fatal(err)
		}
		var token windows.Token
		err = windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token)
		windows.CloseHandle(p)
		if err != nil {
			t.Fatal(err)
		}
		elevated := token.IsElevated()
		token.Close()
		if elevated {
			t.Skip("NOT RUN: Explorer runs as administrator, as when UAC is off")
		}
		box := messageBox(t, "OK")
		dir := t.TempDir()
		om := filepath.Join(dir, "om.exe")
		if out, err := exec.Command("go", "build", "-o", om, "github.com/OpenMachineLabs/openmachine/cmd/om").CombinedOutput(); err != nil {
			t.Fatalf("go build: %v, %s", err, out)
		}
		want := "Window " + box.id + " runs as administrator, so Windows drops input to it from om; someone at this PC must.\n"
		for _, args := range [][]string{{"click", box.id, "1", "1"}, {"press", box.id, "OK"}} {
			run := filepath.Join(dir, args[0]+".cmd")
			errFile, codeFile := filepath.Join(dir, args[0]+".err"), filepath.Join(dir, args[0]+".code")
			script := fmt.Sprintf("@\"%s\" screen %s 2> \"%s\"\r\n@> \"%s\" echo %%ERRORLEVEL%%\r\n", om, strings.Join(args, " "), errFile, codeFile)
			if err := os.WriteFile(run, []byte(script), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := exec.Command("explorer.exe", run).Start(); err != nil {
				t.Fatal(err)
			}
			var code []byte
			waitFor(t, 30*time.Second, "om screen "+args[0]+", unelevated", func() bool { code, _ = os.ReadFile(codeFile); return len(code) > 0 })
			errout, _ := os.ReadFile(errFile)
			if strings.TrimSpace(string(code)) != "1" || strings.ReplaceAll(string(errout), "\r\n", "\n") != want {
				t.Errorf("unelevated om screen %s on an elevated window: exit %s, %q", args[0], code, errout)
			}
		}
	})

	t.Run("locked", func(t *testing.T) {
		box := messageBox(t, "OKCancel")
		if ok, _, err := lockWorkStation.Call(); ok == 0 {
			t.Fatal(err)
		}
		waitFor(t, 30*time.Second, "the lock", func() bool {
			out, _, _ := omScreen(t, "status")
			return strings.HasPrefix(out, "Locked:")
		})
		if out, _, code := omScreen(t, "windows"); code != 0 || !strings.Contains(out, box.title) {
			t.Errorf("locked, om screen windows = %q, exit %d", out, code)
		}
		if img, _, code := omScreen(t, "shot", box.id); code != 0 || !bytes.HasPrefix([]byte(img), []byte("\x89PNG")) {
			t.Errorf("locked, om screen shot %s: exit %d", box.id, code)
		}
		locked := "Locked: om screen windows, press and shot <ID> work; a whole-screen shot, click, key and type need someone to unlock it.\n"
		for _, args := range [][]string{{"shot"}, {"click", box.id, "1", "1"}, {"key", box.id, "enter"}, {"type", box.id, "x"}} {
			if _, errout, code := omScreen(t, args...); code != 1 || errout != locked {
				t.Errorf("locked, om screen %s: exit %d, %q", args[0], code, errout)
			}
		}
		if _, errout, code := omScreen(t, "press", box.id, "OK"); code != 0 {
			t.Errorf("locked, om screen press: exit %d, %s", code, errout)
		}
		box.answered(t, "OK")
		t.Log("waiting for someone to unlock the screen")
		waitFor(t, 5*time.Minute, "the unlock", func() bool {
			out, _, _ := omScreen(t, "status")
			return !strings.HasPrefix(out, "Locked:")
		})
	})
}

// TestScreenPrompt asks for elevation from an unelevated process, which shows Windows' administrator prompt on
// the secure desktop. The person at the PC dismisses the prompt after the test observes it.
func TestScreenPrompt(t *testing.T) {
	if os.Getenv("OM_DESKTOP") != "1" {
		t.Skip("NOT RUN: set OM_DESKTOP=1 in an elevated process on a signed-in desktop; this test shows an administrator prompt")
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("run elevated")
	}
	// Explorer runs unelevated, so the cmd file it opens asks for elevation.
	request := filepath.Join(t.TempDir(), "elevate.cmd")
	prompt := "A Windows administrator prompt is waiting on this PC's screen; someone at this PC must answer it."
	t.Cleanup(func() {
		t.Log("dismiss the test administrator prompt with No")
		waitFor(t, 5*time.Minute, "the prompt to end", func() bool {
			out, _, _ := omScreen(t, "status")
			return !strings.Contains(out, prompt)
		})
	})
	if err := os.WriteFile(request, []byte("@powershell -NoProfile -Command \"Start-Process cmd -ArgumentList '/c exit' -Verb RunAs\"\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("explorer.exe", request).Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "the administrator prompt", func() bool {
		out, _, _ := omScreen(t, "status")
		return strings.HasSuffix(out, "\n"+prompt+"\n")
	})
	box := messageBox(t, "OK")
	if _, errout, code := omScreen(t, "shot", box.id); code != 1 || errout != prompt+"\n" {
		t.Errorf("with a prompt, om screen shot %s: exit %d, %q", box.id, code, errout)
	}
}

// omScreen runs om screen with args and returns its output, its error output and its exit code.
func omScreen(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	dir := t.TempDir()
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	errout, err := os.Create(filepath.Join(dir, "err"))
	if err != nil {
		t.Fatal(err)
	}
	code := daemon.Screen(args, out, errout)
	out.Close()
	errout.Close()
	o, _ := os.ReadFile(out.Name())
	e, _ := os.ReadFile(errout.Name())
	return string(o), string(e), code
}

var (
	user32          = windows.NewLazySystemDLL("user32.dll")
	getWindowRect   = user32.NewProc("GetWindowRect")
	findWindowEx    = user32.NewProc("FindWindowExW")
	createWindow    = user32.NewProc("CreateWindowExW")
	destroyWindow   = user32.NewProc("DestroyWindow")
	postMessage     = user32.NewProc("PostMessageW")
	lockWorkStation = user32.NewProc("LockWorkStation")
	peekMessage     = user32.NewProc("PeekMessageW")
	isHungAppWindow = user32.NewProc("IsHungAppWindow")
	dispatchMessage = user32.NewProc("DispatchMessageW")
)

// testWindow is a PowerShell window the test acts on, which prints what it was answered when it closes.
type testWindow struct {
	title, id string
	hwnd      windows.HWND
	answer    chan string
}

// messageBox shows a standard message box with buttons such as OKCancel.
func messageBox(t *testing.T, buttons string) *testWindow {
	return showWindow(t, func(title string) string {
		return fmt.Sprintf("[void][Reflection.Assembly]::LoadWithPartialName('System.Windows.Forms'); "+
			"[Windows.Forms.MessageBox]::Show('Open Machine test', '%s', '%s')", title, buttons)
	})
}

// textForm shows a window with one text box, which prints its text when the window closes.
func textForm(t *testing.T) *testWindow {
	return showWindow(t, func(title string) string {
		return "[void][Reflection.Assembly]::LoadWithPartialName('System.Windows.Forms'); $f = New-Object Windows.Forms.Form; " +
			"$f.Text = '" + title + "'; $b = New-Object Windows.Forms.TextBox; $b.Dock = 'Fill'; $f.Controls.Add($b); " +
			"$f.Add_FormClosing({ [Console]::Out.Write($b.Text) }); [Console]::OutputEncoding = [Text.Encoding]::UTF8; [void]$f.ShowDialog()"
	})
}

func showWindow(t *testing.T, script func(title string) string) *testWindow {
	t.Helper()
	w := &testWindow{title: fmt.Sprintf("om screen test %d", time.Now().UnixNano()), answer: make(chan string, 1)}
	cmd := exec.Command("powershell", "-NoProfile", "-Command", script(w.title))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		b, _ := bufio.NewReader(out).ReadString(0)
		cmd.Wait()
		w.answer <- strings.TrimSpace(b)
	}()
	t.Cleanup(func() { cmd.Process.Kill() })
	waitFor(t, 30*time.Second, w.title, func() bool { w.id = windowID(t, w.title); return w.id != "" })
	h, _ := strconv.ParseUint(w.id, 10, 64)
	w.hwnd = windows.HWND(h)
	return w
}

// answered waits for the window to close with want.
func (w *testWindow) answered(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-w.answer:
		if got != want {
			t.Errorf("%s answered %q, want %q", w.title, got, want)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("%s is still open", w.title)
	}
}

// windowID is the ID om screen windows lists for the window titled title, or "".
func windowID(t *testing.T, title string) string {
	out, _, _ := omScreen(t, "windows")
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 && strings.HasSuffix(line, title) {
			return f[0]
		}
	}
	return ""
}

func windowRect(t *testing.T, h windows.HWND) windows.Rect {
	var r windows.Rect
	if ok, _, err := getWindowRect.Call(uintptr(h), uintptr(unsafe.Pointer(&r))); ok == 0 {
		t.Fatal(err)
	}
	return r
}

// child is h's button with text.
func child(t *testing.T, h windows.HWND, text string) windows.HWND {
	class, _ := windows.UTF16PtrFromString("Button")
	name, _ := windows.UTF16PtrFromString(text)
	c, _, err := findWindowEx.Call(uintptr(h), 0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)))
	if c == 0 {
		t.Fatalf("no button %q: %v", text, err)
	}
	return windows.HWND(c)
}
