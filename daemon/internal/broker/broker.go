// Package broker routes GitHub and Hugging Face access for admitted sessions.
package broker

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
)

const ticketMargin = time.Minute

var requestID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func secret() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// serveBroker runs a loopback broker over HTTP/1.1. Git can receive a
// refusal while it is still sending its request, then drain the rest.
func serveBroker(ln net.Listener, cert tls.Certificate, handler http.Handler) func() error {
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10, ErrorLog: log.New(io.Discard, "", 0),
		TLSConfig:    &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.ServeTLS(ln, "", ""); !errors.Is(err, http.ErrServerClosed) {
			ln.Close()
			log.Printf("native: Code broker: %v", err)
		}
	}()
	return func() error {
		err := srv.Close()
		<-done // Close can run before ServeTLS has registered the listener.
		return err
	}
}

// brokerCertificate returns a self-signed certificate for a new P-256 key and the key's pin. Only
// the key is checked: clients pin it.
func brokerCertificate() (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Open Machine Code broker"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	sum := sha256.Sum256(spki)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, "sha256//" + base64.StdEncoding.EncodeToString(sum[:]), nil
}

// PinnedClient returns a client that completes a TLS handshake only with a server holding the key
// pin names, and checks nothing else of its certificate, as Git does with the routing's pinnedPubkey
// and sslVerify false. It never sends a request in plain text.
func PinnedClient(pin string, timeout time.Duration) *http.Client {
	want, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(pin, "sha256//"))
	check := func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) > 0 && strings.HasPrefix(pin, "sha256//") && len(want) == sha256.Size {
			if sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo); subtle.ConstantTimeCompare(sum[:], want) == 1 {
				return nil
			}
		}
		return errors.New("this is not the session's Open Machine Code service: its key is not the one the session's routing pins")
	}
	config := &tls.Config{InsecureSkipVerify: true, VerifyConnection: check, MinVersion: tls.VersionTLS12}
	return &http.Client{Timeout: timeout, Transport: &http.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&tls.Dialer{Config: config}).DialContext(ctx, network, addr)
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) { // plain routing, from an earlier version
			return nil, errors.New("the Open Machine Code service is reached only over TLS; start a new SSH session")
		},
	}}
}

type cloudError = deviceapi.Error
