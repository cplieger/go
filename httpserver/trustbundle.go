package httpserver

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/go/filesafe"
)

const (
	bundleFileMode os.FileMode = 0o644
	bundleDirMode  os.FileMode = 0o755
	maxBundleBytes             = 64 << 10
)

// resolveBundle creates the bundle's directory (makeBundleDir), resolves the
// bundle path and refuses one naming a key file in the directory root holds,
// or a name a refused key file is moved to, through any spelling, letter
// case, symlinked parent or second mount of it. The bundle's own name is not
// resolved: the write refuses a symlink there.
func resolveBundle(root *os.Root, bundle string) (string, error) {
	dirInfo, err := root.Stat(".")
	if err != nil {
		return "", fsError("httpserver: CertConfig.Dir cannot be resolved", err)
	}
	abs, err := filepath.Abs(bundle)
	if err != nil {
		return "", fsError("httpserver: CertConfig.TrustBundleFile cannot be resolved", err)
	}
	if mkErr := makeBundleDir(filepath.Dir(abs)); mkErr != nil {
		return "", mkErr
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	var parentInfo os.FileInfo
	if err == nil {
		parentInfo, err = os.Stat(parent)
	}
	if err != nil {
		return "", fsError("httpserver: the directory of CertConfig.TrustBundleFile cannot be resolved", err)
	}
	base := filepath.Base(abs)
	if os.SameFile(dirInfo, parentInfo) {
		for _, name := range []string{rootFileName, candidateFileName, leafFileName} {
			if strings.EqualFold(base, name) || hasPrefixFold(base, name+".refused-") {
				return "", fmt.Errorf("httpserver: CertConfig.TrustBundleFile names the key file %s in CertConfig.Dir", name)
			}
		}
	}
	return filepath.Join(parent, base), nil
}

// makeBundleDir creates dir at bundleDirMode when it is absent and its parent
// exists. os.Mkdir follows no symlink, so a dangling link there is left for
// resolveBundle to refuse, as is a missing parent.
func makeBundleDir(dir string) error {
	err := os.Mkdir(dir, bundleDirMode)
	switch {
	case errors.Is(err, fs.ErrExist), errors.Is(err, fs.ErrNotExist):
		return nil
	case err == nil:
		// The umask can narrow the mode, and every client reads the bundle.
		err = os.Chmod(dir, bundleDirMode)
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

// projectBundle brings the trust bundle to the root file's certificate, then
// the candidate's when one loads and differs, rewriting it only when its
// certificates or their order differ.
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
var writeBundle = func(ctx context.Context, path string, b []byte, log *slog.Logger) error {
	_, err := filesafe.WriteFile(ctx, path, b, filesafe.WithDataMode(bundleFileMode), filesafe.WithLogger(log))
	return err
}

// bundleHolds reports whether the bundle is a regular file holding exactly
// want's certificates, in order, and nothing else.
func (c *Certs) bundleHolds(ctx context.Context, want []*certPair) bool {
	f, _, err := filesafe.OpenRegularNoFollow(c.bundle)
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
		if blk.Type != pemCertificate {
			return false
		}
		got = append(got, blk.Bytes)
	}
	return strings.TrimSpace(string(b)) == "" && slices.EqualFunc(got, want, func(der []byte, p *certPair) bool {
		return fingerprint(der) == fingerprint(p.cert.Raw)
	})
}
