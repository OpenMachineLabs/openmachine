package host

import (
	"bytes"
	"errors"
	"fmt"
	img "image"
	"image/png"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	screenUsage = "usage: om screen status|windows|shot [ID]|press ID TEXT|click ID X Y|key ID KEY...|type ID TEXT"
	promptText  = "A Windows administrator prompt is waiting on this PC's screen; someone at this PC must answer it."
	lockedText  = "Locked: om screen windows, press and shot <ID> work; a whole-screen shot, click, key and type need someone to unlock it."
	ownText     = "om screen does not act on Windows' own security windows; someone at this PC must."
)

var (
	user32              = windows.NewLazySystemDLL("user32.dll")
	gdi32               = windows.NewLazySystemDLL("gdi32.dll")
	wtsapi32            = windows.NewLazySystemDLL("wtsapi32.dll")
	setDpiAwareness     = user32.NewProc("SetProcessDpiAwarenessContext")
	getWindowText       = user32.NewProc("GetWindowTextW")
	getWindowRect       = user32.NewProc("GetWindowRect")
	getSystemMetrics    = user32.NewProc("GetSystemMetrics")
	getAncestor         = user32.NewProc("GetAncestor")
	isIconic            = user32.NewProc("IsIconic")
	setForegroundWindow = user32.NewProc("SetForegroundWindow")
	setCursorPos        = user32.NewProc("SetCursorPos")
	getCursorPos        = user32.NewProc("GetCursorPos")
	getDlgCtrlID        = user32.NewProc("GetDlgCtrlID")
	getWindowLong       = user32.NewProc("GetWindowLongPtrW")
	isWindowEnabled     = user32.NewProc("IsWindowEnabled")
	isHungAppWindow     = user32.NewProc("IsHungAppWindow")
	showWindowAsync     = user32.NewProc("ShowWindowAsync")
	windowFromPoint     = user32.NewProc("WindowFromPoint")
	sendInput           = user32.NewProc("SendInput")
	postMessage         = user32.NewProc("PostMessageW")
	openInputDesktop    = user32.NewProc("OpenInputDesktop")
	closeDesktop        = user32.NewProc("CloseDesktop")
	getUserObjectInfo   = user32.NewProc("GetUserObjectInformationW")
	getDC               = user32.NewProc("GetDC")
	releaseDC           = user32.NewProc("ReleaseDC")
	printWindow         = user32.NewProc("PrintWindow")
	createCompatibleDC  = gdi32.NewProc("CreateCompatibleDC")
	createDIBSection    = gdi32.NewProc("CreateDIBSection")
	selectObject        = gdi32.NewProc("SelectObject")
	bitBlt              = gdi32.NewProc("BitBlt")
	gdiFlush            = gdi32.NewProc("GdiFlush")
	deleteObject        = gdi32.NewProc("DeleteObject")
	deleteDC            = gdi32.NewProc("DeleteDC")
	wtsQuerySession     = wtsapi32.NewProc("WTSQuerySessionInformationW")
	wtsFreeMemory       = wtsapi32.NewProc("WTSFreeMemory")
	enumerated          []windows.HWND // what enumerate found; om screen runs on one goroutine
	enumerate           = windows.NewCallback(func(h windows.HWND, _ uintptr) uintptr { enumerated = append(enumerated, h); return 1 })
)

