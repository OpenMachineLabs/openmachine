package local

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"
	"golang.org/x/crypto/ssh"
)

// pageCookie names the cookies om keeps for a page, om<its port>_<its mark>_<name>.
var pageCookie = regexp.MustCompile(`^om[0-9]+_`)

// attrs returns the attributes of the Set-Cookie line c, trimmed.
func attrs(c string) []string {
	_, rest, _ := strings.Cut(c, ";")
	var a []string
	for _, v := range strings.Split(rest, ";") {
		a = append(a, strings.TrimSpace(v))
	}
	return a
}

// httpOnly reports whether the Set-Cookie line c is HttpOnly.
func httpOnly(c string) bool {
	return slices.ContainsFunc(attrs(c), func(a string) bool { return strings.EqualFold(a, "HttpOnly") })
}

// removes reports whether the Set-Cookie line c removes its cookie: Max-Age
// 0 or less, or Expires in the past.
func removes(c string, now time.Time) bool {
	return slices.ContainsFunc(attrs(c), func(a string) bool {
		k, v, _ := strings.Cut(a, "=")
		if strings.EqualFold(strings.TrimSpace(k), "Max-Age") {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			return err == nil && n <= 0
		}
		t, err := http.ParseTime(strings.TrimSpace(v))
		return strings.EqualFold(strings.TrimSpace(k), "Expires") && err == nil && t.Before(now)
	})
}

// The answers that are om's own, never a machine's.
func own(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; form-action 'self'; frame-ancestors 'none'")
	h.Set("Cache-Control", "no-store")
	// Not no-referrer, under which Ask would post Origin: null and never confirm.
	h.Set("Referrer-Policy", "same-origin")
}

