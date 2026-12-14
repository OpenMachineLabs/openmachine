package headless

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/connector"
	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// What om install -check reads of this PC; tests replace them.
var (
	// X64 reports whether the PC's native machine is x64.
	X64 = func() bool {
		var process, native uint16
		return windows.IsWow64Process2(windows.CurrentProcess(), &process, &native) == nil && native == 0x8664 // IMAGE_FILE_MACHINE_AMD64
	}
	// Build is Windows' build number.
	Build = func() uint32 { return windows.RtlGetVersion().BuildNumber }
	// SignedIn is the account signed in to the Windows session om runs in.
	SignedIn = signedIn
)

// Where a first install's Connector and updates go when the installer names none.
const (
	defaultServer    = "https://api.openmachine.app"
	defaultChannel   = "stable"
	defaultDownloads = "https://downloads.openmachine.app/windows"
)

var loginForm = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,31}$`)

// LoginName is the login name of the Windows account named sam: sam itself
// when SSH and Cloud take it as a user name and it is not root, else user.
func LoginName(sam string) string {
	if loginForm.MatchString(sam) && sam != "root" {
		return sam
	}
	return "user"
}

// What install -check and uninstall refuse another account's elevation and install with.
const (
	sessionLine = "Open Machine installs only for the signed-in Windows account, which must approve the installer as an administrator itself, not with another account's password. Sign in as an administrator, or make this account one, then run the installer again."
	ownerLine   = "Open Machine is installed for another account on this PC; only that account can uninstall it, in Settings › Apps."
)

// account is the account om runs as.
func account() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return u.User.Sid.Copy()
}

// signedIn is the account signed in to the Windows session om runs in.
func signedIn() (*windows.SID, error) {
	query := windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")
	read := func(class uintptr) (string, error) {
		var buf *uint16
		var n uint32
		if r, _, err := query.Call(0, 0xFFFFFFFF, class, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n))); r == 0 { // WTS_CURRENT_SESSION
			return "", err
		}
		defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(buf)))
		return windows.UTF16PtrToString(buf), nil
	}
	user, err := read(5) // WTSUserName
	if err != nil {
		return nil, err
	}
	domain, err := read(7) // WTSDomainName
	if err != nil {
		return nil, err
	}
	sid, _, _, err := windows.LookupSID("", domain+`\`+user)
	return sid, err
}

// ownerPath is the file that names the account this install is for.
func ownerPath() string { return filepath.Join(Folder(), "owner") }

// installOwner is the account this install is for, nil when none: also when
// owner names a local account of this PC that was deleted.
func installOwner() (*windows.SID, error) {
	b, err := os.ReadFile(ownerPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sid, err := windows.StringToSid(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, err
	}
	if _, _, _, err := sid.LookupAccount(""); errors.Is(err, windows.ERROR_NONE_MAPPED) {
		name, cerr := windows.ComputerName()
		machine, _, _, lerr := windows.LookupSID("", name)
		if cerr == nil && lerr == nil && strings.HasPrefix(sid.String(), machine.String()+"-") {
			return nil, nil
		}
	}
	return sid, nil
}

// check is om install -check: an x64 PC with Windows 10 22H2 or 11, no
// Administrator protection, the signed-in account elevated, no install for
// another account, and no newer install.
func (m *machine) check() error {
	if b := Build(); !X64() || b != 19045 && b < 22000 {
		return whole("Open Machine needs Windows 11 or Windows 10 22H2 on an x64 PC.")
	}
	if AdminProtection() {
		return whole(adminLine)
	}
	me, err := account()
	session, serr := SignedIn()
	if err != nil || serr != nil || !me.Equals(session) {
		return whole(sessionLine)
	}
	owner, err := installOwner()
	if err != nil {
		return fail("%s cannot be read (%v).", ownerPath(), err)
	}
	if owner != nil && !owner.Equals(me) {
		return whole(ownerLine)
	}
	if err := m.load(); err != nil {
		return err
	}
	if newer(m.rec.Release.Version, Version) {
		return whole(fmt.Sprintf("Open Machine %s is newer than this installer; nothing was changed. Download the latest from openmachine.app.", m.rec.Release.Version))
	}
	return nil
}

// stateDirs are om's, the Connector's and Core's state folders.
func (m *machine) stateDirs() []string {
	return []string{m.state, filepath.Join(m.home, `.local\state\openmachine-connector`), filepath.Join(m.home, `.local\state\openmachine`)}
}

// repair makes dir, a folder under home, and all it holds inherit the
// profile's permissions again and belong to the account, when another account
// can change dir. It works through a handle to each item and follows no link:
// one on the way from home to dir or inside dir, which could name any folder,
// is refused. The folders on the way stay open, so none is replaced meanwhile.
func repair(home, dir string, me *windows.SID) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	rel, err := filepath.Rel(home, dir)
	if err != nil {
		return err
	}
	path, h := home, windows.Handle(0)
	for _, part := range strings.Split(rel, `\`) {
		path = filepath.Join(path, part)
		if h, err = openItem(path, true, windows.WRITE_DAC|windows.WRITE_OWNER); err != nil {
			return err
		}
		defer windows.CloseHandle(h)
	}
	if connector.CheckPrivate(dir) == nil {
		return nil
	}
	none, err := windows.SecurityDescriptorFromString("D:")
	if err != nil {
		return err
	}
	acl, _, err := none.DACL()
	if err != nil {
		return err
	}
	if err := inherit(h, dir, true, me, acl); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if connector.CheckPrivate(dir) != nil {
		return unsafeLine(dir)
	}
	return nil
}

// inherit gives the item at path, open as h, and all it holds, each after its
// folder, the account as owner and only the permissions its folder passes on:
// an empty, unprotected DACL set through a handle takes them.
func inherit(h windows.Handle, path string, folder bool, me *windows.SID, none *windows.ACL) error {
	err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION, me, nil, none, nil)
	if err != nil || !folder {
		return err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		child := filepath.Join(path, e.Name())
		h, err := openItem(child, e.IsDir(), windows.WRITE_DAC|windows.WRITE_OWNER)
		if err != nil {
			return err
		}
		err = inherit(h, child, e.IsDir(), me, none)
		windows.CloseHandle(h)
		if err != nil {
			return err
		}
	}
	return nil
}

// openItem opens path itself with access, a folder or a file as folder says,
// and refuses a link. A folder is opened to list it, so that while the handle
// is open it is neither renamed nor replaced.
func openItem(path string, folder bool, access uint32) (windows.Handle, error) {
	access |= windows.READ_CONTROL | windows.FILE_READ_ATTRIBUTES
	if folder {
		access |= windows.FILE_LIST_DIRECTORY
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != folder {
		windows.CloseHandle(h)
		return 0, unsafeLine(path)
	}
	return h, nil
}

// install is om install, which the installer runs as the account, elevated,
// from the version it installed. It records what names no version, sets up a
// first install, then switches the firewall rule, the root om.exe and the
// task to this version and restarts om. A failing step stops the steps after
// it; a step already done is left as it is.
func (m *machine) install(server, channel, downloads string) error {
	if !elevated() {
		return fail("om install runs only from Open Machine's installer.")
	}
	if err := m.check(); err != nil {
		return err
	}
	me, err := account()
	if err != nil {
		return err
	}
	for _, dir := range m.stateDirs() {
		if err := repair(m.home, dir, me); err != nil {
			return err
		}
	}
	if err := m.take(); err != nil {
		return err
	}
	if err := os.WriteFile(ownerPath(), []byte(me.String()), 0o644); err != nil {
		return fail("%s cannot be written (%v).", ownerPath(), err)
	}
	first := m.rec.Release.Version == ""
	if m.rec.Login == "" {
		sam, _, _, err := me.LookupAccount("")
		if err != nil {
			return fail("this Windows account's name cannot be read (%v).", err)
		}
		m.rec.Login = LoginName(sam)
	}
	if m.rec.Release.Channel == "" {
		m.rec.Release = release{Channel: defaultChannel, Downloads: defaultDownloads, Server: defaultServer}
		if channel != "" {
			m.rec.Release.Channel = channel
		}
		if downloads != "" {
			m.rec.Release.Downloads = strings.TrimRight(downloads, "/")
		}
		if server != "" {
			m.rec.Release.Server = server
		}
	}
	if err := m.save(); err != nil {
		return err
	}
	if first {
		if _, err := m.connector(m.bundle, nil, "configure", "--server", m.rec.Release.Server); err != nil {
			return fail("the Connector could not be configured (%s). Run the installer again.", code(err))
		}
		daemon.SetKeepOnline(m.state, true) // a managed or refused setting leaves it off, as om status shows
	}
	for _, step := range []func() error{m.addPath, runEntry, longPaths, m.firewall, m.relinkRoot, m.registerTask} {
		if err := step(); err != nil {
			return fail("Open Machine could not be set up (%v). Run the installer again.", err)
		}
	}
	m.rec.Release.Version = Version
	if err := m.save(); err != nil {
		return err
	}
	return m.restartTask()
}

// addPath appends the install folder to the account's PATH, keeping its
// registry type, and tells running programs.
func (m *machine) addPath() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	path, kind, err := k.GetStringValue("Path")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	if slices.ContainsFunc(filepath.SplitList(path), func(e string) bool { return strings.EqualFold(strings.TrimRight(e, `\`), Folder()) }) {
		return nil
	}
	if path != "" && !strings.HasSuffix(path, ";") {
		path += ";"
	}
	path += Folder()
	if kind == registry.EXPAND_SZ {
		err = k.SetExpandStringValue("Path", path)
	} else {
		err = k.SetStringValue("Path", path)
	}
	if err == nil {
		settingChanged()
	}
	return err
}

// removePath removes the install folder from the account's PATH.
func removePath() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	path, kind, err := k.GetStringValue("Path")
	if err != nil {
		return nil
	}
	entries := filepath.SplitList(path)
	kept := slices.DeleteFunc(slices.Clone(entries), func(e string) bool { return strings.EqualFold(strings.TrimRight(e, `\`), Folder()) })
	if len(kept) == len(entries) {
		return nil
	}
	if kind == registry.EXPAND_SZ {
		err = k.SetExpandStringValue("Path", strings.Join(kept, ";"))
	} else {
		err = k.SetStringValue("Path", strings.Join(kept, ";"))
	}
	if err == nil {
		settingChanged()
	}
	return err
}

// settingChanged tells running programs that the environment changed.
func settingChanged() {
	env, _ := windows.UTF16PtrFromString("Environment")
	windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW").Call(0xFFFF, 0x001A, 0, uintptr(unsafe.Pointer(env)), 0x0002, 5000, 0) // HWND_BROADCAST, WM_SETTINGCHANGE, SMTO_ABORTIFHUNG
}

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// runEntry starts the tray app when the account signs in.
func runEntry() error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue("Open Machine", `"`+filepath.Join(Folder(), "OpenMachine.exe")+`"`)
}

// longPaths lets programs use paths longer than 260 characters.
func longPaths() error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\FileSystem`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetDWordValue("LongPathsEnabled", 1)
}