// Screen runs om screen: it reads and drives this Windows session's desktop
// for an agent, but never Windows' own security windows.
func Screen(args []string, stdout, stderr *os.File) int {
	fail := func(line string) int { fmt.Fprintln(stderr, line); return 1 }
	usage := func() int { fmt.Fprintln(stderr, screenUsage); return 2 }
	if len(args) == 0 {
		return usage()
	}
	command, args := args[0], args[1:]
	switch {
	case command == "status" && len(args) == 0, command == "windows" && len(args) == 0,
		command == "shot" && len(args) <= 1, command == "press" && len(args) == 2, command == "click" && len(args) == 3,
		command == "key" && len(args) >= 2, command == "type" && len(args) == 2:
	default:
		return usage()
	}
	var chords [][]KeyInput
	if command == "key" {
		for _, k := range args[1:] {
			in, err := ParseKeys(k)
			if err != nil {
				fmt.Fprintln(stderr, "om screen key: "+err.Error())
				return 2
			}
			chords = append(chords, in)
		}
	}
	var con uint32
	if command == "shot" && windows.GetConsoleMode(windows.Handle(stdout.Fd()), &con) == nil {
		return fail("om screen shot writes a PNG; redirect it to a file: om screen shot > shot.png")
	}
	var h windows.HWND
	if len(args) > 0 && command != "windows" {
		id, err := strconv.ParseUint(args[0], 10, 64)
		if h = windows.HWND(id); err != nil || !windows.IsWindow(h) {
			return fail("om screen: there is no window " + args[0] + "; om screen windows lists them.")
		}
	}
	// Coordinates and sizes are each monitor's own pixels.
	const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2, -4
	setDpiAwareness.Call(perMonitorV2)
	st, err := readScreen()
	if err != nil {
		return fail("om screen: " + err.Error())
	}
	switch {
	case command == "status":
		fmt.Fprintln(stdout, st.String())
		return 0
	case command == "windows":
		w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tPID\tPROGRAM\tSIZE\tTITLE")
		for _, h := range topWindows() {
			r := rect(h)
			fmt.Fprintf(w, "%d\t%d\t%s\t%dx%d\t%s\n", h, pid(h), program(pid(h)), r.Right-r.Left, r.Bottom-r.Top, PlainText(title(h)))
		}
		w.Flush()
		return 0
	case st.prompt:
		return fail(st.promptLine())
	case command == "shot" && h == 0 && !st.usable:
		return fail(st.line)
	case command == "shot" && h != 0 && hung(h):
		return fail(fmt.Sprintf("Window %d is not responding, so nothing was done; try again later.", h))
	case command == "shot":
		pic, err := shot(h, st.usable)
		if err != nil {
			return fail("om screen shot: " + err.Error())
		}
		var b bytes.Buffer
		if err := png.Encode(&b, pic); err != nil {
			return fail("om screen shot: " + err.Error())
		}
		if _, err := stdout.Write(b.Bytes()); err != nil {
			return fail("om screen shot: " + err.Error())
		}
		return 0
	}
	if command != "press" && !st.usable {
		return fail(st.line)
	}
	const root = 2
	top, _, _ := getAncestor.Call(uintptr(h), root)
	if security(windows.HWND(top)) {
		return fail(ownText)
	}
	if hung(windows.HWND(top)) {
		return fail(fmt.Sprintf("Window %d is not responding, so nothing was done; try again later.", h))
	}
	if !below(windows.HWND(top)) { // Windows drops input to a window above om, and says nothing
		return fail(fmt.Sprintf("Window %d runs as administrator, so Windows drops input to it from om; someone at this PC must.", h))
	}
	if command == "press" {
		for _, b := range children(h) {
			if enabled, _, _ := isWindowEnabled.Call(top); enabled != 0 && pushButton(b) && strings.EqualFold(strings.ReplaceAll(title(b), "&", ""), strings.ReplaceAll(args[1], "&", "")) {
				// WM_COMMAND with BN_CLICKED, what a click sends the button's dialog; unlike BM_CLICK, it works while the dialog is inactive, as when the screen is locked.
				const wmCommand, clicked, parent = 0x0111, 0, 1
				id, _, _ := getDlgCtrlID.Call(uintptr(b))
				owner, _, _ := getAncestor.Call(uintptr(b), parent)
				for c := class(windows.HWND(owner)); owner != top && (c == "Button" || c == "Static"); c = class(windows.HWND(owner)) { // a group box or panel passes no command on
					owner, _, _ = getAncestor.Call(owner, parent)
				}
				if owner == 0 {
					return fail(fmt.Sprintf("om screen press: window %d has no button %q.", h, args[1]))
				}
				if ok, _, err := postMessage.Call(owner, wmCommand, id&0xFFFF|clicked<<16, uintptr(b)); ok == 0 {
					return fail(fmt.Sprintf("om screen press: Windows refused the click on window %d: %v", h, err))
				}
				return 0
			}
		}
		return fail(fmt.Sprintf("om screen press: window %d has no button %q.", h, args[1]))
	}
	behind := fmt.Sprintf("Windows did not bring window %d to the front, so nothing was sent; try again, or use om screen press for a button.", h)
	if !front(windows.HWND(top)) {
		return fail(behind)
	}
	// A minimized app's window leaves its ApplicationFrameHost frame, and comes back a little after the frame.
	for i := 0; emptyFrame(windows.HWND(top)); i++ {
		if i == 20 {
			return fail(behind)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if security(windows.HWND(top)) {
		return fail(ownText)
	}
	switch command {
	case "click":
		r := rect(h)
		x, xerr := strconv.Atoi(args[1])
		y, yerr := strconv.Atoi(args[2])
		if xerr != nil || yerr != nil || x < 0 || y < 0 || x >= int(r.Right-r.Left) || y >= int(r.Bottom-r.Top) {
			return fail(fmt.Sprintf("om screen click: %s, %s is not in window %d, which is %dx%d.", args[1], args[2], h, r.Right-r.Left, r.Bottom-r.Top))
		}
		// Another window on top there, such as an always-on-top one, would get the click.
		at := point{r.Left + int32(x), r.Top + int32(y)}
		under, _, _ := windowFromPoint.Call(uintptr(uint32(at.X)) | uintptr(uint32(at.Y))<<32)
		if hit, _, _ := getAncestor.Call(under, root); hit != top {
			return fail(fmt.Sprintf("om screen click: another window covers %s, %s of window %d, so nothing was sent.", args[1], args[2], h))
		}
		var now point
		if ok, _, _ := setCursorPos.Call(uintptr(at.X), uintptr(at.Y)); ok == 0 {
			return fail(fmt.Sprintf("om screen click: Windows did not move the pointer to %s, %s of window %d, so nothing was sent.", args[1], args[2], h))
		}
		if getCursorPos.Call(uintptr(unsafe.Pointer(&now))); now != at {
			return fail(fmt.Sprintf("om screen click: Windows did not move the pointer to %s, %s of window %d, so nothing was sent.", args[1], args[2], h))
		}
		if !inFront(windows.HWND(top)) {
			return fail(behind)
		}
		err = click()
	case "key":
		// One chord at a time, as one, such as alt+tab, may bring another window to the front.
		for i, in := range chords {
			if !inFront(windows.HWND(top)) {
				if i == 0 {
					return fail(behind)
				}
				return fail(fmt.Sprintf("om screen key: window %d left the front after %d of its keys; the rest were not sent.", h, i))
			}
			if err = send(in); err != nil {
				break
			}
		}
	case "type":
		if !inFront(windows.HWND(top)) {
			return fail(behind)
		}
		err = send(typed(args[1]))
	}
	if err != nil {
		return fail("om screen " + command + ": " + err.Error())
	}
	return 0
}

// screenState is what this session's screen lets om screen do.
type screenState struct {
	line   string // what om screen status prints first
	usable bool   // a whole-screen shot, click, key and type can work
	locked bool
	prompt bool // an administrator prompt waits on the secure desktop
}

func (s screenState) promptLine() string {
	if s.locked {
		return promptText + " The screen is locked, so they must unlock it first."
	}
	return promptText
}

func (s screenState) String() string {
	if s.prompt {
		return s.line + "\n" + s.promptLine()
	}
	return s.line
}

// ScreenStatus is what om screen status prints, for om status: the state of
// this session's screen, and whether an administrator prompt waits.
func ScreenStatus() (string, error) {
	st, err := readScreen()
	return st.String(), err
}

// readScreen reads this process's Windows session: connected or not, locked
// or not, local or remote, the number of displays, and whether consent.exe
// shows an administrator prompt on the secure desktop.
func readScreen() (screenState, error) {
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return screenState{}, err
	}
	const sessionInfoEx, clientProtocolType = 25, 16
	var info struct {
		level, _, id, state uint32
		flags               int32
	}
	var protocol uint16
	for _, q := range []struct {
		class uint32
		into  unsafe.Pointer
		size  uintptr
	}{{sessionInfoEx, unsafe.Pointer(&info), unsafe.Sizeof(info)}, {clientProtocolType, unsafe.Pointer(&protocol), unsafe.Sizeof(protocol)}} {
		var buf *byte
		var n uint32
		if ok, _, err := wtsQuerySession.Call(0, uintptr(session), uintptr(q.class), uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n))); ok == 0 {
			return screenState{}, fmt.Errorf("reading this Windows session: %w", err)
		}
		copy(unsafe.Slice((*byte)(q.into), q.size), unsafe.Slice(buf, min(uintptr(n), q.size)))
		wtsFreeMemory.Call(uintptr(unsafe.Pointer(buf)))
	}
	const disconnected, sessionUnlocked, remoteDesktop, monitors = 4, 1, 2, 80
	displays, _, _ := getSystemMetrics.Call(monitors)
	var s screenState
	switch s.locked = info.flags != sessionUnlocked; { // locked, or unknown
	case info.state == disconnected:
		s.line = "Disconnected: a whole-screen shot, click, key and type need someone to reconnect or sign in at this PC."
	case displays == 0:
		s.line = "No display: a whole-screen shot, click, key and type need one connected."
	case s.locked:
		s.line = lockedText
	case protocol == remoteDesktop:
		s.line, s.usable = "In a remote desktop session.", true
	default:
		s.line, s.usable = "Unlocked.", true
	}
	s.prompt = consent(session) && secureDesktop()
	return s, nil
}

