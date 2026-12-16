// Package deviceapi signs requests from a registered device to Cloud.
package deviceapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Client holds one registration and its HTTP transport. The transport
// also serves long-lived WebSockets, so each caller sets its own deadline.
type Client struct {
	Origin, DeviceID string
	HTTP             *http.Client
	key              ed25519.PrivateKey
}

func New(origin, deviceID string, key ed25519.PrivateKey, client *http.Client) Client {
	return Client{origin, deviceID, client, key}
}

func (c Client) Path(route string) string { return "/api/devices/" + c.DeviceID + "/" + route }

func (c Client) URL(route string) string { return c.Origin + c.Path(route) }

// Error is a request Cloud refused; one that waits for its person's approval names the
// request and the seconds left, and an ended pass why it ended.
type Error struct {
	Status    int    `json:"-"`
	Code      string `json:"error"`
	Message   string `json:"message"`
	Request   string `json:"request,omitempty"`
	ExpiresIn int64  `json:"expires_in,omitempty"`
	Ended     string `json:"ended,omitempty"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("Cloud: %s (%d): %s", e.Code, e.Status, e.Message)
}

// Final reports whether a refusal ends an approval wait or a pass.
// Rate limits and server failures can be temporary.
func (e *Error) Final() bool {
	return e.Status >= 400 && e.Status < 500 && e.Status != http.StatusTooManyRequests
}

// Sign returns the om-device-v1 proof Cloud verifies: the device key over the
// origin, method, path, challenge and SHA-256 of the exact body bytes.
func Sign(key ed25519.PrivateKey, origin, method, path, challengeID, challenge string, body []byte) string {
	sum := sha256.Sum256(body)
	msg := strings.Join([]string{"om-device-v1", origin, method, path, challengeID, challenge, hex.EncodeToString(sum[:])}, "\n")
	return base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(msg)))
}

// Proof returns the headers of a fresh om-device-v1 proof by the device's key
// for method, path and the exact body bytes.
func (c Client) Proof(ctx context.Context, method, path string, body []byte) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL("challenge"), strings.NewReader("{}"))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	var ch struct {
		ID             string `json:"challenge_id"`
		Challenge      string `json:"challenge"`
		Error, Message string // a refusal, such as the per-address limit
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&ch)
	res.Body.Close()
	if res.StatusCode != http.StatusOK && ch.Error != "" {
		return nil, &Error{Status: res.StatusCode, Code: ch.Error, Message: ch.Message}
	}
	if res.StatusCode != http.StatusOK || err != nil {
		return nil, fmt.Errorf("native: challenge: %s: %v", res.Status, err)
	}
	return http.Header{"X-Om-Challenge-Id": {ch.ID}, "X-Om-Challenge": {ch.Challenge},
		"X-Om-Signature": {Sign(c.key, c.Origin, method, path, ch.ID, ch.Challenge, body)}}, nil
}

// Post signs the exact bytes it sends. Sync callers need the status and
// headers even for a refusal and set separate limits for manifests and files.
func (c Client) Post(ctx context.Context, route, contentType string, body []byte, limit int64) (int, http.Header, []byte, error) {
	path := c.Path(route)
	h, err := c.Proof(ctx, "POST", path, body)
	if err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.Origin+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header = h
	req.Header.Set("Content-Type", contentType)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return 0, nil, nil, err
	}
	return res.StatusCode, res.Header, answer, nil
}

// PostJSON bounds the challenge and request together and decodes the
// response or Cloud's refusal. A lost response never repeats the operation.
func (c Client) PostJSON(ctx context.Context, route string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	status, _, reply, err := c.Post(ctx, route, "application/json", raw, 64<<10)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		e := &Error{}
		json.Unmarshal(reply, e)
		e.Status = status
		return e
	}
	return json.Unmarshal(reply, out)
}

// NetworkReason returns a safe local diagnosis, never an address or a server's error text.
func NetworkReason(err error) string {
	if op, ok := errors.AsType[*net.OpError](err); ok && (op.Op == "dial" || op.Op == "proxyconnect") {
		// Windows ConnectEx returns WSAEADDRINUSE instead of Go's synthetic EADDRINUSE.
		if errors.Is(err, syscall.EADDRINUSE) || runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(10048)) {
			return "tcp_ports_busy"
		}
		if op.Op == "proxyconnect" {
			return "proxy_failed"
		}
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return "dns_failed"
	}
	return ""
}

// Retry is the initial reconnect delay for a device.
const Retry = 5 * time.Second

// Sleep waits for a retry or cancellation.
func Sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

var policyState = regexp.MustCompile(`^[a-z_]{1,64}$`)

// ValidCode checks the format of a policy status or refusal code.
func ValidCode(code string) bool { return policyState.MatchString(code) }
