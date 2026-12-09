package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"

	"tailscale.com/net/tshttpproxy"
)

// useProxy sends t's requests through the proxy OwnProxy chooses. Through a proxy, t dials it with
// dial and makes the TLS handshake itself, with the roots and HTTP/1.1 that DialTLSContext uses when
// t goes direct; the proxy's user and password go as tailscale's do.
func useProxy(t *http.Transport, dial func(ctx context.Context, network, addr string) (net.Conn, error), roots *x509.CertPool) {
	t.Proxy = OwnProxy
	t.DialContext = dial
	t.TLSClientConfig = &tls.Config{RootCAs: roots, NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}
	tshttpproxy.SetTransportGetProxyConnectHeader(t)
}

// nodeProxy is the network node's proxy for control, DERP and log connections.
var nodeProxy = OwnProxy