// consent reports whether consent.exe, which shows the administrator prompt,
// runs in session.
func consent(session uint32) bool {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		var s uint32
		if strings.EqualFold(windows.UTF16ToString(e.ExeFile[:]), "consent.exe") && windows.ProcessIdToSessionId(e.ProcessID, &s) == nil && s == session {
			return true
		}
	}
	return false
}

// secureDesktop reports whether the input desktop is not the account's own,
// as for the lock screen or the secure desktop, which no program of the
// account may open.
func secureDesktop() bool {
	const readObjects = 0x0001
	d, _, _ := openInputDesktop.Call(0, 0, readObjects)
	if d == 0 {
		return true
	}
	defer closeDesktop.Call(d)
	const name = 2
	buf := make([]uint16, 64)
	var n uint32
	getUserObjectInfo.Call(d, name, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&n)))
	return !strings.EqualFold(windows.UTF16ToString(buf), "Default")
}

// topWindows are the visible top-level windows, front first.
func topWindows() []windows.HWND {
	enumerated = nil
	windows.EnumWindows(enumerate, nil)
	var shown []windows.HWND
	for _, h := range enumerated {
		var cloaked uint32
		r := rect(h)
		if windows.IsWindowVisible(h) && windows.DwmGetWindowAttribute(h, windows.DWMWA_CLOAKED, unsafe.Pointer(&cloaked), 4) == nil &&
			cloaked == 0 && r.Right > r.Left && r.Bottom > r.Top {
			shown = append(shown, h)
		}
	}
	return shown
}

