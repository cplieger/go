package httpserver

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/go/core/filesafe"
)

const (
	bundleFileMode os.FileMode = 0o644
	bundleDirMode  os.FileMode = 0o755
	maxBundleBytes             = 64 << 10
)

// bundleDir is the trust bundle's directory, opened once, and the bundle's
// name in it. Every bundle read and write goes through the handle, so a
// directory put at its path later cannot redirect one into CertConfig.Dir.
type bundleDir struct {
	root *os.Root
	name string
}

// openBundle answers the bundle's directory, created when absent. The
// bundle's own name is not resolved: the write refuses a symlink there.
func openBundle(keyRoot *os.Root, bundle string) (*bundleDir, error) {
	keyInfo, err := keyRoot.Stat(".")
	if err != nil {
		return nil, fsError("httpserver: CertConfig.Dir cannot be resolved", err)
	}
	abs, err := filepath.Abs(bundle)
	if err != nil {
		return nil, fsError("httpserver: CertConfig.TrustBundleFile cannot be resolved", err)
	}
	b := &bundleDir{name: filepath.Base(abs)}
	made, err := b.open(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	if err := b.admit(keyInfo, made); err != nil {
		_ = b.root.Close()
		return nil, err
	}
	return b, nil
}

// open sets b.root to dir and reports whether this start made it. A dir
// found opens through its path, links included, so its parent needs no read
// permission. An absent one is made through its parent's handle and opened
// through that handle with filesafe's pin, which refuses a link or a
// non-directory there and checks the directory's identity at its own looks;
// mkdir returns no identity, so admit checks the object pinned before any
// chmod.
func (b *bundleDir) open(dir string) (bool, error) {
	root, err := openDirRoot(dir)
	parentDir, name := filepath.Dir(dir), filepath.Base(dir)
	if err == nil || !errors.Is(err, fs.ErrNotExist) || parentDir == dir {
		b.root = root
		return false, resolveErr(err)
	}
	parent, err := openDirRoot(parentDir)
	if err != nil {
		return false, resolveErr(err)
	}
	defer func() { _ = parent.Close() }()
	switch merr := mkBundleDir(parent, name); {
	case merr == nil:
		if b.root, _, err = filesafe.OpenParentInRoot(parent, filepath.Join(name, b.name)); err != nil {
			return false, fmt.Errorf("httpserver: the directory of CertConfig.TrustBundleFile cannot be opened: %w", err)
		}
		return true, nil
	case !errors.Is(merr, fs.ErrExist):
		return false, fsError("httpserver: the directory of CertConfig.TrustBundleFile cannot be created", merr)
	}
	// Something is at the name that did not resolve, such as a dangling link.
	b.root, err = openDirRoot(dir)
	return false, resolveErr(err)
}

func resolveErr(err error) error {
	if err == nil {
		return nil
	}
	return fsError("httpserver: the directory of CertConfig.TrustBundleFile cannot be resolved", err)
}

// mkBundleDir creates name in parent at bundleDirMode; tests swap it to put
// another object at the name before the open.
var mkBundleDir = func(parent *os.Root, name string) error { return parent.Mkdir(name, bundleDirMode) }

// admit compares the handle with the key root's directory by the identity
// the system reports for each (os.SameFile), so any spelling, letter case or
// symlinked parent of Dir matches. A directory
// this start made that is the key root is refused before any chmod: the key
// root moved to the name is empty at a first start, and the chmod would
// widen it. A found one that is the key root refuses a bundle name that is a
// key file's or one a refused key file is moved to, in any letter case. A
// made directory then gets its mode (setMode).
func (b *bundleDir) admit(keyInfo os.FileInfo, made bool) error {
	info, err := b.root.Stat(".")
	if err != nil {
		return resolveErr(err)
	}
	if os.SameFile(keyInfo, info) {
		if made {
			return errBundleDirReplaced
		}
		for _, name := range []string{rootFileName, candidateFileName, leafFileName} {
			if strings.EqualFold(b.name, name) || hasPrefixFold(b.name, name+".refused-") {
				return fmt.Errorf("httpserver: CertConfig.TrustBundleFile names the key file %s in CertConfig.Dir", name)
			}
		}
	}
	if made {
		return b.setMode()
	}
	return nil
}

var errBundleDirReplaced = fmt.Errorf("httpserver: the directory of CertConfig.TrustBundleFile was replaced after its create: %w", filesafe.ErrRaced)

// setMode chmods the made directory to bundleDirMode through its descriptor:
// the umask can narrow the mode, and every client reads the bundle. It
// changes it only when it was just seen owned by the effective uid and
// holding no entry, so an object moved to the name after the create keeps
// its mode unless it is an empty directory of the process's own.
func (b *bundleDir) setMode() error {
	if _, err := filesafe.CheckDataDirInRoot(b.root, "."); err != nil {
		return fmt.Errorf("httpserver: the directory of CertConfig.TrustBundleFile cannot be created: %w", err)
	}
	f, err := b.root.Open(".")
	if err == nil {
		defer func() { _ = f.Close() }()
		if _, err = f.Readdirnames(1); err == nil {
			return errBundleDirReplaced
		}
		if errors.Is(err, io.EOF) {
			err = f.Chmod(bundleDirMode)
		}
	}
	if err != nil {
		return fsError("httpserver: the directory of CertConfig.TrustBundleFile cannot be created", err)
	}
	return nil
}

// hasPrefixFold counts the prefix in runes, not bytes: a fold can change a
// rune's byte length, as U+017F folds with "s".
func hasPrefixFold(s, prefix string) bool {
	n := utf8.RuneCountInString(prefix)
	for i := range s {
		if n == 0 {
			return strings.EqualFold(s[:i], prefix)
		}
		n--
	}
	return n == 0 && strings.EqualFold(s, prefix)
}

// projectBundle makes the trust bundle hold the root file's certificate,
// then the candidate's when one loads and differs.
func (c *Certs) projectBundle(ctx context.Context, st *rootState) error {
	want := []*certPair{st.root}
	if st.candidate == candidateLoads && st.candFP != st.rootFP {
		want = append(want, st.cand)
	}
	if c.bundleHolds(ctx, want) {
		return nil
	}
	var b []byte
	for _, p := range want {
		b = append(b, pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: p.cert.Raw})...)
	}
	return writeBundle(ctx, c.bundle, b, c.logger)
}

