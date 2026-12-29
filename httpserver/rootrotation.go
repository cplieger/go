package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

const (
	msgRootStaged    = "httpserver: TLS root staged"
	msgRootActivated = "httpserver: TLS root activated"
)

// stopAfterRootCommit makes ActivateRoot return right after it writes the
// root file, so tests can reach the committed-but-unpublished state.
var stopAfterRootCommit bool

// StageRoot creates a successor root beside the live one, writes it as the
// candidate root file and adds it to the trust bundle, returning its
// fingerprint; the live root keeps signing. Called again while a candidate is
// staged, it returns that candidate and repairs the bundle. A refusal is a
// *RootRefusalError carrying the fingerprints its state names.
func (c *Certs) StageRoot() (candidate [sha256.Size]byte, err error) {
	ctx := context.Background()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() {
		return candidate, errClosed
	}
	st, g, err := c.rotationState(ctx)
	if err != nil {
		return candidate, err
	}
	staged := st.candidate == candidateLoads && st.candFP != st.rootFP
	switch {
	case st.rootFP != g && staged:
		return candidate, &RootRefusalError{RootFile: st.rootFP, Live: g, reason: RootStatesDisagree}
	case st.rootFP != g:
		return candidate, &RootRefusalError{RootFile: st.rootFP, Live: g, reason: RootFileNotLive}
	}
	switch {
	case staged:
		return st.candFP, c.projectBundle(ctx, &st)
	case st.candidate == candidateLoads:
		if rerr := filesafe.RemoveFileInRoot(c.dir.root, candidateFileName); rerr != nil {
			return candidate, rerr
		}
	}
	cand, err := newRoot(c.rand, c.clock.now(), c.fixedName)
	if err != nil {
		return candidate, err
	}
	if err := c.dir.commit(ctx, candidateFileName, cand, nil); err != nil {
		return candidate, err
	}
	st.cand, st.candFP, st.candidate = cand, fingerprint(cand.cert.Raw), candidateLoads
	c.logger.Info(msgRootStaged, "root_fingerprint", hex.EncodeToString(st.candFP[:]))
	return st.candFP, c.projectBundle(ctx, &st)
}

// ActivateRoot makes the staged candidate whose fingerprint is candidate the
// live root: it writes it over the root file, serves a serving certificate
// it signed from the next connection, removes the candidate root file and
// leaves it alone in the trust bundle. Given the live root's fingerprint it
// completes an earlier activation's remaining steps. It returns nil only once
// every step is done; a refusal is a *RootRefusalError.
func (c *Certs) ActivateRoot(candidate [sha256.Size]byte) error {
	ctx := context.Background()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() {
		return errClosed
	}
	st, g, err := c.rotationState(ctx)
	if err != nil {
		return err
	}
	staged := st.candidate == candidateLoads && st.candFP != st.rootFP
	switch {
	case st.rootFP != g && staged:
		return &RootRefusalError{RootFile: st.rootFP, Live: g, Candidate: st.candFP, Given: candidate, reason: RootStatesDisagree}
	case staged && candidate != st.candFP:
		return &RootRefusalError{Candidate: st.candFP, Given: candidate, reason: RootFingerprintNotStaged}
	case staged:
		return c.activate(ctx, &st, st.cand)
	case candidate != st.rootFP && st.rootFP != g:
		return &RootRefusalError{RootFile: st.rootFP, Live: g, Given: candidate, reason: RootFileNotLive}
	case candidate != st.rootFP:
		return &RootRefusalError{RootFile: st.rootFP, Given: candidate, reason: RootFingerprintUnknown}
	case st.rootFP != g:
		return c.activate(ctx, &st, st.root)
	}
	return c.finishActivation(ctx, nil, c.writeLeafIfStale(ctx))
}

// rotationState reads the state table's keys, refusing while the root file
// or the candidate root file does not load.
func (c *Certs) rotationState(ctx context.Context) (rootState, [sha256.Size]byte, error) {
	st := c.dir.readState(ctx)
	g := fingerprint(c.gen.Load().root.cert.Raw)
	switch {
	case st.rootAbsent || st.rootErr != nil:
		return st, g, &RootRefusalError{file: new(rootFileName), cause: holdCause(st.rootErr), reason: RootFileUnreadable}
	case st.candidate == candidateUnreadable:
		c.factsMu.Lock()
		if c.facts.candidateInvalid.IsZero() {
			c.facts.candidateInvalid = utcSecond(c.clock.now())
		}
		c.factsMu.Unlock()
		return st, g, &RootRefusalError{file: new(candidateFileName), cause: holdCause(st.candErr), reason: RootCandidateUnreadable}
	}
	c.factsMu.Lock()
	c.facts.candidateInvalid = time.Time{}
	c.factsMu.Unlock()
	return st, g, nil
}

// activate publishes a generation signed by next. When next is the staged
// candidate it is first written over the root file, the commit point; when
// it is the root file's own pair, a root committed by an earlier call, the
// write is skipped.
func (c *Certs) activate(ctx context.Context, st *rootState, next *certPair) error {
	now := c.clock.now()
	g := c.gen.Load()
	leaf, err := newLeaf(c.rand, now, next, c.fixedName, g.auth)
	if err != nil {
		return err
	}
	if next == st.cand {
		if err := c.dir.commit(ctx, rootFileName, next, &st.rootFP); err != nil {
			if rr, ok := errors.AsType[*RootRefusalError](err); ok {
				rr.RootFile = st.rootFP
			}
			return err
		}
		if stopAfterRootCommit {
			return nil
		}
	}
	werr := c.dir.writeLeaf(ctx, leaf)
	c.gen.Store(newGeneration(g.auth, next, leaf, g.gates))
	c.windowMarked, c.retryAt = false, time.Time{}
	c.recovered(&c.facts.reissue, now, msgReissueOK)
	fp := fingerprint(next.cert.Raw)
	attrs := []any{"root_fingerprint", hex.EncodeToString(fp[:])}
	if opens := finalWindowOpens(g.root); !now.Before(opens) {
		attrs = append(attrs, "final_window_seconds", int64(now.Sub(opens)/time.Second))
	}
	c.logger.Info(msgRootActivated, attrs...)
	select {
	case c.rearm <- struct{}{}:
	default:
	}
	return c.finishActivation(ctx, next, werr)
}

// writeLeafIfStale writes the live leaf to the leaf file unless the file
// already holds it.
func (c *Certs) writeLeafIfStale(ctx context.Context) error {
	leaf := c.gen.Load().leaf
	if p, err := c.dir.load(ctx, leafFileName); err == nil && fingerprint(p.cert.Raw) == fingerprint(leaf.cert.Raw) {
		return nil
	}
	return c.dir.writeLeaf(ctx, leaf)
}

// finishActivation records the leaf file's write, removes the candidate root
// file, which now holds the root file's certificate, and brings the bundle
// to the live root alone. Every failure here rolls forward.
func (c *Certs) finishActivation(ctx context.Context, root *certPair, werr error) error {
	now := c.clock.now()
	if werr != nil {
		c.failed(&c.facts.leafFile, now, msgLeafUnwritten, werr)
	} else {
		c.recovered(&c.facts.leafFile, now, msgLeafWritten)
	}
	if root == nil {
		root = c.gen.Load().root
	}
	rerr := filesafe.RemoveFileInRoot(c.dir.root, candidateFileName)
	if errors.Is(rerr, fs.ErrNotExist) {
		rerr = nil
	}
	berr := c.projectBundle(ctx, &rootState{root: root, rootFP: fingerprint(root.cert.Raw)})
	return errors.Join(werr, rerr, berr)
}
