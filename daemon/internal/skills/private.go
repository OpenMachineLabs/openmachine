package skills

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A private is how the daemon fetches what the account asks of it, for nobody who watches:
// https only, with the person's and the system's Git configuration unread, no credential,
// no SSH agent and no proxy of the system's, and each connection, a redirect's too, made
// only to an address checked public as it is made, so nothing it fetches opens a window,
// uses the person's credentials or reaches an address that is not public.
type private struct {
	home    string                                  // an empty folder of its own, for HOME and XDG_CONFIG_HOME
	public  func(netip.Addr) bool                   // whether an address is one a link may name
	resolve func(host string) ([]netip.Addr, error) // a host's addresses
	proxy   net.Listener                            // Git's way out: each connection it asks for is dialed
	mu      sync.Mutex
	failed  error // the first connection the proxy could not make for the Git command running
}

// The refusals only the daemon's own fetches meet.
var (
	notPublic     = &refusal{code: "not_public", text: "This link's address is not public."}
	fileUnread    = &refusal{code: "file_unreadable", text: "This file is not a SKILL.md or an archive."}
	notHTTPS      = &refusal{code: "not_https", text: "Only https links are fetched."}
	tooManySkills = &refusal{code: "too_many_skills", text: "This holds more skills than one import takes."}
	oldGit        = &refusal{code: "old_git", text: "Git on this machine is older than 2.29."}
)

// The addresses no link may name though they are unicast: shared, reserved and documentation
// ranges, and the IPv6 ranges that are not the Internet's.
var refusedNets = func() []netip.Prefix {
	var nets []netip.Prefix
	for _, cidr := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "3fff::/20"} {
		nets = append(nets, netip.MustParsePrefix(cidr))
	}
	return nets
}()

var (
	// A proxy in fake-IP or TUN mode, such as Surge or Clash, resolves every name into this range
	// and maps each address back to its name.
	fakeIP = netip.MustParsePrefix("198.18.0.0/15")
	nat64  = netip.MustParsePrefix("64:ff9b::/96")
	sixTo  = netip.MustParsePrefix("2002::/16")
	world  = netip.MustParsePrefix("2000::/3")
)

// publicAddress reports whether a is an address of the Internet: global unicast, after an
// IPv4-mapped form is unmapped; never loopback, unspecified, private, link-local, shared,
// unique local, multicast or reserved, nor an IPv6 form that embeds such an IPv4 address.
func publicAddress(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified() || a.IsMulticast() {
		return false
	}
	if slices.ContainsFunc(refusedNets, func(n netip.Prefix) bool { return n.Contains(a) }) {
		return false
	}
	if a.Is4() {
		return true
	}
	raw := a.As16()
	switch {
	case nat64.Contains(a):
		return publicAddress(netip.AddrFrom4([4]byte(raw[12:16])))
	case sixTo.Contains(a):
		return publicAddress(netip.AddrFrom4([4]byte(raw[2:6])))
	}
	return world.Contains(a)
}

// The ends of names that are not the Internet's.
var internalEnds = []string{".local", ".localhost", ".internal", ".lan", ".home.arpa"}

// dial connects to address, a host and port, at the first of the host's addresses that is
// public and answers, within 15 seconds. Each connection is checked as it is made, a
// redirect's too. A proxy's fake address counts as public when a name resolved to it that
// the proxy can look up on the Internet: one with a dot, that ends neither as an internal
// name nor in a number, as an address does.
func (p *private) dial(ctx context.Context, _, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var addresses []netip.Addr
	literal, err := netip.ParseAddr(host)
	if err == nil {
		addresses = []netip.Addr{literal}
	} else if addresses, err = p.resolve(host); err != nil || len(addresses) == 0 {
		return nil, errors.New("its host has no address")
	}
	name := strings.TrimRight(strings.ToLower(host), ".")
	last := name[strings.LastIndex(name, ".")+1:]
	proxied := !literal.IsValid() && strings.Contains(name, ".") && (last[0] < '0' || last[0] > '9') &&
		!slices.ContainsFunc(internalEnds, func(end string) bool { return strings.HasSuffix("."+name, end) })
	err = notPublic
	for _, a := range addresses {
		if a = a.Unmap(); p.public(a) || proxied && fakeIP.Contains(a) {
			conn, failed := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(a.String(), port))
			if failed == nil {
				return conn, nil
			}
			err = failed
		}
	}
	return nil, err
}

// serve is Git's proxy, on this machine's loopback only: it answers each CONNECT by dial, so
// Git's connections reach no address the daemon's own would not, and TLS stays Git's.
func (p *private) serve() {
	defer p.proxy.Close()
	for {
		conn, err := p.proxy.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			in := bufio.NewReader(conn)
			r, err := http.ReadRequest(in)
			if err != nil || r.Method != http.MethodConnect {
				io.WriteString(conn, "HTTP/1.1 405 Method Not Allowed\r\n\r\n")
				return
			}
			out, err := p.dial(context.Background(), "tcp", r.URL.Host)
			if err != nil {
				p.mu.Lock()
				if p.failed == nil {
					p.failed = err
				}
				p.mu.Unlock()
				io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
				return
			}
			defer out.Close()
			// A tunnel lasts no longer than the Git command that asked for it may.
			conn.SetDeadline(time.Now().Add(gitTime))
			out.SetDeadline(time.Now().Add(gitTime))
			io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
			go func() {
				io.Copy(out, in)
				out.Close()
			}()
			io.Copy(conn, out)
		}()
	}
}

