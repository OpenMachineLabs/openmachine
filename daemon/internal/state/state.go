// Package state owns the daemon lock, private files and device identity on disk.
package state

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
	"golang.org/x/crypto/ssh"
)

var ErrRecovery = errors.New("native: recovery is required")

const MaxSize = 65536

// MaxLifetimes bounds lifetimes.json, about 10,000 lifetimes.
const MaxLifetimes = 4 << 20

var machineID = regexp.MustCompile(`^[0-9a-f]{32}$`) // a hardware ID on Linux and Windows

// Store holds private Code state: this computer's daemon socket and SSH
// configuration, and under devices/ each device's own.
type Store struct {
	Dir  string
	lock *os.File // held while this process owns the state
}

// Open opens dir, creating it owner-only if missing, and takes it for
// this process: another daemon on the same state is refused. On Unix the lock
// file holds the owner's process ID, for om to end it.
func Open(dir string) (*Store, error) {
	if err := private(dir); err != nil {
		return nil, err
	}
	lock, err := OpenFile(filepath.Join(dir, "daemon.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	// om probes this lock for an instant to see whether a daemon runs: only one that stays is another daemon.
	for attempt := 0; tryLock(lock) != nil; attempt++ {
		if attempt == 10 {
			lock.Close()
			return nil, fmt.Errorf("native: another om daemon owns %s", dir)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := ownLock(lock); err != nil {
		lock.Close()
		return nil, err
	}
	return &Store{Dir: dir, lock: lock}, nil
}

// Close releases the lock taken by Open.
func (s *Store) Close() error { return s.lock.Close() }

// Device returns the Code state of one device: its SSH
// host key, network node, enrollment and lifetimes, kept while the Connector
// stores the device. The directories of devices it no longer stores are
// removed first.
func (s *Store) Device(id string, stored []string) (*Store, error) {
	root := s.Path("devices")
	if err := private(root); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Name() != id && !slices.Contains(stored, e.Name()) {
			if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	dir := filepath.Join(root, id)
	if err := private(dir); err != nil {
		return nil, err
	}
	return &Store{Dir: dir}, nil
}

func (s *Store) Path(name string) string { return filepath.Join(s.Dir, name) }

// Read returns a state file of at most max bytes; a missing one is os.ErrNotExist.
func (s *Store) Read(name string, max int64) ([]byte, error) { return ReadPrivate(s.Dir, name, max) }

// Write replaces a state file atomically, owner-only.
func (s *Store) Write(name string, data []byte) error { return Replace(s.Dir, name, data, 0o600) }

// Replace replaces the file name in dir atomically with data and mode perm.
func Replace(dir, name string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(dir, ".pending-") // owner-only until it is complete
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		if err = f.Chmod(perm); err == nil {
			err = f.Sync()
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = fsys.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		return err
	}
	return SyncDir(dir)
}

func (s *Store) ReadJSON(name string, max int64, v any) error {
	b, err := s.Read(name, max)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (s *Store) WriteJSON(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Write(name, append(b, '\n'))
}

// HostKey returns this device's SSH host key, generated once. Its
// private half never leaves this state; once registered, a lost key is never
// replaced, since that is recovery.
func (s *Store) HostKey(registered bool) (ssh.Signer, error) {
	const name = "ssh_host_ed25519_key"
	if b, err := s.Read(name, MaxSize); err == nil {
		signer, err := ssh.ParsePrivateKey(b)
		if err != nil {
			return nil, fmt.Errorf("%w: the SSH host key is unreadable: %v", ErrRecovery, err)
		}
		return signer, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: the SSH host key is unreadable: %v", ErrRecovery, err)
	} else if registered {
		return nil, fmt.Errorf("%w: the registered SSH host key is missing", ErrRecovery)
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		return nil, err
	}
	if err := s.Write(name, pem.EncodeToMemory(block)); err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(key)
}

// RandomHex returns a new identifier of n random bytes in lowercase hex.
func RandomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Version is this om's release, which the bundle it runs from names.
func Version() string {
	m := struct {
		Version string `json:"version"`
	}{"unknown"}
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			if b, err := os.ReadFile(filepath.Join(filepath.Dir(exe), "manifest.json")); err == nil {
				json.Unmarshal(b, &m)
			}
		}
	}
	return m.Version
}

// Check the length again in case the file grew after the platform's ownership and size checks.
func readBounded(f *os.File, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, errors.New("unreadable")
	}
	return b, nil
}
