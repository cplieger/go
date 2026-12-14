package httpserver

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/cplieger/go/filesafe"
)

// The key files in CertConfig.Dir, each a PEM key and its certificate. They
// are the only names the store opens there.
const (
	rootFileName      = "root.pem"
	candidateFileName = "root.candidate.pem"
	leafFileName      = "leaf.pem"
)

const (
	keyFileMode     os.FileMode = 0o600
	maxKeyFileBytes             = 64 << 10
)

// keyDir is CertConfig.Dir opened as a root, the one way the store reaches
// its key files.
type keyDir struct {
	root   *os.Root
	logger *slog.Logger
}

// writeKeyFile is every key-file write; tests swap it to replay a rename
// that reports an error after taking effect.
var writeKeyFile = func(ctx context.Context, root *os.Root, name string, data []byte) error {
	_, err := filesafe.WriteFileInRoot(ctx, root, name, data, filesafe.WithMode(keyFileMode))
	return err
}

// keyModeError is a key file at any mode but 0600, a tighter one included.
type keyModeError struct {
	Name string
	Mode os.FileMode
}

func (e *keyModeError) Error() string {
	return fmt.Sprintf("httpserver: key file %s has mode %#o, want %#o", e.Name, modeBits(e.Mode), modeBits(keyFileMode))
}

// keyOwnerError is a key file owned by another uid, or whose owner the
// platform does not report.
type keyOwnerError struct {
	Name  string
	Owner int64
	EUID  int64
}

func (e *keyOwnerError) Error() string {
	if e.Owner < 0 {
		return fmt.Sprintf("httpserver: key file %s has an owner that could not be determined", e.Name)
	}
	return fmt.Sprintf("httpserver: key file %s is owned by uid %d, want the effective uid %d", e.Name, e.Owner, e.EUID)
}

func (*keyOwnerError) Unwrap() error { return filesafe.ErrNotOwned }

// modeBits is m's permission, setuid, setgid and sticky bits in their
// chmod(2) octal form.
func modeBits(m os.FileMode) uint32 {
	b := uint32(m.Perm())
	if m&os.ModeSetuid != 0 {
		b |= 0o4000
	}
	if m&os.ModeSetgid != 0 {
		b |= 0o2000
	}
	if m&os.ModeSticky != 0 {
		b |= 0o1000
	}
	return b
}

// checkKeyFile applies the key-file policy to the descriptor's FileInfo:
// owned by euid and at exactly 0600.
func checkKeyFile(name string, fi os.FileInfo, euid int) error {
	if owner := fileOwner(fi); owner < 0 || owner != int64(euid) {
		return &keyOwnerError{Name: name, Owner: owner, EUID: int64(euid)}
	}
	if modeBits(fi.Mode()) != modeBits(keyFileMode) {
		return &keyModeError{Name: name, Mode: fi.Mode()}
	}
	return nil
}

// readRaw reads name through filesafe's checked open, a regular file and no
// symlink at the name, and returns its FileInfo unchecked by the policy.
func (d *keyDir) readRaw(ctx context.Context, name string) (b []byte, fi os.FileInfo, err error) {
	f, fi, err := filesafe.OpenRegularInRootNoFollow(d.root, name)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	b, err = filesafe.ReadBoundedFile(ctx, f, maxKeyFileBytes)
	if err != nil {
		return nil, nil, err
	}
	return b, fi, nil
}

// read is readRaw with the key-file policy applied.
func (d *keyDir) read(ctx context.Context, name string) ([]byte, error) {
	b, fi, err := d.readRaw(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := checkKeyFile(name, fi, os.Geteuid()); err != nil {
		return nil, err
	}
	return b, nil
}

// load reads name and decodes it as a pair.
func (d *keyDir) load(ctx context.Context, name string) (*certPair, error) {
	b, err := d.read(ctx, name)
	if err != nil {
		return nil, err
	}
	return decodePair(b)
}

// writeLeaf replaces the leaf file with p whole, a projection whose error
// needs no read-back.
func (d *keyDir) writeLeaf(ctx context.Context, p *certPair) error {
	b, err := p.encode()
	if err != nil {
		return err
	}
	return writeKeyFile(ctx, d.root, leafFileName, b)
}
