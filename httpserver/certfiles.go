package httpserver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"

	"github.com/cplieger/go/core/filesafe"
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

const msgFileReachable = "httpserver.file.reachable"

// keyDir is CertConfig.Dir opened as a root, the one way the store reaches
// its key files.
type keyDir struct {
	root   *os.Root
	logger *slog.Logger
}

// writeKeyFile is every key-file write; tests swap it to replay a rename
// that reports an error after taking effect.
var writeKeyFile = func(ctx context.Context, root *os.Root, name string, data []byte, log *slog.Logger) error {
	_, err := filesafe.WriteFileInRoot(ctx, root, name, data, filesafe.WithMode(keyFileMode), filesafe.WithLogger(log))
	return err
}

// checkKeyFile is the key-file policy on a read descriptor; tests swap it to
// stand in another owner, since they cannot chown.
var checkKeyFile = filesafe.CheckDataFile

// openKeyFile is every key-file open; tests swap it to replay a lookup that
// raced.
var openKeyFile = filesafe.OpenRegularInRootNoFollow

// errNoKeyFile marks a key-file open that found nothing at the name, the one
// absence the store acts on: a lookup that raced (filesafe.ErrRaced, whose
// cause can be ENOENT) or a failed read of an opened file is not absence.
var errNoKeyFile = errors.New("httpserver: no key file at the name")

// keyRead keeps a refused file's bytes beside the policy's verdict, since a
// commit's read-back names a refused file by its bytes when it moves it aside.
type keyRead struct {
	reach   *filesafe.Reach
	refused error
	b       []byte
}

// readRaw judges the descriptor it read, so the verdict is about these bytes.
// Only a failed open or read is err.
func (d *keyDir) readRaw(ctx context.Context, name string) (keyRead, error) {
	f, _, err := openKeyFile(d.root, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && !errors.Is(err, filesafe.ErrRaced) {
			err = fmt.Errorf("%w: %w", errNoKeyFile, err)
		}
		return keyRead{}, err
	}
	defer func() { _ = f.Close() }()
	b, err := filesafe.ReadBoundedFile(ctx, f, maxKeyFileBytes)
	if err != nil {
		// The descriptor's name is the derived path of the file in Dir.
		return keyRead{}, filesafe.ReduceOSError(err)
	}
	reach, refused := checkKeyFile(f)
	if refused != nil && !errors.Is(refused, filesafe.ErrNotOwned) && !errors.Is(refused, filesafe.ErrNotRegular) {
		// A failed descriptor stat names the file's derived path in Dir.
		refused = filesafe.ReduceOSError(refused)
	}
	return keyRead{b: b, reach: reach, refused: refused}, nil
}

// read is readRaw with the policy applied: a file another uid owns is
// refused, and one that everybody can reach, or whose reach cannot be shown,
// is read and logged.
func (d *keyDir) read(ctx context.Context, name string) ([]byte, error) {
	r, err := d.readRaw(ctx, name)
	if err != nil {
		return nil, err
	}
	if r.refused != nil {
		return nil, r.refused
	}
	if r.reach != nil && (r.reach.Kind == filesafe.ReachUnproven || r.reach.Principals&(filesafe.PrincipalEveryone|filesafe.PrincipalOtherBits) != 0) {
		orDefault(d.logger).Warn(msgFileReachable, "file", name, "reach", r.reach.String(),
			"detail", "run chmod go= on it, or move it to a disk that keeps file modes")
	}
	return r.b, nil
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
	return writeKeyFile(ctx, d.root, leafFileName, b, d.logger)
}
