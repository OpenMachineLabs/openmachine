package broker

import (
	"context"
	"encoding/pem"
	"fmt"
	"net/http"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// systemRoots is Windows' ROOT store as a PEM bundle, exported after one request to the Hub
// through client: Windows verifies it, and so fetches a root this PC lacks. Without an answer
// there is no bundle.
func systemRoots(ctx context.Context, client *http.Client, origin string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, origin, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoHub, err)
	}
	res.Body.Close()
	store, err := windows.CertOpenSystemStore(0, windows.StringToUTF16Ptr("ROOT"))
	if err != nil {
		return nil, err
	}
	defer windows.CertCloseStore(store, 0)
	var roots []byte
	for c, err := windows.CertEnumCertificatesInStore(store, nil); ; c, err = windows.CertEnumCertificatesInStore(store, c) {
		if err == windows.Errno(windows.CRYPT_E_NOT_FOUND) {
			return roots, nil
		}
		if err != nil {
			return nil, err
		}
		roots = append(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: unsafe.Slice(c.EncodedCert, c.Length)})...)
	}
}
