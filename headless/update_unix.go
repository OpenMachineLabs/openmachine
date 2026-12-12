//go:build !windows

package headless

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

// update is om update: it verifies the pointer and the manifest, refuses a
// release that is not newer, downloads and verifies its archive, and runs that
// release's own install, which updates Core and the Connector under recorded
// operation IDs, moves the link, rewrites the unit and restarts the daemon.
// One runs at a time, and an interrupted one is finished by the next.
func (m *machine) update() error {
	if err := m.take(); err != nil {
		return err
	}
	if err := m.installed(); err != nil {
		return err
	}
	current := m.rec.Release
	version, key, err := m.offered(current.Channel)
	if err != nil {
		return err
	}
	if version == "" {
		fmt.Fprintf(m.out, "Open Machine %s is current.\n", current.Version)
		return nil
	}
	var list manifest
	if err := signed(key, current.Downloads+"/"+version+"/manifest.json", &list); err != nil {
		return fail("release %s could not be verified (%v). Run: om update", version, err)
	}
	name := "openmachine-" + version + "-linux-" + arch()
	archive := list.Artifacts[arch()]
	if list.Format != 1 || list.Product != "openmachine" || list.Version != version || archive.File != name+".tar.gz" ||
		archive.Bytes < 1 || archive.Bytes > maxArchive {
		return fail("release %s has no archive for this machine. Nothing was changed.", version)
	}
	dir := m.path("releases/" + version)
	installer := filepath.Join(dir, name, "connector/om")
	if _, err := os.Stat(installer); err != nil { // else an interrupted update unpacked and verified it
		if err := unpack(current.Downloads+"/"+version+"/"+archive.File, archive.Bytes, archive.SHA256, dir); err != nil {
			return fail("release %s could not be unpacked (%v). Nothing was changed. Run: om update", version, err)
		}
	}
	m.lock.Close() // the release's own install takes the installation
	m.lock = nil
	cmd := exec.Command(installer, "install", "--no-up")
	cmd.Stdout, cmd.Stderr = m.out, m.err
	if err := cmd.Run(); err != nil {
		return &failure{} // it said why
	}
	return nil
}

// unpack downloads a release's archive, requires its size and SHA-256, and
// unpacks it as the install script does: owned by this user, whoever the
// archive names. It is unpacked beside dir and moved there whole, so a partly
// unpacked release is never run.
func unpack(url string, size int64, digest, dir string) error {
	partial := dir + ".unpacking"
	if err := os.RemoveAll(partial); err != nil {
		return err
	}
	if err := os.MkdirAll(partial, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(partial) // unless it was moved into place
	file, err := os.Create(partial + ".tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	sum := sha256.New()
	if err := fetch(url, size, io.MultiWriter(file, sum)); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != digest {
		return errors.New("its archive is not the one its manifest names")
	}
	if out, err := exec.Command("tar", "-xzof", file.Name(), "-C", partial).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, bytes.TrimSpace(out))
	}
	os.RemoveAll(dir)
	return os.Rename(partial, dir)
}
