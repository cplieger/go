package sealed

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// readTries bounds the reads of a key file a writer keeps replacing: each
// filesafe.ErrRaced is a rename landing between the read's check and its
// open, and the next read finds the renamed file whole.
const readTries = 3

// Opener opens values under the keys a key file held when
// OpenKeyFileReadOnly read it: the current key and, during a rotation, the
// previous one. It has the open half of a Sealer, with the same answers, so
// a store that only opens takes either through one interface, and it seals
// nothing. An Opener OpenKeyFileReadOnly returns always holds the file's
// current key. The zero Opener and a nil *Opener hold no key: every call
// answers ErrNoKey. An Opener is safe for concurrent use, and no printer
// shows its keys.
type Opener struct {
	s *Sealer
}

// OpenKeyFileReadOnly reads the key file at path, an absolute path, once,
// for a process that only opens values while another holds the file: no
// lease, no write. It answers ErrNoKey where no file is, and refuses and
// logs as OpenKeyFile does, but a missing lock file passes. A file renamed
// into place during the read is read up to three times, then answers an
// error matching filesafe.ErrRaced. Its Opener keeps the keys it read, so
// open again after a rotation. WithLongestTTL has no effect here: an Opener
// seals nothing.
func OpenKeyFileReadOnly(ctx context.Context, path string, opts ...KeyFileOption) (*Opener, error) {
	path, err := keyPath(path)
	if err != nil {
		return nil, err
	}
	cfg := keyFileOptions(opts)
	root, err := openKeyDir(path, cfg.log)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, ErrNoKey
	}
	defer func() { _ = root.Close() }() // a directory opened read-only: its close loses nothing
	if lerr := checkLockFile(root, path); lerr != nil {
		return nil, lerr
	}
	var (
		r *ring
		b keyBytes
	)
	for range readTries {
		if r, b, err = readRing(ctx, root, path); !errors.Is(err, filesafe.ErrRaced) {
			break
		}
	}
	logReach(cfg.log, reachKeyFile, b.reach)
	switch {
	case err != nil:
		return nil, err
	case r == nil:
		return nil, ErrNoKey
	}
	src := new(keySource)
	src.ring.Store(r)
	return &Opener{s: &Sealer{src: src}}, nil
}

// checkLockFile refuses the lock file beside path, read through root, where
// AcquireLease would (lockFileRefusal). A reader takes no lease, so a
// missing lock file passes: the writer that takes the lease creates it.
func checkLockFile(root *os.Root, path string) error {
	lockPath := path + lockSuffix
	fi, err := lstatInRoot(root, filepath.Base(lockPath))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return leaseErr(lockPath, err)
	}
	if refusal := lockFileRefusal(fi); refusal != nil {
		return pathErr(lockFileAt(lockPath), refusal)
	}
	return nil
}

// KeyIDs is Sealer.KeyIDs over o's keys. So an app that waits for the right key file looks
// which one lies there, without a write or a lease, and opens it for good once it is that.
func (o *Opener) KeyIDs() KeyIDs { return o.sealer().KeyIDs() }

// Open is Sealer.Open over o's keys.
func (o *Opener) Open(purpose Purpose, value string) (payload []byte, current bool, err error) {
	return o.sealer().Open(purpose, value)
}

// OpenExpiring is Sealer.OpenExpiring over o's keys.
func (o *Opener) OpenExpiring(purpose Purpose, value string) (payload []byte, end time.Time, current bool, err error) {
	return o.sealer().OpenExpiring(purpose, value)
}

// OpenAtRest is Sealer.OpenAtRest over o's keys.
func (o *Opener) OpenAtRest(purpose Purpose, value string) (payload []byte, current bool, err error) {
	return o.sealer().OpenAtRest(purpose, value)
}

// sealer returns the Sealer over o's keys, nil for a nil o.
func (o *Opener) sealer() *Sealer {
	if o == nil {
		return nil
	}
	return o.s
}