func (l *Local) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	localHost := strings.ToLower(r.Host)
	if localHost == "localhost:"+l.entry {
		l.enter(w, r)
		return
	}
	// A page answers only to its own address, so no name that resolves here reaches it.
	at, _ := strconv.Atoi(strings.TrimPrefix(localHost, "127.0.0.1:"))
	page := ""
	if localHost == "127.0.0.1:"+strconv.Itoa(at) && at >= l.first && at <= l.last {
		page = l.pageAt(at)
	}
	if page == "" {
		own(w.Header())
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	alias, port, _ := strings.Cut(page, ":")
	origin, served := "http://"+localHost, strconv.Itoa(at)
	devices := l.o.Devices()
	key, err := l.o.Key()
	if err != nil {
		own(w.Header())
		http.Error(w, "om: "+err.Error(), http.StatusInternalServerError)
		return
	}
	lease, err := l.o.Lease()
	var h *access.Host
	if err == nil {
		h = hostOf(lease, alias)
	}
	// The machine as the view names it, with what this person gets there.
	name, row := alias, (*access.ViewDevice)(nil)
	i := slices.IndexFunc(devices, func(v access.ViewDevice) bool { return h != nil && v.DeviceID == h.DeviceID })
	if h != nil {
		// The view may still name a previous device by this alias.
		name = h.Aliases[0]
	} else {
		i = slices.IndexFunc(devices, func(v access.ViewDevice) bool { return v.Alias != nil && *v.Alias == alias })
	}
	if i >= 0 {
		name, row = devices[i].Name, &devices[i]
	}
	name = html.EscapeString(name)
	notReady := func() {
		show(w, http.StatusServiceUnavailable, "Open Machine isn’t ready", "Check that Open Machine is on and signed in on this computer, then try again.", again)
	}
	unreachable := func() {
		text := "This computer can’t connect to it."
		if reason := access.ReasonFor(l.o.Approval(), alias); h == nil && reason != "" {
			text = html.EscapeString(reason)
		}
		show(w, http.StatusBadGateway, "Can’t reach "+name, text, "")
	}
	tag := confirming(r)
	switch {
	case tag != "" && r.Header.Get("Origin") != origin:
		own(w.Header())
		http.Error(w, "Forbidden.", http.StatusForbidden)
		return
	case err != nil:
		notReady()
		return
	case h == nil:
		// No machine is behind the alias: nothing is asked or confirmed for it.
		unreachable()
		return
	}
	// The person agrees to a page at this port on the machine its alias names:
	// a port given to another page, or another machine behind the alias, asks
	// again and gets none of the first one's cookies.
	device := h.DeviceID
	sum := func(of string) []byte {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(of + " " + page + "@" + served + " " + device))
		return mac.Sum(nil)
	}
	// Ask's button carries a tag of the machine Ask named: the person agrees to
	// that one only.
	cookie, confirmed := base64.RawURLEncoding.EncodeToString(sum("open")), "om_open_"+served
	asked := base64.RawURLEncoding.EncodeToString(sum("ask"))
	ask := func() {
		show(w, http.StatusOK, "Open port "+port+"?", "It runs on "+name+".", `<form method="post"><input type="hidden" name="om_open" value="`+asked+`"><button class="primary" autofocus>Open port `+port+
			`</button></form><p class="why">We ask once per page, so no other website can open it without you.</p>`)
	}
	if tag == asked {
		own(w.Header())
		// A machine's storage at this address does not stay for the next one.
		w.Header().Set("Clear-Site-Data", `"cache", "storage"`)
		w.Header().Set("Set-Cookie", confirmed+"="+cookie+"; Path=/; Max-Age=31536000; HttpOnly; SameSite=Lax")
		http.Redirect(w, r, origin+r.URL.RequestURI(), http.StatusSeeOther)
		return
	} else if tag != "" {
		// Ask named another machine than the alias names now.
		ask()
		return
	}
	if !slices.ContainsFunc(r.Cookies(), func(c *http.Cookie) bool { return c.Name == confirmed && hmac.Equal([]byte(c.Value), []byte(cookie)) }) {
		// The first visit: nothing is sent to the machine before the person agrees.
		if r.Method != "GET" && r.Method != "HEAD" {
			own(w.Header())
			http.Error(w, "Forbidden.", http.StatusForbidden)
		} else {
			ask()
		}
		return
	}
	// Another page the person opened cannot post here or open a WebSocket.
	if from := r.Header.Get("Origin"); from != "" && from != origin && !(from == "null" && r.Header.Get("Sec-Fetch-Site") == "same-origin") {
		own(w.Header())
		http.Error(w, "Forbidden.", http.StatusForbidden)
		return
	}
	// The page keeps its HttpOnly cookies as om<port>_<mark>_<name>, its mark
	// made from the page, its port and its machine, so another page given the
	// port later, or another machine behind the alias, gets none of them.
	there, mine := "http://localhost:"+port, "om"+served+"_"+hex.EncodeToString(sum("cookies")[:16])+"_"
	// A connection opened under another device, node key, key or user of the host
	// closes before this request, not up to a second after the change.
	l.mu.Lock()
	held := l.pages[page]
	l.mu.Unlock()
	if held != nil && !held.holds(h) {
		l.drop(page, held)
	}
	var got *httptrace.GotConnInfo
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { got = &i }}))
	(&httputil.ReverseProxy{
		Transport: l.transport,
		// The request as the machine's own browser would send it.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.URL.RawQuery = "http", hex.EncodeToString([]byte(device))+"."+page, pr.In.URL.RawQuery
			pr.Out.Host = "localhost:" + port
			// The browser keeps one set of cookies for 127.0.0.1, whatever the
			// port: the page gets its own, and a cookie for its script only with
			// the value it set, so no other page's or program's.
			l.mu.Lock()
			set := maps.Clone(l.set[onMachine{page, device}])
			l.mu.Unlock()
			var cookies []string
			for _, c := range strings.Split(strings.Join(pr.In.Header.Values("Cookie"), ";"), ";") {
				c = strings.TrimSpace(c)
				name, _, _ := strings.Cut(c, "=")
				switch {
				case strings.HasPrefix(c, mine):
					cookies = append(cookies, strings.TrimPrefix(c, mine))
				default:
					if value, ok := set[name]; ok && strings.Contains(c, "=") && value == strings.TrimPrefix(c, name+"=") {
						cookies = append(cookies, c)
					}
				}
			}
			if pr.Out.Header.Del("Cookie"); len(cookies) > 0 {
				pr.Out.Header.Set("Cookie", strings.Join(cookies, "; "))
			}
			if pr.In.Header.Get("Origin") == origin {
				pr.Out.Header.Set("Origin", there)
			}
			if path, ok := strings.CutPrefix(pr.In.Header.Get("Referer"), origin+"/"); ok {
				pr.Out.Header.Set("Referer", there+"/"+path)
			}
			// A link from another site, such as the Console's, to the page's front
			// door arrives as if typed; any other cross-site request stays one, for
			// the page's own guard.
			if pr.In.Method == "GET" && pr.In.URL.RequestURI() == "/" && pr.In.Header.Get("Sec-Fetch-Site") == "cross-site" && pr.In.Header.Get("Sec-Fetch-Dest") == "document" {
				pr.Out.Header.Set("Sec-Fetch-Site", "none")
			}
		},
		ModifyResponse: func(res *http.Response) error {
			// An HttpOnly cookie, which no script of a page reads, is kept under
			// the page's mark; any other is the page's with the value it set; a
			// removal removes both; a page cannot set one of om's or another page's.
			lines := res.Header.Values("Set-Cookie")
			res.Header.Del("Set-Cookie")
			for _, c := range lines {
				c = strings.TrimSpace(c)
				name, _, _ := strings.Cut(c, "=")
				if name = strings.TrimSpace(name); name == "" || !strings.Contains(c, "=") || strings.HasPrefix(name, "om_open") || pageCookie.MatchString(name) {
					continue
				}
				value, _, _ := strings.Cut(strings.TrimPrefix(c[strings.Index(c, "=")+1:], " "), ";")
				l.mu.Lock()
				set := l.set[onMachine{page, device}]
				if set == nil {
					set = map[string]string{}
					l.set[onMachine{page, device}] = set
				}
				switch {
				case removes(c, time.Now()):
					delete(set, name)
					res.Header.Add("Set-Cookie", mine+c)
					res.Header.Add("Set-Cookie", c)
				case httpOnly(c):
					res.Header.Add("Set-Cookie", mine+c)
				default:
					if _, ok := set[name]; ok || len(set) < 64 {
						set[name] = strings.TrimSpace(value)
					}
					res.Header.Add("Set-Cookie", c)
				}
				l.mu.Unlock()
			}
			n, _ := strconv.Atoi(port)
			// A redirect to this port's address stays on the page.
			if u, err := url.Parse(res.Header.Get("Location")); err == nil && u.Host != "" && host.Here(u, n) {
				u.Host = localHost
				res.Header.Set("Location", u.String())
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			var refused *ssh.OpenChannelError
			errors.As(err, &refused)
			level := "Read only"
			if row != nil && row.Mode != nil && *row.Mode == "workspace" {
				level = "Workspace"
			}
			switch {
			case refused != nil && refused.Reason == ssh.ConnectionFailed:
				show(w, http.StatusBadGateway, "Nothing on port "+port, "Nothing on "+name+" is using this port. Check the number, or start the program first.", again)
			case refused != nil && refused.Reason == ssh.Prohibited && refused.Message == access.NeedsFull && row != nil && row.Team != nil:
				show(w, http.StatusForbidden, "You can’t open this", "You have "+level+" on "+name+". Ask an admin of "+html.EscapeString(row.Team.Name)+" for Full access.", "")
			case refused != nil && refused.Reason == ssh.Prohibited && refused.Message == access.NeedsFull:
				show(w, http.StatusForbidden, "You can’t open this", name+" is set to "+level+". Change it to Full access to open this.", "")
			case refused != nil && refused.Reason == ssh.Prohibited && !strings.HasPrefix(refused.Message, "om: "): // a lock's
				show(w, http.StatusForbidden, "You can’t open this", "A rule on "+name+" blocks it.", "")
			case errors.Is(err, access.ErrUnreachable):
				show(w, http.StatusBadGateway, "Can’t reach "+name, "It’s offline. Try again when it’s back.", again)
			case refused == nil && got != nil && !got.Reused: // a new stream's first answer is not HTTP
				show(w, http.StatusBadGateway, "This isn’t a web page", "Port "+port+" on "+name+" doesn’t answer as a web page. Use it as a program instead.", "")
			default:
				unreachable()
			}
		},
	}).ServeHTTP(w, r)
}

