package daemon

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Service is one program listening on this machine, as renewals report it,
// with the ids of its models when it is a model server that lists any.
type Service struct {
	Port   int      `json:"port"`
	Name   string   `json:"name"`
	Web    bool     `json:"web"`
	Models []string `json:"models,omitempty"`
}

// Listener is a TCP socket the OS lists in LISTEN state, with the process
// holding it: PID 0 and no name when that is unreadable.
type Listener struct {
	Addr netip.AddrPort
	PID  int
	Name string
	Exe  string // its executable, read on macOS only
}

const (
	discoverEvery = 10 * time.Second
	maxServices   = 64
	maxProbes     = 8 // a pass; the rest wait for the next
	maxNameRunes  = 40
	maxIDRunes    = 128
	maxModels     = 200      // a machine
	maxModelBytes = 32 << 10 // of their JSON, so a renewal fits its frame whatever a program answers
)

// local is the addresses that localhost reaches a socket bound to.
var local = []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1"), netip.IPv4Unspecified(),
	netip.IPv6Unspecified(), netip.MustParseAddr("::ffff:127.0.0.1")}

// Listed returns the listeners a pass lists, one per port by its lowest PID,
// the lowest 64 ports: those bound where localhost reaches them, other than
// om's own, Apple's programs, ports below 1024 but 80 and 443, and the OS's
// ephemeral range from first to last, where editors' and kernels' random
// ports live.
func Listed(ls []Listener, first, last int) []Listener {
	byPort := map[uint16]Listener{}
	for _, l := range ls {
		p := l.Addr.Port()
		if !slices.Contains(local, l.Addr.Addr()) || l.PID == os.Getpid() || apple(l.Exe) ||
			p < 1024 && p != 80 && p != 443 || int(p) >= first && int(p) <= last {
			continue
		}
		// A known process ranks before an unknown one, PID 0.
		if held, ok := byPort[p]; !ok || held.PID == 0 || l.PID != 0 && l.PID < held.PID {
			byPort[p] = l
		}
	}
	listed := slices.SortedFunc(maps.Values(byPort), func(a, b Listener) int { return int(a.Addr.Port()) - int(b.Addr.Port()) })
	return listed[:min(len(listed), maxServices)]
}

// apple reports whether exe is one of Apple's programs, which macOS keeps
// under these directories.
func apple(exe string) bool {
	for _, dir := range []string{"/System/", "/usr/", "/bin/", "/sbin/", "/Library/Apple/"} {
		if strings.HasPrefix(exe, dir) && !strings.HasPrefix(exe, "/usr/local/") {
			return true
		}
	}
	return false
}

// Socket is a TCP socket of Linux's /proc/net/tcp or tcp6: its address and
// the user that owns it.
type Socket struct {
	Addr netip.AddrPort
	UID  uint32
}

// ProcNet reads the sockets in LISTEN state from Linux's /proc/net/tcp or
// tcp6, by inode.
func ProcNet(b []byte) map[string]Socket {
	sockets := map[string]Socket{}
	for _, line := range strings.Split(string(b), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 10 || f[3] != "0A" {
			continue
		}
		addr, ok := procAddr(f[1])
		if uid, err := strconv.ParseUint(f[7], 10, 32); ok && err == nil {
			sockets[f[9]] = Socket{addr, uint32(uid)}
		}
	}
	return sockets
}

// Owners names users by their processes in proc, Linux's /proc, which any
// user reads: a user is named by the name (comm) of every process it is the
// effective user of (status), when they all have the same one.
func Owners(proc fs.FS) map[uint32]string {
	names := map[uint32]string{}
	pids, _ := fs.ReadDir(proc, ".")
	for _, p := range pids {
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		status, _ := fs.ReadFile(proc, p.Name()+"/status")
		_, ids, _ := strings.Cut(string(status), "\nUid:") // real, effective, saved and file system
		f := strings.Fields(ids)
		if len(f) < 2 {
			continue // gone
		}
		uid, err := strconv.ParseUint(f[1], 10, 32)
		if err != nil {
			continue
		}
		comm, err := fs.ReadFile(proc, p.Name()+"/comm")
		name := strings.TrimSuffix(string(comm), "\n")
		if held, ok := names[uint32(uid)]; err != nil || ok && held != name {
			name = "" // unnamed
		}
		names[uint32(uid)] = name
	}
	maps.DeleteFunc(names, func(_ uint32, name string) bool { return name == "" })
	return names
}

