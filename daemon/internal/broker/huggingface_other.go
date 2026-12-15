//go:build !windows

package broker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime"
)

// systemRoots is Go's system certificate bundle: the first of its paths, in its order.
func systemRoots(context.Context, *http.Client, string) ([]byte, error) {
	paths := []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem",
		"/etc/pki/tls/cacert.pem", "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", "/etc/ssl/cert.pem"}
	if runtime.GOOS == "darwin" {
		paths = []string{"/etc/ssl/cert.pem"}
	}
	for _, path := range paths {
		if b, err := os.ReadFile(path); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("no system certificate bundle")
}