// confirming returns what Ask's POST, byte for byte, says Ask named, or
// nothing for another request; its body stays whole.
func confirming(r *http.Request) string {
	size := len("om_open=") + base64.RawURLEncoding.EncodedLen(sha256.Size)
	if r.Method != "POST" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ContentLength != int64(size) {
		return ""
	}
	b := make([]byte, size)
	n, _ := io.ReadFull(r.Body, b)
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(b[:n]), r.Body), r.Body}
	tag, ok := strings.CutPrefix(string(b[:n]), "om_open=")
	if !ok || n != size {
		return ""
	}
	return tag
}

const again = `<a class="button" href="" autofocus>Try again</a>`

// show writes one of om's own pages: the brand, then a title, a sentence and
// what follows them, each escaped by its caller. It follows the system's theme
// and loads nothing.
func show(w http.ResponseWriter, status int, title, text, action string) {
	own(w.Header())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light dark"><title>%s · Open Machine</title><style>`+
		theme+`*{box-sizing:border-box}body{margin:0;padding:0 16px;display:flex;flex-direction:column;align-items:center;background:var(--bg);color:var(--ink);font:400 14px/20px Inter,ui-sans-serif,system-ui,-apple-system,"Segoe UI",sans-serif;letter-spacing:-.01em;-webkit-font-smoothing:antialiased;overflow-wrap:anywhere}`+
		`header{display:flex;align-items:center;gap:10px;padding-top:72px;font-size:18px;line-height:24px;font-weight:600}header img{width:28px;height:28px;border-radius:6px;background:#090909}`+
		`main{width:100%%;max-width:400px;padding:40px 0 48px}h1{margin:0 0 8px;font-size:24px;line-height:30px;font-weight:600;letter-spacing:-.02em}p{margin:0;color:var(--ink2)}`+
		`button,.button{display:flex;align-items:center;justify-content:center;width:100%%;height:44px;margin-top:24px;border:0;border-radius:6px;background:var(--fill);color:var(--ink);font:inherit;font-size:15px;font-weight:500;text-decoration:none;cursor:pointer}`+
		`button:hover,.button:hover{background:var(--pill)}.primary,.primary:hover{background:var(--pri);color:var(--onpri)}.primary:hover{opacity:.9}:focus-visible{outline:2px solid var(--link);outline-offset:2px}`+
		`.why{margin-top:16px;color:var(--muted);font-size:12px;line-height:16px;text-align:center}@media(max-width:960px){header{padding-top:40px}main{padding-top:32px}}`+
		`</style></head><body><header><img src="%s" alt=""><span>Open Machine</span></header><main><h1>%s</h1><p>%s</p>%s</main></body></html>`, title, mark, title, text, action)
}

