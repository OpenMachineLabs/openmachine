package daemon

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

var (
	wininet             = windows.NewLazySystemDLL("wininet.dll")
	internetQueryOption = wininet.NewProc("InternetQueryOptionW")
	internetSetOption   = wininet.NewProc("InternetSetOptionW")
	globalFree          = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

// The account's proxy flags: PROXY_TYPE_DIRECT, PROXY_TYPE_PROXY and PROXY_TYPE_AUTO_PROXY_URL.
const (
	proxyDirect = 1
	proxyFixed  = 2
	proxyPAC    = 4
)

// connOption is INTERNET_PER_CONN_OPTIONW: INTERNET_PER_CONN_FLAGS (1), _PROXY_SERVER (2), _PROXY_BYPASS (3)
// or _AUTOCONFIG_URL (4), with its number or string.
type connOption struct {
	option uint32
	value  uintptr
}

// lanOptions queries the LAN connection's options, or sets them as a proxy app does.
func lanOptions(t *testing.T, set bool, options []connOption) {
	list := struct { // INTERNET_PER_CONN_OPTION_LISTW
		size       uint32
		connection *uint16
		count      uint32
		failed     uint32
		options    *connOption
	}{count: uint32(len(options)), options: &options[0]}
	list.size = uint32(unsafe.Sizeof(list))
	const perConnection, settingsChanged, refresh = 75, 39, 37 // INTERNET_OPTION_*
	if set {
		if ok, _, err := internetSetOption.Call(0, perConnection, uintptr(unsafe.Pointer(&list)), uintptr(list.size)); ok == 0 {
			t.Fatal("setting the proxy settings:", err)
		}
		internetSetOption.Call(0, settingsChanged, 0, 0)
		internetSetOption.Call(0, refresh, 0, 0)
		return
	}
	size := list.size
	if ok, _, err := internetQueryOption.Call(0, perConnection, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&size))); ok == 0 {
		t.Fatal("reading the proxy settings:", err)
	}
}

// useProxySettings gives the account these proxy settings until the test ends.
func useProxySettings(t *testing.T, flags uint32, list, bypass, pacURL string) {
	saved := []connOption{{option: 1}, {option: 2}, {option: 3}, {option: 4}}
	lanOptions(t, false, saved)
	t.Cleanup(func() {
		lanOptions(t, true, saved)
		for _, o := range saved[1:] {
			if o.value != 0 {
				globalFree.Call(o.value)
			}
		}
	})
	var keep []*uint16
	str := func(s string) uintptr {
		if s == "" {
			return 0
		}
		p, err := windows.UTF16PtrFromString(s)
		if err != nil {
			t.Fatal(err)
		}
		keep = append(keep, p)
		return uintptr(unsafe.Pointer(p))
	}
	lanOptions(t, true, []connOption{{1, uintptr(flags)}, {2, str(list)}, {3, str(bypass)}, {4, str(pacURL)}})
	runtime.KeepAlive(keep)
}

// noProxyEnvironment clears om's own proxy variables until the test ends.
func noProxyEnvironment(t *testing.T) {
	t.Setenv("https_proxy", "")
	t.Setenv("no_proxy", "")
}

