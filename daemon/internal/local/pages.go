// Package local serves local pages, the daemon socket and OpenSSH configuration.
package local

import (
	"context"
	"errors"
	"log"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
)

// Opener is the daemon side of a Local: this computer's lease, its view of
// the account's machines and the OM SSH streams out of it.
type Opener interface {
	// Lease returns the lease new work starts under, once this computer has
	// joined the private network, or why it is not ready.
	Lease() (*access.Lease, error)
	// Devices returns the machines of the last lease's view.
	Devices() []access.ViewDevice
	// Approval returns the last lease's approval, if any.
	Approval() *access.Approval
	// Dial opens an OM SSH stream to the machine alias names, for a page, that
	// going offline closes. ErrUnreachable reports a machine that is offline.
	Dial(alias string) (net.Conn, error)
	// Key returns the 32-byte key the cookies of confirmed pages are made with.
	Key() ([]byte, error)
	// Pages returns the pages given a port on this computer, the one opened
	// last first, as SavePages last kept them.
	Pages() ([]Page, error)
	SavePages([]Page) error
}

// Page is a machine's web page with its port on this computer.
type Page struct {
	Page string `json:"page"` // alias:port
	Port int    `json:"port"`
}

const (
	pagePorts   = 299 // the ports after the entry's that pages get, as many as the state file holds
	pageStreams = 30  // of one page's connection at once; the target allows 32
	pageIdle    = 5 * time.Minute
)

// Local is this computer's entry to the web pages on the machines it reaches.
// http://localhost:<entry>/<alias>/<port> gives the page a port of its own on
// this computer and sends the browser there:
// http://127.0.0.1:<that port>/ is localhost:<port> on that machine, through
// one OM SSH connection for each page, once the person has confirmed the page
// in this browser. Of the names that reach this computer, only localhost and
// its addresses are ones no browser sends to a system proxy, so pages differ
// by port; 127.0.0.1 keeps their cookies apart from this computer's own
// programs at localhost.
type Local struct {
	o           Opener
	device      string         // this computer's
	entry       string         // the entry's port
	first, last int            // the ports pages get
	path        *regexp.Regexp // an entry's path: a page's alias and port
	transport   *http.Transport

	mu      sync.Mutex
	pages   map[string]*pageConn // by alias:port
	table   []Page               // nil until read; the one opened last first
	serving context.Context      // set while Serve runs
	server  *http.Server
	bound   map[int][]net.Listener          // the pages' listeners, by port
	set     map[onMachine]map[string]string // the cookies each page set for its script, by page and machine, name and value, while om runs
}

// onMachine is a page on the machine of a device.
type onMachine struct{ page, device string }

// hostOf returns the host alias names in lease, if any. One without a device
// is none, so nothing is confirmed for it.
func hostOf(lease *access.Lease, alias string) *access.Host {
	if i := slices.IndexFunc(lease.Hosts, func(h access.Host) bool { return slices.Contains(h.Aliases, alias) }); i >= 0 && lease.Hosts[i].DeviceID != "" {
		return &lease.Hosts[i]
	}
	return nil
}

// New returns the entry of the device deviceID, which listens on port.
func New(o Opener, deviceID, port string) *Local {
	n, _ := strconv.Atoi(port)
	l := &Local{o: o, device: deviceID, entry: port, first: n + 1, last: n + pagePorts, pages: map[string]*pageConn{}, bound: map[int][]net.Listener{}, set: map[onMachine]map[string]string{},
		path: regexp.MustCompile(`^/(` + label + `(?:\.` + label + `)?)/([1-9][0-9]{0,4})/?$`)}
	// Each stream is one direct-tcpip channel. The page's alias and port, after
	// the device its request was confirmed for, stand in for an address, so no
	// stream kept for one machine carries a request for another. The transport
	// bounds the dials that wait; stream counts the streams, as the transport
	// counts WebSockets apart and stops counting one once it is open.
	l.transport = &http.Transport{DialContext: l.stream, MaxConnsPerHost: pageStreams, MaxIdleConnsPerHost: pageStreams,
		IdleConnTimeout: time.Minute, DisableCompression: true}
	return l
}