// failure returns, and forgets, the first connection the proxy could not make since it was
// last asked.
func (p *private) failure() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	failed := p.failed
	p.failed = nil
	return failed
}

// private returns c as the daemon fetches: the same store, with nothing of the person's.
func (c *command) privately(m Machine) (*command, func(), error) {
	home, err := os.MkdirTemp("", "om-skills-home-")
	if err != nil {
		return nil, nil, err
	}
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.RemoveAll(home)
		return nil, nil, err
	}
	p := &private{home: home, public: m.Public, resolve: m.Resolve, proxy: proxy}
	if p.public == nil {
		p.public = publicAddress
	}
	if p.resolve == nil {
		p.resolve = func(host string) ([]netip.Addr, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	go p.serve()
	own := *c
	own.private, own.ssh, own.after = p, "", nil
	return &own, func() { proxy.Close(); os.RemoveAll(home) }, nil
}

// arguments are what every Git command of the daemon's starts with.
func (p *private) arguments() []string {
	return []string{"-c", "core.hooksPath=/dev/null", "-c", "core.askPass=", "-c", "credential.helper=", "-c", "http.proxy=http://" + p.proxy.Addr().String()}
}

// environment is the daemon's Git's: this process's without a proxy, an SSH agent, anything
// that asks, or any Git variable but where the trusted certificates are, so none names a
// configuration, a repository, a program or a client certificate, or turns TLS checks off;
// with https the only protocol, no configuration of the person's or the system's, an empty
// home, and no repository found above the folder Git runs in.
func (p *private) environment() []string {
	dropped := []string{"http_proxy", "https_proxy", "all_proxy", "no_proxy", "ssh_auth_sock", "ssh_askpass", "home", "xdg_config_home"}
	env := slices.DeleteFunc(os.Environ(), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return slices.Contains(dropped, strings.ToLower(name)) ||
			strings.HasPrefix(strings.ToUpper(name), "GIT_") && name != "GIT_SSL_CAINFO" && name != "GIT_SSL_CAPATH"
	})
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CEILING_DIRECTORIES="+filepath.Dir(p.home), "HOME="+p.home, "XDG_CONFIG_HOME="+p.home, "LC_ALL=C")
}

var gitVersion = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

// gitFine reports whether the daemon can use this machine's Git: it is installed, and 2.29
// or later, the first to fetch the files it names in one fetch.
func gitFine(sys System) bool {
	if sys.XcodeSelect != "" && exec.Command(sys.XcodeSelect, "-p").Run() != nil {
		// Without the developer tools macOS answers /usr/bin/git with a window that offers to install them.
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sys.Git, "version")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	m := gitVersion.FindSubmatch(out)
	if err != nil || m == nil {
		return false
	}
	major, _ := strconv.Atoi(string(m[1]))
	minor, _ := strconv.Atoi(string(m[2]))
	return major > 2 || major == 2 && minor >= 29
}

// transport is how the daemon downloads a link: through no proxy, each connection by dial,
// with base's trusted certificates.
func (p *private) transport(base http.RoundTripper) *http.Transport {
	transport := &http.Transport{Proxy: nil, DialContext: p.dial, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true}
	if given, ok := base.(*http.Transport); ok && given.TLSClientConfig != nil {
		transport.TLSClientConfig = given.TLSClientConfig.Clone()
	}
	return transport
}

// remote reads a link the account asks this machine to check: one of the https link forms
// or owner/repo. A path, file:, git@ or ssh:// is refused.
func remote(given string) (*request, error) {
	given = bare(strings.TrimSpace(given))
	lower := strings.ToLower(given)
	switch {
	case given == "", scpForm.MatchString(given), strings.HasPrefix(lower, "file:"), strings.HasPrefix(given, "/"), strings.HasPrefix(given, "./"),
		strings.HasPrefix(given, "../"), strings.HasPrefix(given, "~"), strings.Contains(given, "://") && !strings.HasPrefix(lower, "https://"):
		return nil, notHTTPS
	}
	return link(given)
}

// head is the commit a repository's ref names now, its HEAD's when ref is "": one
// ls-remote, of the daemon's Git.
func (c *command) head(repository, ref string) (string, error) {
	if !gitFine(c.sys) {
		return "", oldGit
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitTime)
	defer cancel()
	args := []string{"ls-remote", "--", repository, "HEAD"}
	if ref != "" {
		args = []string{"ls-remote", "--", repository, ref, ref + "^{}"}
	}
	out, err := c.git(ctx, c.private.home, nil, args...)
	if err != nil {
		return "", err
	}
	found := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if id, name, ok := strings.Cut(line, "\t"); ok {
			found[name] = id
		}
	}
	// A tag names the commit it points at; a branch comes before a tag of its name.
	names := []string{"HEAD"}
	if ref != "" {
		names = []string{ref + "^{}", ref, "refs/heads/" + ref, "refs/tags/" + ref + "^{}", "refs/tags/" + ref}
	}
	for _, name := range names {
		if id := found[name]; id != "" {
			return id, nil
		}
	}
	return "", noRef(ref, repository)
}
