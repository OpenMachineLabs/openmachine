package skills

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A private is how the daemon fetches what the account asks of it, for nobody who watches:
// https only, with the person's and the system's Git configuration unread, no credential,
// no SSH agent, no proxy, no redirect, and an address checked public first and pinned, so
// nothing it fetches opens a window, uses the person's credentials or follows a rewrite to
// another host.
type private struct {
	home    string                                  // an empty folder of its own, for HOME and XDG_CONFIG_HOME
	public  func(netip.Addr) bool                   // whether an address is one a link may name
	resolve func(host string) ([]netip.Addr, error) // a host's addresses
	pins    []string                                // host:port:address, each checked public
}

// The refusals only the daemon's own fetches meet.
var (
	notPublic     = &refusal{code: "not_public", text: "This link's address is not public."}
	redirected    = &refusal{code: "redirect", text: "This link redirects to another."}
	fileUnread    = &refusal{code: "file_unreadable", text: "This file is not a SKILL.md or an archive."}
	notHTTPS      = &refusal{code: "not_https", text: "Only https links are fetched."}
	tooManySkills = &refusal{code: "too_many_skills", text: "This holds more skills than one import takes."}
	oldGit        = &refusal{code: "old_git", text: "Git on this machine is older than 2.37."}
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
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
	sixTo = netip.MustParsePrefix("2002::/16")
	world = netip.MustParsePrefix("2000::/3")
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

// pin resolves the host a link names, checks its address is public and returns
// host:port:address, as Git and a download are then held to.
func (p *private) pin(link string) (string, *refusal) {
	u, err := url.Parse(link)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" {
		return "", notHTTPS
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "443"
	}
	var addresses []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{literal}
	} else if addresses, err = p.resolve(host); err != nil || len(addresses) == 0 {
		return "", linkUnreadable(link, "its host has no address")
	}
	for _, a := range addresses {
		if a = a.Unmap(); p.public(a) {
			return host + ":" + port + ":" + a.String(), nil
		}
	}
	return "", notPublic
}

// private returns c as the daemon fetches: the same store, with nothing of the person's.
func (c *command) privately(m Machine) (*command, func(), error) {
	home, err := os.MkdirTemp("", "om-skills-home-")
	if err != nil {
		return nil, nil, err
	}
	p := &private{home: home, public: m.Public, resolve: m.Resolve}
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
	own := *c
	own.private, own.ssh, own.after = p, "", nil
	return &own, func() { os.RemoveAll(home) }, nil
}

// arguments are what every Git command of the daemon's starts with.
func (p *private) arguments() []string {
	args := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.askPass=", "-c", "credential.helper=", "-c", "http.proxy=", "-c", "http.followRedirects=false"}
	for _, pin := range p.pins {
		args = append(args, "-c", "http.curloptResolve="+pin)
	}
	return args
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

// gitFine reports whether the daemon can use this machine's Git: it is installed, and 2.37
// or later, since an older one ignores GIT_CONFIG_GLOBAL or http.curloptResolve without a word.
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
	return major > 2 || major == 2 && minor >= 37
}

// client is how the daemon downloads a link: from the address pinned for it, through no
// proxy, following no redirect.
func (p *private) client(base http.RoundTripper, pin string) *http.Client {
	parts := strings.SplitN(pin, ":", 3)
	transport := &http.Transport{Proxy: nil, TLSHandshakeTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(parts[2], parts[1]))
		}}
	if given, ok := base.(*http.Transport); ok && given.TLSClientConfig != nil {
		transport.TLSClientConfig = given.TLSClientConfig.Clone()
	}
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return redirected }}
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
	pin, refused := c.private.pin(repository)
	if refused != nil {
		return "", refused
	}
	c.private.pins = []string{pin}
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