// theme is the colors of om's own pages, by the system's theme.
const theme = `:root{--bg:#fff;--ink:#1f1e1e;--ink2:#3b3938;--muted:#6b6867;--fill:#efedeb;--pill:#e2dfdd;--pri:#1f1e1e;--onpri:#fff;--link:#2b59c3}` +
	`@media(prefers-color-scheme:dark){:root{--bg:#1f1e1e;--ink:#f7f5f4;--ink2:#dad6d5;--muted:#afacab;--fill:#2e2d2d;--pill:#444342;--pri:#f7f5f4;--onpri:#1f1e1e;--link:#93b4f5}}`

// mark is the brand mark of the Console's shell.
const mark = "data:image/svg+xml;base64,PHN2ZyBwcmVzZXJ2ZUFzcGVjdFJhdGlvPSJub25lIiBvdmVyZmxvdz0idmlzaWJsZSIgc3R5bGU9ImRpc3BsYXk6IGJsb2NrOyIgd2lkdGg9IjI5IiBoZWlnaHQ9IjI5IiB2aWV3Qm94PSIwIDAgMjkgMjkiIGZpbGw9Im5vbmUiIHhtbG5zPSJodHRwOi8vd3d3LnczLm9yZy8yMDAwL3N2ZyI+CjxnIGlkPSJPZmZpY2lhbCBPTSAmIzE5NDsmIzE4MzsgdmVjdG9yIHRyYWNlZCBmcm9tIHN1cHBsaWVkIGxvZ28iPgo8cGF0aCBpZD0iVmVjdG9yIiBkPSJNNS44NTA4OCAxMy4yNTEyTDUuNjY1ODcgMTQuMjkxOUw1LjY4OSAxNS4wNTVMNS44NzQgMTUuOTMzOEw2LjI5MDI3IDE2Ljg4Mkw2Ljc1Mjc5IDE3LjU1MjZMNy4zNzcxOSAxOC4xNzdMOC4wMjQ3MiAxOC42MTY0TDguOTQ5NzYgMTkuMDA5Nkw5Ljc4MjMgMTkuMTcxNUgxMC42MzhMMTEuMzA4NiAxOS4wNTU4TDEyLjE2NDMgMTguNzU1MkwxMy40MzYyIDE3LjkyMjZMMTQuMTc2MiAxNy4xNTk1TDE1LjEwMTMgMTUuOTMzOEwxNS45MTA3IDE2LjUzNTFMMTYuNDg4OCAxNi44MTI2TDE3LjE1OTUgMTYuOTA1MUwxNy44NTMzIDE2Ljc2NjNMMTguMzM4OSAxNi40ODg4TDE4Ljg3MDggMTUuOTgwMUwyMC4xNDI3IDE0LjM2MTJMMjAuNjA1MyAxMy45NjgxSDIwLjc5MDNMMjAuOTUyMiAxNC4xOTk0VjE4LjEwNzdMMjEuMDY3OCAxOC41MjM5TDIxLjI3NTkgMTguODAxNEwyMS42NDU5IDE5LjAzMjdMMjIuMjkzNSAxOS4xMDIxTDIyLjkxNzkgMTguODAxNEwyMy4xNDkxIDE4LjM4NTJMMjMuMTI2IDEyLjg4MTJMMjIuNzMyOSAxMi4wMjU1TDIyLjI0NzIgMTEuNjA5M0wyMS44MDc4IDExLjQyNDJMMjAuOTI5IDExLjM3OEwyMC4wNzM0IDExLjY3ODZMMTkuNjM0IDEyLjAwMjRMMTcuNDgzMyAxNC4xNTMxTDE3LjA5MDEgMTQuMzYxMkwxMy44MjkzIDExLjEwMDVMMTIuOTk2OCAxMC40Mjk4TDEyLjQ2NDkgMTAuMTUyM0wxMS42Nzg2IDkuODk3OTNMMTEuMDMxMSA5LjgwNTQyTDEwLjAzNjcgOS44Mjg1NUw4LjgxMSAxMC4xMjkyTDcuOTc4NDcgMTAuNTQ1NUw3LjQyMzQ0IDEwLjkzODZMNi41NDQ2NiAxMS44NjM2TDYuMTk3NzcgMTIuNDE4N0w1Ljg1MDg4IDEzLjI1MTJaIiBmaWxsPSJ1cmwoI3BhaW50MF9saW5lYXJfMF8xMSkiLz4KPHBhdGggaWQ9IlZlY3Rvcl8yIiBkPSJNMTAuMDM2NyAxMi4zNDkzSDEwLjkxNTVMMTEuNjA5MyAxMi41NTc0TDEyLjM3MjQgMTMuMDQzMUwxMi45NTA2IDEzLjY0NDNMMTIuOTI3NCAxNC41Njk0TDEyLjUxMTIgMTUuNTYzOEwxMS44MTc0IDE2LjI1NzZMMTEuMDA4IDE2LjYyNzZMMTAuMTI5MiAxNi42NzM4TDkuMzY2MDMgMTYuNDE5NUw4LjY3MjI1IDE1LjgxODJMOC4zMDIyMyAxNS4wMzE5TDguMjU1OTggMTQuMzM4MUw4LjU1NjYyIDEzLjQ1OTNMOS4xMTE2NCAxMi44MTE4TDkuNjg5NzkgMTIuNDQxOEwxMC4wMzY3IDEyLjM0OTNaIiBmaWxsPSIjMDUwNTA1Ii8+CjwvZz4KPGRlZnM+CjxsaW5lYXJHcmFkaWVudCBpZD0icGFpbnQwX2xpbmVhcl8wXzExIiB4MT0iNS42NjU4NyIgeTE9IjkuODA1NDIiIHgyPSIxMi4yOTc3IiB5Mj0iMjMuNTYwNCIgZ3JhZGllbnRVbml0cz0idXNlclNwYWNlT25Vc2UiPgo8c3RvcCBzdG9wLWNvbG9yPSJ3aGl0ZSIvPgo8c3RvcCBvZmZzZXQ9IjAuNTUiIHN0b3AtY29sb3I9IiNGQUZBRkEiLz4KPHN0b3Agb2Zmc2V0PSIxIiBzdG9wLWNvbG9yPSIjQkNCRUMyIi8+CjwvbGluZWFyR3JhZGllbnQ+CjwvZGVmcz4KPC9zdmc+Cg=="
