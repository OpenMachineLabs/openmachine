package daemon

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unsafe"

	"golang.org/x/net/http/httpproxy"
	"golang.org/x/sys/windows"
)

var (
	winhttp                 = windows.NewLazySystemDLL("winhttp.dll")
	winHTTPGetIEProxyConfig = winhttp.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	winHTTPOpen             = winhttp.NewProc("WinHttpOpen")
	winHTTPGetProxyForURL   = winhttp.NewProc("WinHttpGetProxyForUrl")
	winHTTPCloseHandle      = winhttp.NewProc("WinHttpCloseHandle")
	globalFree              = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

// ProxyRetry is how long om goes direct after a proxy refused a connection before it tries the proxy
// again; tests shorten it.
var ProxyRetry = time.Minute

// proxyRefusals holds when each proxy last refused a connection, and the proxy om's latest request went around.
var proxyRefusals = struct {
	sync.Mutex
	at     map[string]time.Time
	around string
}{at: map[string]time.Time{}}

// OwnProxy chooses the proxy for a request of om's own: om's environment's https_proxy with its no_proxy
// (Windows' environment ignores case), else the account's PAC script, else its fixed proxy with its bypass
// list. While that proxy does not accept connections, om goes direct.
func OwnProxy(req *http.Request) (*url.URL, error) {
	c := httpproxy.Config{HTTPSProxy: os.Getenv("https_proxy"), NoProxy: os.Getenv("no_proxy")}
	if c.HTTPSProxy == "" {
		pac, list, bypass, err := accountProxy()
		if err != nil {
			return nil, err
		}
		if pac != "" {
			p := listProxy(pacProxy(pac, req.URL.String()), req.URL.Scheme)
			c = httpproxy.Config{HTTPProxy: p, HTTPSProxy: p}
		} else {
			c = httpproxy.Config{HTTPProxy: listProxy(list, "http"), HTTPSProxy: listProxy(list, "https"), NoProxy: noProxy(bypass)}
		}
	}
	u, err := c.ProxyFunc()(req.URL)
	if err != nil {
		return nil, err
	}
	around := ""
	if u != nil && proxyRefuses(proxyAddr(u)) {
		around, u = proxyAddr(u), nil
	}
	proxyRefusals.Lock()
	proxyRefusals.around = around
	proxyRefusals.Unlock()
	return u, nil
}

// RefusingProxy is the proxy, as host:port, that om's latest request went around while it still refuses
// connections, or "".
func RefusingProxy() string {
	proxyRefusals.Lock()
	addr := proxyRefusals.around
	proxyRefusals.Unlock()
	if addr == "" || !proxyRefuses(addr) {
		return ""
	}
	return addr
}

// SessionProxy returns the proxy variables to add to a session's base environment env, from the account's
// settings, and a notice for the session's stderr, or "". It adds none when env holds the account's own.
func SessionProxy(env []string) (add []string, notice string) {
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		switch strings.ToLower(name) {
		case "http_proxy", "https_proxy", "all_proxy", "no_proxy":
			return nil, ""
		}
	}
	pac, list, bypass, err := accountProxy()
	if err != nil {
		return nil, ""
	}
	httpProxy, httpsProxy := listProxy(list, "http"), listProxy(list, "https")
	if pac != "" {
		answers := map[string]bool{}
		for _, target := range []string{"https://github.com/", "https://registry.npmjs.org/", "https://pypi.org/", "https://huggingface.co/"} {
			answers[listProxy(pacProxy(pac, target), "https")] = true
		}
		if len(answers) > 1 {
			return nil, "Open Machine: your proxy setup script picks different proxies for GitHub, npm, PyPI and Hugging Face, so this session has no proxy variables; set them yourself if needed.\r\n"
		}
		for p := range answers {
			httpProxy, httpsProxy = p, p
		}
	}
	for _, v := range [][2]string{{"http_proxy", httpProxy}, {"https_proxy", httpsProxy}} {
		p := v[1]
		if p == "" {
			continue
		}
		if !strings.Contains(p, "://") {
			p = "http://" + p
		}
		u, err := url.Parse(p)
		if err != nil {
			continue
		}
		add = append(add, v[0]+"="+u.String())
		if addr := proxyAddr(u); notice == "" && proxyRefuses(addr) {
			notice = "Open Machine: your proxy " + addr + " does not accept connections. Start your proxy app, or commands that use it will fail.\r\n"
		}
	}
	if add != nil {
		add = append(add, "no_proxy="+noProxy(bypass))
	}
	return add, notice
}

