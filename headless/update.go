package headless

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// ReleaseKey is the Ed25519 public key that signs Linux releases, in base64.
// Cloud carries the same key; its private half exists only where releases are
// signed. Tests replace it.
var ReleaseKey = "kfCsrDY+JI5/qVJLQf7xJ10BlHNSt/NrnErRLnopuhs="

// pointer is a channel's mutable pointer to its current release.
type pointer struct {
	Format  int    `json:"format"`
	Channel string `json:"channel"`
	Version string `json:"version"`
}

// manifest lists one release's archives.
type manifest struct {
	Format    int    `json:"format"`
	Product   string `json:"product"`
	Version   string `json:"version"`
	Artifacts map[string]struct {
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
		Bytes  int64  `json:"bytes"`
	} `json:"artifacts"`
}

const (
	maxSigned  = 64 << 10 // a pointer or manifest
	maxArchive = 2 << 30  // a release's archive or installer
)

// offered verifies the pointer of the installed release's channel, which
// names itself channel, and returns the release it names when that is newer,
// else "", with the release key.
func (m *machine) offered(channel string) (string, ed25519.PublicKey, error) {
	key, err := base64.StdEncoding.DecodeString(ReleaseKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return "", nil, fail("this build carries no release key, so it cannot verify an update. Run the install command again.")
	}
	current := m.rec.Release
	var p pointer
	if err := signed(key, current.Downloads+"/"+current.Channel+".json", &p); err != nil {
		return "", nil, fail("the release pointer could not be verified (%v). Run: om update", err)
	}
	if p.Format != 1 || p.Channel != channel || !versionForm.MatchString(p.Version) {
		return "", nil, fail("the release pointer is not the %s channel's. Nothing was changed.", current.Channel)
	}
	if !newer(p.Version, current.Version) {
		return "", key, nil
	}
	return p.Version, key, nil
}

// fetch writes at most limit bytes of a published file to w.
func fetch(url string, limit int64, w io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	res, err := daemon.CloudClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, res.Status)
	}
	n, err := io.Copy(w, io.LimitReader(res.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("%s is too large", url)
	}
	return err
}

// signed reads a published JSON file into v once the release key's signature
// over its exact bytes, published beside it, is verified.
func signed(key ed25519.PublicKey, url string, v any) error {
	var b, sig bytes.Buffer
	if err := fetch(url, maxSigned, &b); err != nil {
		return err
	}
	if err := fetch(url+".sig", ed25519.SignatureSize, &sig); err != nil {
		return err
	}
	if !ed25519.Verify(key, b.Bytes(), sig.Bytes()) {
		return fmt.Errorf("%s is not signed by the release key", url)
	}
	return json.Unmarshal(b.Bytes(), v)
}