// writeBundle is every trust-bundle write; tests swap it to fail one. The
// bundle is public, so its reach is not logged.
var writeBundle = func(ctx context.Context, d *bundleDir, b []byte, log *slog.Logger) error {
	_, err := filesafe.WriteFileInRoot(ctx, d.root, d.name, b, filesafe.WithDataMode(bundleFileMode), filesafe.WithLogger(log))
	return err
}

// bundleHolds reports whether the bundle is a regular file whose PEM blocks
// are want's certificates, in order, with no PEM headers and nothing but
// white space after the last. pem.Decode skips text before a block, so text
// there is not checked. A block with headers is one Go's
// x509.CertPool.AppendCertsFromPEM skips, so the bundle is written again.
func (c *Certs) bundleHolds(ctx context.Context, want []*certPair) bool {
	f, _, err := filesafe.OpenRegularInRootNoFollow(c.bundle.root, c.bundle.name)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	b, err := filesafe.ReadBoundedFile(ctx, f, maxBundleBytes)
	if err != nil {
		return false
	}
	var got [][]byte
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			break
		}
		if blk.Type != pemCertificate || len(blk.Headers) != 0 {
			return false
		}
		got = append(got, blk.Bytes)
	}
	return strings.TrimSpace(string(b)) == "" && slices.EqualFunc(got, want, func(der []byte, p *certPair) bool {
		return fingerprint(der) == fingerprint(p.cert.Raw)
	})
}