// children are all of h's child windows, at any depth.
func children(h windows.HWND) []windows.HWND {
	enumerated = nil
	windows.EnumChildWindows(h, enumerate, nil)
	return enumerated
}

// emptyFrame reports whether top is an ApplicationFrameHost frame whose app
// window is not back yet, so its owner is unknown.
func emptyFrame(top windows.HWND) bool {
	host := pid(top)
	if !strings.EqualFold(imageName(image(int(host))), "ApplicationFrameHost") {
		return false
	}
	for _, c := range children(top) {
		if pid(c) != host {
			return false
		}
	}
	return true
}

// security reports whether h, or one of its child windows, is one of
// Windows' own security windows: the administrator prompt, the UAC settings,
// SmartScreen or Windows Security, which Windows 10 keeps in SystemApps and
// Windows 11 installs as Microsoft's package.
func security(h windows.HWND) bool {
	root, err := windows.GetSystemWindowsDirectory()
	programs, perr := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || perr != nil {
		return true
	}
	system := strings.ToLower(filepath.Join(root, "System32")) + `\`
	apps := strings.ToLower(filepath.Join(root, "SystemApps")) + `\`
	packaged := strings.ToLower(filepath.Join(programs, "WindowsApps", "Microsoft.SecHealthUI_"))
	for _, w := range append(children(h), h) {
		path := strings.ToLower(image(int(pid(w))))
		switch {
		case path == "": // unreadable: perhaps one of them
			return true
		case path == system+"dllhost.exe":
			// The UAC settings run in a COM surrogate of their own.
			args := commandLine(int(pid(w)))
			if args == nil || slices.ContainsFunc(args, func(a string) bool { return strings.EqualFold(a, "/Processid:{EA2C6B24-C590-457B-BAC8-4A0F9B13B5B8}") }) {
				return true
			}
		case path == system+"consent.exe", path == system+"useraccountcontrolsettings.exe", path == system+"smartscreen.exe",
			filepath.Base(path) == "sechealthui.exe" && (strings.HasPrefix(path, apps) ||
				strings.HasPrefix(path, packaged) && strings.HasSuffix(filepath.Dir(path), "_8wekyb3d8bbwe")):
			return true
		}
	}
	return false
}

// front uses F24 to request foreground access only when the window needs it.
func front(top windows.HWND) bool {
	const restore = 9
	if iconic, _, _ := isIconic.Call(uintptr(top)); iconic != 0 {
		showWindowAsync.Call(uintptr(top), restore) // ShowWindow would wait on a hung window
	} else if inFront(top) {
		return true
	}
	const f24, up = 0x87, 0x0002
	send([]KeyInput{{typ: 1, vk: f24}, {typ: 1, vk: f24, flags: up}})
	setForegroundWindow.Call(uintptr(top))
	for range 20 {
		if iconic, _, _ := isIconic.Call(uintptr(top)); iconic == 0 && inFront(top) { // restored, as ShowWindowAsync does not wait
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// point is a POINT.
type point struct{ X, Y int32 }

// hung reports whether h's thread has not taken a message for a while, so
// drawing or restoring it would wait.
func hung(h windows.HWND) bool {
	r, _, _ := isHungAppWindow.Call(uintptr(h))
	return r != 0
}

// below reports whether h's program runs at om's integrity level or lower,
// so its input from om is not dropped; false when its level is unreadable.
func below(h windows.HWND) bool {
	mine, err := integrity(windows.GetCurrentProcessToken())
	if err != nil {
		return false
	}
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid(h))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	theirs, err := integrity(token)
	return err == nil && theirs <= mine
}

// integrity is a token's integrity level, such as 0x2000 for medium.
func integrity(t windows.Token) (uint32, error) {
	b := make([]byte, 64)
	var n uint32
	if err := windows.GetTokenInformation(t, windows.TokenIntegrityLevel, &b[0], uint32(len(b)), &n); err != nil {
		return 0, err
	}
	sid := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&b[0])).Label.Sid
	return sid.SubAuthority(uint32(sid.SubAuthorityCount()) - 1), nil
}

// inFront reports whether top is the foreground window, and visible, as
// Windows lets a hidden window be the foreground one.
func inFront(top windows.HWND) bool {
	return windows.GetForegroundWindow() == top && windows.IsWindowVisible(top)
}

// pushButton reports whether b is an enabled, visible push button or command
// link, the buttons a click presses; check boxes and radio buttons, also of
// class Button, change only on a real click.
func pushButton(b windows.HWND) bool {
	const typeMask = 0xF
	style := -16 // GWL_STYLE
	s, _, _ := getWindowLong.Call(uintptr(b), uintptr(style))
	enabled, _, _ := isWindowEnabled.Call(uintptr(b))
	switch s & typeMask {
	case 0x0, 0x1, 0xE, 0xF: // push, default push, command link, default command link
		return class(b) == "Button" && enabled != 0 && windows.IsWindowVisible(b)
	}
	return false
}

// KeyInput and mouseInput are SendInput's INPUT on 64-bit Windows, of 40 bytes.
type KeyInput struct {
	typ         uint32
	_           uint32
	vk, scan    uint16
	flags, time uint32
	extra       uintptr
	_           [8]byte
}

type mouseInput struct {
	typ         uint32
	_           uint32
	dx, dy      int32
	data, flags uint32
	time        uint32
	extra       uintptr
}

// A program polling once per frame can miss down and up in a single batch.
// Release even if interrupted or the pressed control moved focus elsewhere.
func click() error {
	const leftDown, leftUp = 0x0002, 0x0004
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	defer signal.Stop(stop)
	if err := send([]mouseInput{{flags: leftDown}}); err != nil {
		return err
	}
	select {
	case <-time.After(80 * time.Millisecond):
	case <-stop:
	}
	return send([]mouseInput{{flags: leftUp}})
}

// send gives Windows the inputs in one SendInput.
func send[T KeyInput | mouseInput](in []T) error {
	if len(in) == 0 {
		return nil // such as type of ""
	}
	if n, _, err := sendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0])); int(n) != len(in) {
		return fmt.Errorf("Windows took %d of %d inputs: %v", n, len(in), err)
	}
	return nil
}

// keys are the names om screen key knows, with their virtual-key codes;
// extended keys are those of the cursor and editing block.
var (
	modifiers = map[string]uint16{"ctrl": 0x11, "alt": 0x12, "shift": 0x10, "win": 0x5B}
	keys      = map[string]uint16{"enter": 0x0D, "esc": 0x1B, "tab": 0x09, "space": 0x20, "backspace": 0x08, "delete": 0x2E, "insert": 0x2D,
		"home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22, "up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27}
	extended = map[uint16]bool{0x2E: true, 0x2D: true, 0x24: true, 0x23: true, 0x21: true, 0x22: true, 0x26: true, 0x28: true, 0x25: true, 0x27: true, 0x5B: true}
)

// ParseKeys reads a key such as enter, f5, a or ctrl+shift+s as the inputs
// that press and release it.
func ParseKeys(name string) ([]KeyInput, error) {
	parts := strings.Split(strings.ToLower(name), "+")
	var held []uint16
	for _, m := range parts[:len(parts)-1] {
		vk, ok := modifiers[m]
		if !ok {
			return nil, fmt.Errorf("%q in %q is not ctrl, alt, shift or win.", m, name)
		}
		held = append(held, vk)
	}
	last := parts[len(parts)-1]
	vk, ok := keys[last]
	if !ok {
		vk, ok = modifiers[last]
	}
	switch n, err := strconv.Atoi(strings.TrimPrefix(last, "f")); {
	case ok:
	case len(last) == 1 && (last[0] >= 'a' && last[0] <= 'z' || last[0] >= '0' && last[0] <= '9'):
		vk = uint16(strings.ToUpper(last)[0])
	case strings.HasPrefix(last, "f") && err == nil && n >= 1 && n <= 24:
		vk = uint16(0x70 + n - 1)
	default:
		return nil, fmt.Errorf("%q is not a key such as enter, f5, a or ctrl+s.", name)
	}
	held = append(held, vk)
	const extendedKey, up = 0x0001, 0x0002
	in := make([]KeyInput, 2*len(held))
	for i, vk := range held {
		var flags uint32
		if extended[vk] {
			flags = extendedKey
		}
		in[i], in[len(in)-1-i] = KeyInput{typ: 1, vk: vk, flags: flags}, KeyInput{typ: 1, vk: vk, flags: flags | up}
	}
	return in, nil
}

// typed is the inputs that type text as Unicode characters, a new line as
// enter.
func typed(text string) []KeyInput {
	const unicode, up, enter = 0x0004, 0x0002, 0x0D
	var in []KeyInput
	for _, u := range windows.StringToUTF16(strings.ReplaceAll(text, "\r\n", "\n")) {
		switch u {
		case 0:
		case '\n':
			in = append(in, KeyInput{typ: 1, vk: enter}, KeyInput{typ: 1, vk: enter, flags: up})
		default:
			in = append(in, KeyInput{typ: 1, scan: u, flags: unicode}, KeyInput{typ: 1, scan: u, flags: unicode | up})
		}
	}
	return in
}

// shot is the whole screen, or h's window drawn with its full content, at its
// own pixels. A window shot must never include the rest of the desktop.
func shot(h windows.HWND, desktopUsable bool) (*img.RGBA, error) {
	failed := errors.New("Windows could not copy the screen.")
	if h != 0 {
		failed = fmt.Errorf("Windows could not draw window %d.", h)
	}
	var x, y, w, height int32
	if h == 0 {
		const left, top, width, tall = 76, 77, 78, 79 // the virtual screen, every monitor
		for i, m := range []*int32{&x, &y, &w, &height} {
			v, _, _ := getSystemMetrics.Call(uintptr([]int{left, top, width, tall}[i]))
			*m = int32(v)
		}
	} else {
		r := rect(h)
		w, height = r.Right-r.Left, r.Bottom-r.Top
	}
	if w <= 0 || height <= 0 {
		return nil, failed
	}
	// During exclusive presentation both BitBlt and PrintWindow can succeed
	// with the last frame from before the application took over the display.
	if desktopUsable {
		const exclusive = 3 // QUNS_RUNNING_D3D_FULL_SCREEN
		var state uint32
		query := windows.NewLazySystemDLL("shell32.dll").NewProc("SHQueryUserNotificationState")
		if hr, _, _ := query.Call(uintptr(unsafe.Pointer(&state))); hr != 0 {
			return nil, fmt.Errorf("checking full-screen mode: HRESULT %#x", uint32(hr))
		}
		if state == exclusive {
			if h == 0 {
				return duplicateDesktop(img.Rect(int(x), int(y), int(x+w), int(y+height)))
			}
			if h == windows.GetForegroundWindow() {
				return nil, errors.New("Windows cannot reliably capture this full-screen window alone. Use om screen shot for the whole screen.")
			}
		}
	}
	screen, _, _ := getDC.Call(0)
	if screen == 0 {
		return nil, failed
	}
	defer releaseDC.Call(0, screen)
	dc, _, _ := createCompatibleDC.Call(screen)
	defer deleteDC.Call(dc)
	// A bitmap om reads directly, top-down BGRA, as GetDIBits failed on a Windows 10 test PC.
	header := struct {
		size                 uint32
		width, height        int32
		planes, bits         uint16
		compression, image   uint32
		xPerMeter, yPerMeter int32
		used, important      uint32
	}{size: 40, width: w, height: -height, planes: 1, bits: 32}
	var bits unsafe.Pointer
	bmp, _, _ := createDIBSection.Call(screen, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dc == 0 || bmp == 0 {
		return nil, failed
	}
	defer deleteObject.Call(bmp)
	old, _, _ := selectObject.Call(dc, bmp)
	defer selectObject.Call(dc, old)
	if h == 0 {
		const srcCopy, captureBlt = 0x00CC0020, 0x40000000
		if ok, _, _ := bitBlt.Call(dc, 0, 0, uintptr(w), uintptr(height), screen, uintptr(x), uintptr(y), srcCopy|captureBlt); ok == 0 {
			return nil, failed
		}
	} else {
		const renderFullContent = 2
		if ok, _, _ := printWindow.Call(uintptr(h), dc, renderFullContent); ok == 0 {
			return nil, failed
		}
	}
	gdiFlush.Call()
	pic := img.NewRGBA(img.Rect(0, 0, int(w), int(height)))
	copy(pic.Pix, unsafe.Slice((*byte)(bits), len(pic.Pix)))
	return fromBGRA(pic), nil
}

func fromBGRA(pic *img.RGBA) *img.RGBA {
	for i := 0; i < len(pic.Pix); i += 4 {
		pic.Pix[i], pic.Pix[i+2], pic.Pix[i+3] = pic.Pix[i+2], pic.Pix[i], 0xFF
	}
	return pic
}

func rect(h windows.HWND) windows.Rect {
	var r windows.Rect
	getWindowRect.Call(uintptr(h), uintptr(unsafe.Pointer(&r)))
	return r
}

func title(h windows.HWND) string {
	buf := make([]uint16, 512)
	n, _, _ := getWindowText.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf[:n])
}

func class(h windows.HWND) string {
	buf := make([]uint16, 256)
	n, _ := windows.GetClassName(h, &buf[0], int32(len(buf)))
	return windows.UTF16ToString(buf[:n])
}

func pid(h windows.HWND) uint32 {
	var p uint32
	windows.GetWindowThreadProcessId(h, &p)
	return p
}

// program is a process's image name without .exe, or "" when it is unreadable.
func program(pid uint32) string {
	if path := image(int(pid)); path != "" {
		return imageName(path)
	}
	return ""
}
