//go:build !windows

package daemon

import (
	"context"
	"crypto/x509"
	"net"
	"net/http"
	"net/url"
)

// useProxy leaves t direct.
func useProxy(*http.Transport, func(ctx context.Context, network, addr string) (net.Conn, error), *x509.CertPool) {
}

// nodeProxy is none: the network node goes direct.
var nodeProxy func(*http.Request) (*url.URL, error)