// procAddr reads an address of /proc/net/tcp or tcp6: 32-bit words in the
// kernel's byte order, then the port.
func procAddr(s string) (netip.AddrPort, bool) {
	host, port, _ := strings.Cut(s, ":")
	raw, err := hex.DecodeString(host)
	p, perr := strconv.ParseUint(port, 16, 16)
	if err != nil || perr != nil || len(raw) != 4 && len(raw) != 16 {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(raw[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	addr, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(addr, uint16(p)), true
}

// Lsof reads `lsof -F pcn`'s output: a p line starts each process, c names
// it and n is each socket's address, * for any.
func Lsof(b []byte) []Listener {
	var ls []Listener
	var pid int
	var name string
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" {
			continue
		}
		switch v := line[1:]; line[0] {
		case 'p':
			pid, _ = strconv.Atoi(v)
			name = ""
		case 'c':
			name = v
		case 'n':
			i := strings.LastIndexByte(v, ':')
			p, err := strconv.ParseUint(v[i+1:], 10, 16)
			host := strings.Trim(v[:max(i, 0)], "[]")
			addr, aerr := netip.ParseAddr(host)
			if host == "*" {
				addr, aerr = netip.IPv4Unspecified(), nil
			}
			if i > 0 && err == nil && aerr == nil {
				ls = append(ls, Listener{Addr: netip.AddrPortFrom(addr, uint16(p)), PID: pid, Name: name})
			}
		}
	}
	return ls
}

// Discovery remembers each port and process it probed, so each is probed
// once, or up to 3 times in a row of passes while it answers late or with a
// 5xx, and reads each model server's list again every pass, as it asks one
// that is not ready yet.
type Discovery struct {
	known map[[2]int]probed
}

// probed is a probe's service, with every model id its server lists (nil for
// no model server), its page's title, the probes left after it, 0 once
// settled, and whether its models are still to come.
type probed struct {
	Service
	title string
	left  int
	open  bool // no answer yet says whether it is a model server
}

// ask reads the models of p at l while it is a model server, keeping its
// last list when that fails, or has not said yet whether it is one.
func (p *probed) ask(l Listener) {
	if !p.open && p.Models == nil {
		return
	}
	models, again := readModels(l.Addr, p.open)
	if p.open = p.open && again; models != nil {
		p.Models, p.open = models, false
	}
}

// Pass returns the services of ls, in its order, probing at most 8 new or
// unsettled ports and processes at once; the others wait for the next pass.
// Beside them it asks each model server it knows, and each program whose
// models are still to come, again. Of the models it returns the first 200
// whose JSON fits 32 KiB, each id once.
func (d *Discovery) Pass(ls []Listener) []Service {
	known := map[[2]int]probed{}
	var probing, reading []Listener
	for _, l := range ls {
		key := [2]int{int(l.Addr.Port()), l.PID}
		if p, ok := d.known[key]; ok && (p.left == 0 || len(probing) == maxProbes) {
			if known[key] = p; p.Models != nil || p.open {
				reading = append(reading, l)
			}
		} else if len(probing) < maxProbes {
			probing = append(probing, l)
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, l := range probing {
		wg.Go(func() {
			key := [2]int{int(l.Addr.Port()), l.PID}
			p, ok := d.known[key]
			if !ok {
				p = probed{left: 3, open: true}
			}
			web, title, again := Probe(l.Addr)
			if p.left--; !again {
				p.left = 0
			}
			p.ask(l)
			p.title, p.Service = Clean(title), Service{key[0], "", web, p.Models}
			mu.Lock()
			known[key] = p
			mu.Unlock()
		})
	}
	for _, l := range reading {
		wg.Go(func() {
			key := [2]int{int(l.Addr.Port()), l.PID}
			p := d.known[key]
			p.ask(l)
			mu.Lock()
			known[key] = p
			mu.Unlock()
		})
	}
	wg.Wait()
	d.known = known
	list := []Service{}
	listed, size, full := map[string]bool{}, len("[]"), false
	for _, l := range ls {
		p, ok := known[[2]int{int(l.Addr.Port()), l.PID}]
		if !ok {
			continue
		}
		// A page is named by its title; anything else by its process's name as this pass reads it, which for a
		// process that can't be read is its owner's and changes with them.
		s := p.Service
		if s.Name = p.title; s.Name == "" {
			s.Name = Clean(l.Name)
		}
		if s.Models != nil {
			s.Models = []string{}
		}
		for _, id := range p.Models {
			if full || listed[id] {
				continue
			}
			b, _ := json.Marshal(id)
			if full = len(listed) == maxModels || size+len(b) > maxModelBytes; !full {
				listed[id], size = true, size+len(b)+1
				s.Models = append(s.Models, id)
			}
		}
		list = append(list, s)
	}
	return list
}

// readModels reads the model ids of the model server at addr, which answers
// GET /v1/models with 200 and {"object":"list","data":[{"id":…},…]}. It asks
// without a Host line, and once more with one after a 403, which llama.cpp
// gives without it once its tools are on. It returns nil for any other
// answer, and whether that one is still to come: late, a 5xx, or shut. An id
// is kept without control and format characters, unless it is then empty or
// longer than 128 code points.
func readModels(addr netip.AddrPort, first bool) (ids []string, again bool) {
	to, port := loopbacks(addr), int(addr.Port())
	status, body, _ := get(to, port, "/v1/models", "", first, true)
	if status == http.StatusForbidden {
		status, body, _ = get(to, port, "/v1/models", "localhost:"+strconv.Itoa(port), false, true)
	}
	if status != http.StatusOK {
		return nil, status == late || status == shut || status/100 == 5
	}
	// A list without data is empty: older Ollama releases answer "data":null with no model pulled.
	var list struct {
		Object string
		Data   []struct{ ID any }
	}
	if json.Unmarshal(body, &list) != nil || list.Object != "list" {
		return nil, false
	}
	ids = []string{}
	for _, m := range list.Data {
		raw, ok := m.ID.(string)
		if !ok {
			return nil, false
		}
		id := strings.Map(func(r rune) rune {
			if unicode.In(r, unicode.Cc, unicode.Cf) {
				return -1
			}
			return r
		}, raw)
		if n := utf8.RuneCountInString(id); n >= 1 && n <= maxIDRunes {
			ids = append(ids, id)
		}
	}
	return ids, false
}

var titleTag = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title`)

// Probe tells a web page from another program listening at addr. A program
// that speaks first is not one. Otherwise it sends
// GET / without a Host line, which Redis closes on, and once more with one
// after a 403, which Vite 5 and 6 and webpack-dev-server give without it. 3xx,
// or HTML with 2xx, 401 or 403, is a page; a page's title comes from a 2xx
// answer, after at most 2 redirects to this port's address. again reports
// an answer late or with a 5xx, also a redirect's, as from a program
// still starting. It dials
// the loopback addresses that reach addr, never a name, which a resolver
// could send elsewhere: both for any address, as a dual-stack socket may be
// reachable on either.
func Probe(addr netip.AddrPort) (web bool, title string, again bool) {
	to, port := loopbacks(addr), int(addr.Port())
	target, host := &url.URL{Path: "/"}, ""
	status, page, location := get(to, port, "/", host, true, false)
	if status == http.StatusForbidden {
		host = "localhost:" + strconv.Itoa(port)
		status, page, location = get(to, port, "/", host, false, false)
	}
	switch {
	case status == late || status/100 == 5:
		return false, "", true
	case status/100 != 3 && (page == nil || status/100 != 2 && status != http.StatusUnauthorized && status != http.StatusForbidden):
		return false, "", false // a program is named by its process
	}
	for redirects := 0; status/100 == 3; redirects++ {
		next, err := target.Parse(location)
		if redirects == 2 || err != nil || location == "" || !here(next, port) { // a redirect without a Location is not followed
			return true, "", false
		}
		target = next
		status, page, location = get(to, port, target.RequestURI(), host, false, false)
	}
	if status == late || status/100 == 5 {
		return true, "", true // a redirect's page still building
	}
	if status/100 != 2 {
		return true, "", false // as behind a sign-in: named by its process
	}
	return true, string(page), false
}

// loopbacks returns the loopback addresses that reach a socket bound to addr.
func loopbacks(addr netip.AddrPort) []netip.Addr {
	v4, v6 := netip.AddrFrom4([4]byte{127, 0, 0, 1}), netip.IPv6Loopback()
	switch ip := addr.Addr().Unmap(); ip {
	case netip.IPv4Unspecified():
		return []netip.Addr{v4, v6}
	case netip.IPv6Unspecified():
		return []netip.Addr{v6, v4}
	default:
		return []netip.Addr{ip}
	}
}

// dial connects to port at the first of to that answers within the time: the
// addresses loopbacks gave for a program, and so that program, where a name
// may lead to another one at the same port.
func dial(to []netip.Addr, port int, within time.Duration) (conn net.Conn, err error) {
	err = errors.New("no address")
	for deadline := time.Now().Add(within); err != nil && len(to) > 0 && time.Now().Before(deadline); to = to[1:] {
		conn, err = net.DialTimeout("tcp", netip.AddrPortFrom(to[0], uint16(port)).String(), time.Until(deadline))
	}
	return conn, err
}

// here reports whether u is at port's address: a path, or http at
// localhost, 127.0.0.1 or [::1] with that port, or none for port 80.
func here(u *url.URL, port int) bool {
	if u.Scheme == "" && u.Host == "" {
		return true
	}
	host := strings.ToLower(u.Host)
	for _, h := range []string{"localhost", "127.0.0.1", "[::1]"} {
		if u.Scheme == "http" && u.User == nil && (host == h+":"+strconv.Itoa(port) || port == 80 && host == h) {
			return true
		}
	}
	return false
}

// get's statuses for no answer within its 2 s, and for a port that closed
// before it was asked: Docker's, until the server in its container listens.
const late, shut = -1, -2

// get requests path from port at the first address of to that connects
// within a second, with host as its Host line unless empty: its status, late,
// shut or 0 for none, the title of an HTML page (nil for another answer; empty
// without a title) and its Location. The first request of a probe waits for
// a program that speaks first, which is no page: status 0. With asJSON it asks
// for JSON and returns the body, up to 1 MiB, in place of a title.
func get(to []netip.Addr, port int, path, host string, first, asJSON bool) (status int, page []byte, location string) {
	conn, err := dial(to, port, time.Second)
	if err != nil {
		return 0, nil, ""
	}
	defer conn.Close()
	if first {
		conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if n, err := conn.Read(make([]byte, 1)); n > 0 {
			return 0, nil, ""
		} else if !errors.Is(err, os.ErrDeadlineExceeded) {
			return shut, nil, ""
		}
	}
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if host != "" {
		host = "Host: " + host + "\r\n"
	}
	accept, limit := "text/html", int64(64<<10)
	if asJSON {
		accept, limit = "application/json", 1<<20
	}
	if _, err := io.WriteString(conn, "GET "+path+" HTTP/1.0\r\n"+host+"Accept: "+accept+"\r\nUser-Agent: OpenMachine\r\n\r\n"); err != nil {
		return 0, nil, ""
	}
	r := bufio.NewReader(io.LimitReader(conn, limit))
	res, err := http.ReadResponse(r, nil)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return late, nil, ""
	} else if err != nil {
		return 0, nil, ""
	}
	defer res.Body.Close()
	media, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	if !asJSON && !strings.EqualFold(strings.TrimSpace(media), "text/html") {
		return res.StatusCode, nil, res.Header.Get("Location")
	}
	body, err := io.ReadAll(res.Body) // what arrived within the limits
	if asJSON && errors.Is(err, os.ErrDeadlineExceeded) {
		return late, nil, "" // half a list is none yet
	} else if asJSON {
		return res.StatusCode, body, ""
	}
	page = []byte{}
	if m := titleTag.FindSubmatch(body); m != nil {
		page = []byte(html.UnescapeString(string(m[1])))
	}
	return res.StatusCode, page, res.Header.Get("Location")
}

// Clean makes a name from a machine's program safe to show: white space
// collapsed, control and format characters removed, the ends trimmed and at
// most 40 code points kept.
func Clean(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = true
		case unicode.In(r, unicode.Cc, unicode.Cf):
		default:
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		}
	}
	runes := []rune(b.String())
	return strings.TrimSpace(string(runes[:min(len(runes), maxNameRunes)]))
}

// discover reports this machine's services to Cloud: a pass at once and then
// every 10 seconds. A pass whose list the OS does not give is skipped, and
// logged once until it fails otherwise.
func (d *daemon) discover(ctx context.Context) {
	var found Discovery
	var failed string
	for {
		ls, first, last, err := listening(ctx)
		if err != nil && err.Error() != failed {
			log.Printf("native: listing listening programs: %v", err)
		} else if err == nil {
			d.authority.Services(found.Pass(Listed(ls, first, last)))
		}
		if failed = ""; err != nil {
			failed = err.Error()
		}
		if sleep(ctx, discoverEvery); ctx.Err() != nil {
			return
		}
	}
}
