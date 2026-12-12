package httpserver

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
)

// candidateState is the candidate root file's key of the rotation state
// table: absent, present and not loading as a pair, or loading.
type candidateState int

const (
	candidateAbsent candidateState = iota
	candidateUnreadable
	candidateLoads
)

// rootState is the state table's keys as the key files hold them, read under
// the save lock: R (root, nil when rootErr is set or the file is absent) and
// the candidate. G is the live generation's, which the caller holds.
type rootState struct {
	rootErr    error
	candErr    error
	root       *certPair
	cand       *certPair
	rootFP     [sha256.Size]byte
	candFP     [sha256.Size]byte
	candidate  candidateState
	rootAbsent bool
}

// readState reads both root files. A root file that is absent sets
// rootAbsent; one that does not load sets rootErr.
func (d *keyDir) readState(ctx context.Context) rootState {
	var s rootState
	s.root, s.rootErr = d.load(ctx, rootFileName)
	switch {
	case s.rootErr == nil:
		s.rootFP = fingerprint(s.root.cert.Raw)
	case errors.Is(s.rootErr, fs.ErrNotExist):
		s.rootAbsent, s.rootErr = true, nil
	}
	if _, err := d.root.Lstat(candidateFileName); errors.Is(err, fs.ErrNotExist) {
		return s
	}
	s.cand, s.candErr = d.load(ctx, candidateFileName)
	if s.candErr != nil {
		s.candidate = candidateUnreadable
		return s
	}
	s.candidate, s.candFP = candidateLoads, fingerprint(s.cand.cert.Raw)
	return s
}