// registryInt reads a DWORD of HKLM.
func registryInt(key, name string) (uint64, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.QUERY_VALUE)
	if err != nil {
		return 0, err
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue(name)
	return v, err
}

// netsh runs netsh's firewall command with the command line as given, which
// Go's quoting of each argument would change.
func netsh(line string) error {
	cmd := exec.Command("netsh")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: "netsh advfirewall firewall " + line}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("netsh: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// firewall replaces the rule that lets this version's om.exe accept
// connections.
func (m *machine) firewall() error {
	removeFirewall()
	return netsh(`add rule name="Open Machine" dir=in action=allow enable=yes profile=any program="` + filepath.Join(m.bundle, "om.exe") + `"`)
}

func removeFirewall() error {
	netsh(`delete rule name="Open Machine"`) // fails when there is none
	return nil
}

// relinkRoot points the root om.exe at this version's: a new link renamed
// over the old one.
func (m *machine) relinkRoot() error {
	link, target := filepath.Join(Folder(), "om.exe"), filepath.Join(m.bundle, "om.exe")
	if current, _ := os.Readlink(link); current == target {
		return nil
	}
	os.Remove(link + ".new")
	if err := os.Symlink(target, link+".new"); err != nil {
		return err
	}
	return os.Rename(link+".new", link)
}

// leave ends om and removes this machine from Open Machine. When Cloud cannot
// be reached, device identity has turned the machine off, and the task is
// enabled again.
func (m *machine) leave() error {
	if err := m.take(); err != nil {
		return err
	}
	if err := m.stopTask(); err != nil {
		return err
	}
	reply, err := m.connector(m.bundle, nil, "remove")
	if err == nil && reply["status"] != "removed" {
		err = &ownerError{code: text(reply, "errors", "cloud_revocation") + text(reply, "errors", "local_removal")}
	}
	if err != nil {
		if restart := m.repairTask(); restart != nil {
			return fail("removal failed and the scheduled task could not be restarted (%v). Run om up in an administrator terminal.", restart)
		}
		return whole("Open Machine could not reach its server to remove this PC from your Open Machine account; nothing was removed. Connect to the internet and uninstall again, or run om up to turn this PC back on.")
	}
	return nil
}

// owned refuses an uninstall under Administrator protection or by another
// account, and reports whether the install has an owner.
func owned() (bool, error) {
	if AdminProtection() {
		return false, whole(adminLine)
	}
	owner, err := installOwner()
	if err != nil {
		return false, fail("%s cannot be read (%v).", ownerPath(), err)
	}
	me, err := account()
	if err != nil {
		return false, err
	}
	if owner != nil && !owner.Equals(me) {
		return false, whole(ownerLine)
	}
	return owner != nil, nil
}

// uninstall is om uninstall -from-uninstaller, which the uninstaller runs
// before it removes the install folder: it removes this machine from Open
// Machine and everything om added outside that folder, except long paths and
// ~/.openmachine. An install whose owner was deleted loses only the task,
// the firewall rule and owner.
func (m *machine) uninstall() error {
	ok, err := owned()
	if err != nil {
		return err
	}
	if !ok {
		return errors.Join(deleteTask(), removeFirewall(), removeIfAny(ownerPath()))
	}
	if err := m.leave(); err != nil {
		return err
	}
	if _, err := daemon.SetKeepOnline(m.state, false); err != nil {
		return fail("uninstall could not restore the sleep setting (%v). Uninstall again.", err)
	}
	m.lock.Close() // in a state folder it removes
	m.lock = nil
	run := []error{endInstalled(), removeFirewall(), removePath(), removeRunEntry(), deleteTask(), daemon.RemoveInclude(m.home, m.state)}
	updates, _ := filepath.Glob(filepath.Join(Folder(), "update-*")) // left by an update that stopped
	for _, dir := range append(m.stateDirs(), updates...) {
		run = append(run, os.RemoveAll(dir))
	}
	if err := errors.Join(run...); err != nil {
		return fail("Open Machine could not be removed completely (%v). Uninstall it again.", err)
	}
	// Last, so that a failed uninstall can run again: the uninstaller runs this om.exe.
	return errors.Join(removeIfAny(filepath.Join(Folder(), "om.exe")), removeIfAny(ownerPath()))
}

func removeIfAny(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func removeRunEntry() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	if err := k.DeleteValue("Open Machine"); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

// endInstalled ends every process, but this one, whose program is in the
// install folder, and waits up to 5 s for each: their files are about to be
// deleted.
func endInstalled() error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	prefix := strings.ToLower(Folder()) + `\`
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		if entry.ProcessID == windows.GetCurrentProcessId() {
			continue
		}
		p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, entry.ProcessID)
		if err != nil {
			continue
		}
		name := make([]uint16, windows.MAX_LONG_PATH)
		n := uint32(len(name))
		if windows.QueryFullProcessImageName(p, 0, &name[0], &n) == nil && strings.HasPrefix(strings.ToLower(windows.UTF16ToString(name[:n])), prefix) {
			if windows.TerminateProcess(p, 1) == nil {
				windows.WaitForSingleObject(p, 5000)
			}
		}
		windows.CloseHandle(p)
	}
	return nil
}

// uninstallCommand is om uninstall: as the uninstaller's, up to removing
// this machine from Open Machine, then it starts the uninstaller and exits,
// so that nothing it runs is in use. Not elevated, it runs itself elevated,
// which asks once, and prints that copy's line, which it reads from result.
func (m *machine) uninstallCommand(result string) error {
	if !elevated() {
		return m.uninstallElevated()
	}
	err := func() error {
		ok, err := owned()
		if err == nil && ok {
			err = m.leave()
		}
		if err != nil {
			return err
		}
		return exec.Command(filepath.Join(Folder(), "uninstall.exe"), "/S").Start()
	}()
	if result == "" || err == nil {
		return err
	}
	line := err.Error()
	if f := (*failure)(nil); errors.As(err, &f) && !f.whole {
		line = "om: " + line
	}
	os.WriteFile(result, []byte(line), 0o600)
	return &failure{} // the om that started this one prints its line
}

// uninstallElevated runs om uninstall elevated, waits for it, and fails with
// its line.
func (m *machine) uninstallElevated() error {
	dir, err := os.MkdirTemp("", "openmachine-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	result := filepath.Join(dir, "line.txt")
	self, err := Executable()
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(self)
	params, _ := windows.UTF16PtrFromString(`uninstall -result "` + result + `"`)
	info := shellExecuteInfo{mask: 0x40, verb: verb, file: file, parameters: params} // SEE_MASK_NOCLOSEPROCESS; SW_HIDE
	info.size = uint32(unsafe.Sizeof(info))
	if r, _, err := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info))); r == 0 {
		return fail("om uninstall was not approved (%v).", err)
	}
	defer windows.CloseHandle(info.process)
	windows.WaitForSingleObject(info.process, windows.INFINITE)
	var exit uint32
	windows.GetExitCodeProcess(info.process, &exit)
	if exit == 0 {
		return nil
	}
	line, err := os.ReadFile(result)
	if err != nil || len(line) == 0 {
		return fail("om uninstall stopped (exit code %d). Run it again.", exit)
	}
	return whole(string(line))
}

// shellExecuteInfo is SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	size       uint32
	mask       uint32
	window     windows.Handle
	verb       *uint16
	file       *uint16
	parameters *uint16
	directory  *uint16
	show       int32
	instance   windows.Handle
	idList     uintptr
	class      *uint16
	keyClass   windows.Handle
	hotKey     uint32
	icon       windows.Handle
	process    windows.Handle
}