// acceptingProxy is a proxy's address that accepts connections until the test ends.
func acceptingProxy(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

// refusingProxy is a proxy's address that refuses connections.
func refusingProxy(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	return ln.Addr().String()
}

// pacScripts serves two PAC scripts: /one.pac answers proxy for every URL, and /several.pac proxy for
// github.com and other for the rest.
func pacScripts(t *testing.T, proxy, other string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		switch r.URL.Path {
		case "/one.pac":
			io.WriteString(w, `function FindProxyForURL(url, host) { return "PROXY `+proxy+`"; }`)
		case "/several.pac":
			io.WriteString(w, `function FindProxyForURL(url, host) { return host == "github.com" ? "PROXY `+proxy+`" : "`+other+`"; }`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func ownProxy(t *testing.T, target string) string {
	req, err := http.NewRequest("GET", target, nil)
	if err != nil {
		t.Fatal(err)
	}
	u, err := daemon.OwnProxy(req)
	if err != nil {
		t.Fatal(err)
	}
	if u == nil {
		return ""
	}
	return u.String()
}

const cloudTarget = "https://cloud.example/api/devices"

func TestOwnProxyTakesTheEnvironmentThenTheAccountsProxyThenItsPAC(t *testing.T) {
	proxy, other := acceptingProxy(t), acceptingProxy(t)
	pacs := pacScripts(t, proxy, "DIRECT")
	t.Run("https_proxy", func(t *testing.T) {
		useProxySettings(t, proxyDirect|proxyFixed, other, "", "")
		t.Setenv("https_proxy", "http://user:secret@"+proxy)
		t.Setenv("no_proxy", "skip.example")
		if got := ownProxy(t, cloudTarget); got != "http://user:secret@"+proxy {
			t.Fatalf("got %q", got)
		}
		if got := ownProxy(t, "https://skip.example/"); got != "" {
			t.Fatalf("no_proxy gave %q", got)
		}
	})
	t.Run("a fixed proxy with its bypass list", func(t *testing.T) {
		noProxyEnvironment(t)
		useProxySettings(t, proxyDirect|proxyFixed, proxy, "*.corp.example;<local>", "")
		if got := ownProxy(t, cloudTarget); got != "http://"+proxy {
			t.Fatalf("got %q", got)
		}
		if got := ownProxy(t, "https://git.corp.example/"); got != "" {
			t.Fatalf("a bypassed host gave %q", got)
		}
	})
	t.Run("a PAC", func(t *testing.T) {
		noProxyEnvironment(t)
		useProxySettings(t, proxyDirect|proxyPAC, "", "", pacs+"/several.pac")
		if got := ownProxy(t, "https://github.com/"); got != "http://"+proxy {
			t.Fatalf("got %q", got)
		}
		if got := ownProxy(t, cloudTarget); got != "" {
			t.Fatalf("DIRECT gave %q", got)
		}
	})
	t.Run("direct", func(t *testing.T) {
		noProxyEnvironment(t)
		useProxySettings(t, proxyDirect, "", "", "")
		if got := ownProxy(t, cloudTarget); got != "" {
			t.Fatalf("got %q", got)
		}
	})
}

func TestOwnProxyGoesDirectWhileTheProxyRefusesAndRetriesIt(t *testing.T) {
	saved := daemon.ProxyRetry
	daemon.ProxyRetry = time.Second
	t.Cleanup(func() { daemon.ProxyRetry = saved })
	noProxyEnvironment(t)
	addr := refusingProxy(t)
	useProxySettings(t, proxyDirect|proxyFixed, addr, "", "")
	if got := ownProxy(t, cloudTarget); got != "" {
		t.Fatalf("a refusing proxy gave %q", got)
	}
	if got := daemon.RefusingProxy(); got != addr {
		t.Fatalf("RefusingProxy() = %q, want %q", got, addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if got := ownProxy(t, cloudTarget); got != "" {
		t.Fatalf("om tried the proxy again at once: %q", got)
	}
	time.Sleep(daemon.ProxyRetry)
	if got := ownProxy(t, cloudTarget); got != "http://"+addr {
		t.Fatalf("om did not try the proxy again: %q", got)
	}
	if got := daemon.RefusingProxy(); got != "" {
		t.Fatalf("RefusingProxy() = %q once the proxy accepts", got)
	}
}

// A proxy that does not answer in 5 s counts as one that refuses, for as long.
func TestOwnProxyGoesDirectWhileTheProxyDoesNotAnswer(t *testing.T) {
	noProxyEnvironment(t)
	useProxySettings(t, proxyDirect|proxyFixed, "192.0.2.1:9", "", "") // TEST-NET-1, which nothing answers
	if got := ownProxy(t, cloudTarget); got != "" {
		t.Fatalf("a proxy that does not answer gave %q", got)
	}
	start := time.Now()
	if got := ownProxy(t, cloudTarget); got != "" || time.Since(start) > time.Second {
		t.Fatalf("the next request gave %q after %v", got, time.Since(start))
	}
}

func TestCloudClientSendsTheProxyItsUserAndPassword(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	auth := make(chan string, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if req, err := http.ReadRequest(bufio.NewReader(c)); err == nil && req.Method == "CONNECT" {
				auth <- req.Header.Get("Proxy-Authorization")
				io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
			}
			c.Close()
		}
	}()
	t.Setenv("https_proxy", "http://user:secret@"+ln.Addr().String())
	t.Setenv("no_proxy", "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", cloudTarget, nil)
	if res, err := daemon.CloudClient.Do(req); err == nil {
		res.Body.Close()
		t.Fatal("the proxy refused CONNECT but the request succeeded")
	} else if op, ok := errors.AsType[*net.OpError](err); !ok || op.Op != "proxyconnect" {
		t.Fatalf("CONNECT refusal lost its proxy cause: %v", err)
	}
	select {
	case got := <-auth:
		if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:secret")); got != want {
			t.Fatalf("Proxy-Authorization = %q, want %q", got, want)
		}
	default:
		t.Fatal("the Cloud client did not ask the proxy to connect")
	}
}

func TestSessionProxy(t *testing.T) {
	proxy, other, closed := acceptingProxy(t), acceptingProxy(t), refusingProxy(t)
	pacs := pacScripts(t, proxy, "PROXY "+other)
	base := []string{`=C:=C:\`, `Path=C:\Windows\system32`, `USERPROFILE=C:\Users\a`}
	local := "no_proxy=localhost,127.0.0.1,::1"
	for _, c := range []struct {
		name                  string
		flags                 uint32
		list, bypass, pacPath string
		env, add              []string
		notice                string
	}{
		{"a fixed proxy with its bypass list", proxyDirect | proxyFixed, proxy, "*.corp.example; 192.168.*;10.*.*.*;127.0.0.*;192.168.1*;intranet;<local>", "", base,
			[]string{"http_proxy=http://" + proxy, "https_proxy=http://" + proxy,
				"no_proxy=.corp.example,192.168.0.0/16,10.0.0.0/8,127.0.0.0/24,192.168.1*,intranet,localhost,127.0.0.1,::1"}, ""},
		{"a proxy for each scheme", proxyDirect | proxyFixed, "http=" + proxy + ";https=" + other + ";socks=" + closed, "", "", base,
			[]string{"http_proxy=http://" + proxy, "https_proxy=http://" + other, local}, ""},
		{"the account's own variables", proxyDirect | proxyFixed, proxy, "", "", append(slices.Clone(base), "HTTPS_PROXY=http://mine.example:8080"), nil, ""},
		{"a PAC with one answer", proxyDirect | proxyPAC, "", "", "/one.pac", base,
			[]string{"http_proxy=http://" + proxy, "https_proxy=http://" + proxy, local}, ""},
		{"a PAC with several", proxyDirect | proxyPAC, "", "", "/several.pac", base, nil,
			"Open Machine: your proxy setup script picks different proxies for GitHub, npm, PyPI and Hugging Face, so this session has no proxy variables; set them yourself if needed.\r\n"},
		{"a refusing proxy", proxyDirect | proxyFixed, closed, "", "", base,
			[]string{"http_proxy=http://" + closed, "https_proxy=http://" + closed, local},
			"Open Machine: your proxy " + closed + " refuses connections. Start your proxy app, or commands that use it will fail.\r\n"},
		{"no proxy", proxyDirect, "", "", "", base, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			pacURL := ""
			if c.pacPath != "" {
				pacURL = pacs + c.pacPath
			}
			useProxySettings(t, c.flags, c.list, c.bypass, pacURL)
			add, notice := daemon.SessionProxy(c.env)
			if !slices.Equal(add, c.add) || notice != c.notice {
				t.Fatalf("SessionProxy() = %q, %q; want %q, %q", add, notice, c.add, c.notice)
			}
		})
	}
}