// proxyRefuses reports whether the proxy at addr refuses TCP connections: for ProxyRetry after it refused one,
// and otherwise when a new connection is refused or not answered in 5 s.
func proxyRefuses(addr string) bool {
	proxyRefusals.Lock()
	recent := time.Since(proxyRefusals.at[addr]) < ProxyRetry
	proxyRefusals.Unlock()
	if recent {
		return true
	}
	// Windows retries a connection the other side refused before it reports it, hence the long timeout.
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err == nil {
		c.Close()
	}
	var ne net.Error
	if !errors.Is(err, windows.WSAECONNREFUSED) && !(errors.As(err, &ne) && ne.Timeout()) {
		return false
	}
	proxyRefusals.Lock()
	proxyRefusals.at[addr] = time.Now()
	proxyRefusals.Unlock()
	return true
}

// proxyAddr is a proxy URL's host:port, with its scheme's port when it names none.
func proxyAddr(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// accountProxy reads the account's proxy settings: a PAC script's URL, else a proxy list and its bypass list.
func accountProxy() (pac, list, bypass string, err error) {
	var c struct { // WINHTTP_CURRENT_USER_IE_PROXY_CONFIG
		_                 int32
		pac, list, bypass *uint16
	}
	if ok, _, err := winHTTPGetIEProxyConfig.Call(uintptr(unsafe.Pointer(&c))); ok == 0 {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) { // the account has none
			return "", "", "", nil
		}
		return "", "", "", fmt.Errorf("reading the account's proxy settings: %w", err)
	}
	return winHTTPString(c.pac), winHTTPString(c.list), winHTTPString(c.bypass), nil
}

// pacProxy evaluates the PAC script at pac for target and returns its proxy list, or "" for none. A script
// that fails, as when the proxy app that serves it has quit, gives none, as in Windows' browsers.
func pacProxy(pac, target string) string {
	pacURL, err1 := windows.UTF16PtrFromString(pac)
	targetURL, err2 := windows.UTF16PtrFromString(target)
	if err1 != nil || err2 != nil {
		return ""
	}
	session, _, _ := winHTTPOpen.Call(0, 1 /* WINHTTP_ACCESS_TYPE_NO_PROXY */, 0, 0, 0)
	if session == 0 {
		return ""
	}
	defer winHTTPCloseHandle.Call(session)
	options := struct { // WINHTTP_AUTOPROXY_OPTIONS
		flags, _ uint32
		url      *uint16
		_        uintptr
		_        uint32
		_        int32
	}{flags: 2 /* WINHTTP_AUTOPROXY_CONFIG_URL */, url: pacURL}
	var info struct { // WINHTTP_PROXY_INFO
		_            uint32
		list, bypass *uint16
	}
	if ok, _, _ := winHTTPGetProxyForURL.Call(session, uintptr(unsafe.Pointer(targetURL)), uintptr(unsafe.Pointer(&options)), uintptr(unsafe.Pointer(&info))); ok == 0 {
		return ""
	}
	winHTTPString(info.bypass)
	return winHTTPString(info.list)
}

// winHTTPString returns a string WinHTTP allocated, and frees it.
func winHTTPString(p *uint16) string {
	if p == nil {
		return ""
	}
	defer globalFree.Call(uintptr(unsafe.Pointer(p)))
	return windows.UTF16PtrToString(p)
}

// listProxy returns the proxy a Windows proxy list such as "host:port" or "http=host:port;https=host:port"
// gives scheme: its first entry for scheme or for every scheme, or "".
func listProxy(list, scheme string) string {
	for _, e := range strings.FieldsFunc(list, proxySeparator) {
		s, addr, named := strings.Cut(e, "=")
		if !named {
			return e
		}
		if strings.EqualFold(s, scheme) {
			return addr
		}
	}
	return ""
}

// noProxy converts a Windows bypass list to no_proxy: 127.* and the like become networks, *.x becomes .x,
// <local> goes, and localhost, 127.0.0.1 and ::1 are added.
func noProxy(bypass string) string {
	var hosts []string
	for _, e := range strings.FieldsFunc(bypass, proxySeparator) {
		switch {
		case strings.EqualFold(e, "<local>"):
		case strings.HasPrefix(e, "*."):
			hosts = append(hosts, e[1:])
		default:
			hosts = append(hosts, bypassNetwork(e))
		}
	}
	return strings.Join(append(hosts, "localhost", "127.0.0.1", "::1"), ",")
}

// bypassNetwork returns an IPv4 pattern such as 192.168.* as its network, 192.168.0.0/16, and any other entry as is.
func bypassNetwork(e string) string {
	head := e
	for strings.HasSuffix(head, ".*") {
		head = strings.TrimSuffix(head, ".*")
	}
	octets := strings.Count(head, ".") + 1
	if head == e || octets > 3 {
		return e
	}
	a, err := netip.ParseAddr(head + strings.Repeat(".0", 4-octets))
	if err != nil {
		return e
	}
	return netip.PrefixFrom(a, 8*octets).String()
}

// proxySeparator separates the entries of Windows' proxy and bypass lists.
func proxySeparator(r rune) bool { return r == ';' || unicode.IsSpace(r) }
