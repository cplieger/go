package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"

	"github.com/cplieger/go/filesafe"
)

// renameAside is the move of a refused file to its sibling; tests swap it to
// fail the move.
var renameAside = func(root *os.Root, name, sibling string) error { return root.Rename(name, sibling) }

// commit writes p at name as a commit point: the creation, the stage or the
// activation. prev is the fingerprint name held before, nil when it held
// nothing. nil means p is at name. An error means it is not, and a found
// file that would otherwise be adopted has been moved aside. The caller holds
// the save lock, so the read-back after a rename error is conclusive.
func (d *keyDir) commit(ctx context.Context, name string, p *certPair, prev *[sha256.Size]byte) error {
	b, err := p.encode()
	if err != nil {
		return err
	}
	werr := writeKeyFile(ctx, d.root, name, b)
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
// which is moved aside.
func (d *keyDir) readBack(ctx context.Context, name string, intended [sha256.Size]byte, prev *[sha256.Size]byte, werr error) error {
	b, fi, err := d.readRaw(ctx, name)
	if errors.Is(err, fs.ErrNotExist) {
		return werr
	}
	var found [sha256.Size]byte
	loaded := false
	if err == nil && checkKeyFile(name, fi, os.Geteuid()) == nil {
		if pair, perr := decodePair(b); perr == nil {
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
	return d.moveAside(name, b, intended, found, loaded, werr)
}

// moveAside renames a refused file to a sibling named for its certificate's
// fingerprint, or for its bytes' SHA-256 when it does not load. A sibling of
// that name holds the same certificate or bytes, so replacing it loses
// nothing. A non-regular entry reads as no bytes.
func (d *keyDir) moveAside(name string, b []byte, intended, found [sha256.Size]byte, loaded bool, werr error) error {
	rr := &RootRefusalError{Intended: intended, kind: refusalMovedAside}
	if loaded {
		rr.Found = found
		rr.Sibling = name + ".refused-" + hex.EncodeToString(found[:])
	} else {
		sum := sha256.Sum256(b)
		rr.File = name
		rr.Sibling = name + ".refused-unloadable-" + hex.EncodeToString(sum[:])
	}
	log := orDefault(d.logger)
	mverr := renameAside(d.root, name, rr.Sibling)
	// A rename error does not prove the move failed; the name decides.
	if _, err := d.root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		_, serr := filesafe.SyncDirInRoot(d.root, ".")
		rr.Err = errors.Join(werr, serr)
		log.Warn("httpserver: a key file found after a commit write was moved aside",
			"file", name, "sibling", rr.Sibling, "intended", hex.EncodeToString(intended[:]), "found", foundValue(rr), "error", rr.Err)
		return rr
	}
	rr.kind, rr.Sibling = refusalNotMoved, ""
	rr.Err = errors.Join(werr, mverr)
	log.Warn("httpserver: a key file found after a commit write could not be moved aside",
		"file", name, "intended", hex.EncodeToString(intended[:]), "found", foundValue(rr), "error", rr.Err)
	return rr
}

// foundValue is the found fingerprint, or "unloadable" for a file that does
// not load.
func foundValue(rr *RootRefusalError) string {
	if rr.File != "" {
		return "unloadable"
	}
	return hex.EncodeToString(rr.Found[:])
}
