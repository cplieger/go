package httpserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/cplieger/go/filesafe"
)

// renameAside is the move of a refused file to its sibling; tests swap it to
// fail the move.
var renameAside = func(root *os.Root, name, sibling string) error { return root.Rename(name, sibling) }

// unreadableSuffix is 16 random bytes as hex; tests swap it to draw a taken
// name.
var unreadableSuffix = func() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return hex.EncodeToString(b[:])
}

// commit writes p at name as a commit point: the creation, the stage or the
// activation. prev is the fingerprint name held before, nil when it held
// nothing. nil means p is at name. Any error means p is not known to be
// there: a found file that would otherwise be adopted is moved aside, and
// under RootKeyFileNotMoved or an error matching filesafe.ErrRaced what name
// holds is unknown. The caller's save lock makes the read-back conclusive
// against this store only, not another writer.
func (d *keyDir) commit(ctx context.Context, name string, p *certPair, prev *[sha256.Size]byte) error {
	b, err := p.encode()
	if err != nil {
		return err
	}
	werr := writeKeyFile(ctx, d.root, name, b, d.logger)
	// Only the rename can fail after taking effect; every earlier phase left
	// name untouched.
	var we *filesafe.WriteError
	if werr == nil || !errors.As(werr, &we) || we.Phase != filesafe.PhaseRename {
		return werr
	}
	return d.readBack(ctx, name, fingerprint(p.cert.Raw), prev, werr)
}

// readBack decides a rename error by what name holds: the intended pair
// (committed), the previous one or nothing (not committed), or anything else,
// which is moved aside. A read whose lookup raced decides nothing.
func (d *keyDir) readBack(ctx context.Context, name string, intended [sha256.Size]byte, prev *[sha256.Size]byte, werr error) error {
	r, err := d.readRaw(ctx, name)
	switch {
	case errors.Is(err, errNoKeyFile):
		return werr
	case errors.Is(err, filesafe.ErrRaced):
		return errors.Join(werr, err)
	}
	why := err
	if why == nil {
		why = r.refused
	}
	var found [sha256.Size]byte
	loaded := false
	if why == nil {
		var pair *certPair
		if pair, why = decodePair(r.b); why == nil {
			found, loaded = fingerprint(pair.cert.Raw), true
		}
	}
	switch {
	case loaded && found == intended:
		orDefault(d.logger).Warn("httpserver: a key file write reported an error after it took effect",
			"file", name, "phase", filesafe.PhaseRename.String(), "error", werr)
		return nil
	case loaded && prev != nil && found == *prev:
		return werr
	}
	if why != nil {
		werr = errors.Join(werr, why)
	}
	return d.moveAside(name, r.b, err == nil, intended, found, loaded, werr)
}

// moveAside renames a refused file to a sibling named for its certificate's
// fingerprint, or for its bytes' SHA-256 when it does not load; a sibling of
// that name holds the same certificate or bytes, so replacing it loses
// nothing. A file that cannot be read has no content to name it for, so its
// sibling is a random name no entry holds.
func (d *keyDir) moveAside(name string, b []byte, readable bool, intended, found [sha256.Size]byte, loaded bool, werr error) error {
	rr := &RootRefusalError{Intended: intended, file: new(name), reason: RootKeyFileMovedAside}
	var mverr error
	switch {
	case loaded:
		rr.file, rr.Found = nil, found
		rr.sibling = new(name + ".refused-" + hex.EncodeToString(found[:]))
	case readable:
		sum := sha256.Sum256(b)
		rr.sibling = new(name + ".refused-unloadable-" + hex.EncodeToString(sum[:]))
	default:
		var sibling string
		sibling, mverr = d.freeSibling(name + ".refused-unreadable-")
		rr.sibling = &sibling
	}
	log := orDefault(d.logger)
	if mverr == nil {
		mverr = filesafe.ReduceOSError(renameAside(d.root, name, rr.Sibling()))
		// A rename error does not prove the move failed; the name decides.
		if _, err := d.root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			_, serr := filesafe.SyncDirInRoot(d.root, ".", filesafe.WithLogger(d.logger))
			rr.cause = holdCause(errors.Join(werr, serr))
			log.Warn("httpserver: a key file found after a commit write was moved aside",
				"file", name, "sibling", rr.Sibling(), "intended", hex.EncodeToString(intended[:]), "found", foundValue(rr), "error", rr.Unwrap())
			return rr
		}
	}
	rr.reason, rr.sibling = RootKeyFileNotMoved, nil
	rr.cause = holdCause(errors.Join(werr, mverr))
	log.Warn("httpserver: a key file found after a commit write could not be moved aside",
		"file", name, "intended", hex.EncodeToString(intended[:]), "found", foundValue(rr), "error", rr.Unwrap())
	return rr
}

// freeSibling is prefix and a suffix no entry holds, drawn at most twice. A
// rename replaces an entry at its target, so the name is checked first; the
// caller's save lock keeps it free until the rename.
func (d *keyDir) freeSibling(prefix string) (string, error) {
	for range 2 {
		s := prefix + unreadableSuffix()
		_, err := d.root.Lstat(s)
		if errors.Is(err, fs.ErrNotExist) {
			return s, nil
		}
		if err != nil {
			return "", filesafe.ReduceOSError(err)
		}
	}
	return "", fmt.Errorf("httpserver: both drawn sibling names are taken: %w", fs.ErrExist)
}

// foundValue is the found fingerprint, or "unloadable" for a file that does
// not load.
func foundValue(rr *RootRefusalError) string {
	if rr.file != nil {
		return "unloadable"
	}
	return hex.EncodeToString(rr.Found[:])
}