// Serve serves l on 127.0.0.1 and [::1], at its port and at each page's,
// until ctx ends. An entry address it cannot bind is tried again every 30
// seconds and logged once; a page whose port is taken gets another one when it
// is opened next.
func (l *Local) Serve(ctx context.Context, port string) {
	srv := &http.Server{Handler: l}
	l.mu.Lock()
	l.serving, l.server = ctx, srv
	if l.read() == nil {
		for _, p := range slices.Clone(l.table) {
			if l.listen(p.Port) != nil {
				l.forget(p.Port)
			}
		}
		l.o.SavePages(l.table)
	}
	l.mu.Unlock()
	for _, addr := range []string{"127.0.0.1:" + port, "[::1]:" + port} {
		go func() {
			for logged := false; ctx.Err() == nil; {
				ln, err := net.Listen("tcp", addr)
				if err == nil {
					err = srv.Serve(ownPeers{ln})
				}
				if !logged && ctx.Err() == nil {
					log.Printf("native: serving pages on %s: %v", addr, err)
					logged = true
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(30 * time.Second):
				}
			}
		}()
	}
	<-ctx.Done()
	srv.Close()
}

// read reads the pages' ports once, under mu, keeping each page and port once.
func (l *Local) read() error {
	if l.table != nil {
		return nil
	}
	table, err := l.o.Pages()
	if err != nil {
		return err
	}
	l.table = []Page{}
	for _, p := range table {
		if l.path.MatchString("/"+strings.Replace(p.Page, ":", "/", 1)) && p.Port >= l.first && p.Port <= l.last &&
			!slices.ContainsFunc(l.table, func(q Page) bool { return q.Page == p.Page || q.Port == p.Port }) {
			l.table = append(l.table, p)
		}
	}
	return nil
}

// listen serves the page port on 127.0.0.1, under mu, while Serve runs.
func (l *Local) listen(port int) error {
	if l.serving == nil || l.bound[port] != nil {
		return nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	l.bound[port] = []net.Listener{ln}
	go l.server.Serve(ownPeers{ln})
	return nil
}

// forget takes the page at port out of the table and stops serving it, under mu.
func (l *Local) forget(port int) {
	l.table = slices.DeleteFunc(l.table, func(p Page) bool {
		if p.Port == port {
			maps.DeleteFunc(l.set, func(k onMachine, _ map[string]string) bool { return k.page == p.Page })
		}
		return p.Port == port
	})
	for _, ln := range l.bound[port] {
		ln.Close()
	}
	delete(l.bound, port)
}

// portOf returns the port of page on this computer, giving it one first: the
// lowest free one that binds, or else the one of the page opened longest ago.
// The page becomes the one opened last.
func (l *Local) portOf(page string) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.read(); err != nil {
		return 0, err
	}
	if i := slices.IndexFunc(l.table, func(p Page) bool { return p.Page == page }); i >= 0 {
		p := l.table[i]
		l.table = slices.Insert(slices.Delete(l.table, i, i+1), 0, p)
		return p.Port, l.o.SavePages(l.table)
	}
	for tried := map[int]bool{}; ; {
		port := 0
		for n := l.first; n <= l.last && port == 0; n++ {
			if !tried[n] && !slices.ContainsFunc(l.table, func(p Page) bool { return p.Port == n }) {
				port = n
			}
		}
		if port == 0 {
			if len(l.table) == 0 {
				return 0, errors.New("no port is free for a page")
			}
			port = l.table[len(l.table)-1].Port
			l.forget(port)
		}
		if l.listen(port) != nil {
			tried[port] = true
			continue
		}
		l.table = slices.Insert(l.table, 0, Page{page, port})
		return port, l.o.SavePages(l.table)
	}
}

// pageAt returns the page served at port, if any.
func (l *Local) pageAt(port int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.read() == nil {
		if i := slices.IndexFunc(l.table, func(p Page) bool { return p.Port == port }); i >= 0 {
			return l.table[i].Page
		}
	}
	return ""
}

// enter answers the entry: GET /<alias>/<port> sends the browser to the
// page's port, given here; nothing else is found. Only a page the browser
// loads is given a port, so another website cannot fill the table.
func (l *Local) enter(w http.ResponseWriter, r *http.Request) {
	own(w.Header())
	m := l.path.FindStringSubmatch(strings.ToLower(r.URL.Path))
	if m == nil || r.URL.RawQuery != "" || r.Method != "GET" && r.Method != "HEAD" || len(m[len(m)-1]) == 5 && m[len(m)-1] > "65535" {
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" && dest != "document" {
		http.Error(w, "Forbidden.", http.StatusForbidden)
		return
	}
	alias, port := m[1], m[len(m)-1]
	if slices.ContainsFunc(l.o.Devices(), func(v access.ViewDevice) bool { return v.DeviceID == l.device && v.Alias != nil && *v.Alias == alias }) {
		http.Redirect(w, r, "http://localhost:"+port+"/", http.StatusFound)
		return
	}
	n, err := l.portOf(alias + ":" + port)
	if err != nil {
		http.Error(w, "om: "+err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "http://127.0.0.1:"+strconv.Itoa(n)+"/", http.StatusFound)
}
