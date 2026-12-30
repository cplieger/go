package httpserver

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

const (
	msgReissued      = "httpserver: TLS serving certificate re-issued"
	msgReissueFailed = "httpserver: TLS serving certificate re-issue failed"
	msgReissueOK     = "httpserver: TLS serving certificate re-issue recovered"
	msgLeafUnwritten = "httpserver: TLS serving certificate file not written"
	msgLeafWritten   = "httpserver: TLS serving certificate file written again"
	msgFinalWindow   = "httpserver: TLS root entered its final window"
)

// run is the renewal loop. It keeps three deadlines: the leaf's renewal window
// opening (or the retry after a failure), which recurs, the root's final
// window opening, armed until the warning transition is made, and the next look at
// the files of a certificate from outside.
func (c *Certs) run(ctx context.Context) {
	defer close(c.done)
	for {
		leafAt, rootAt, lookAt, armRoot, ok := c.deadlines()
		if !ok {
			return
		}
		leafC, stopLeaf := c.clock.timer(leafAt)
		var rootC <-chan time.Time
		stopRoot := func() bool { return false }
		if armRoot {
			rootC, stopRoot = c.clock.timer(rootAt)
		}
		var lookC <-chan time.Time
		stopLook := func() bool { return false }
		if !lookAt.IsZero() {
			lookC, stopLook = c.clock.timer(lookAt)
		}
		select {
		case <-ctx.Done():
			ok = false
		case <-c.rearm:
		case <-leafC:
			ok = c.renew(ctx)
		case <-rootC:
			ok = c.wake()
		case <-lookC:
			ok = c.look(ctx)
		}
		stopLeaf()
		stopRoot()
		stopLook()
		if !ok {
			return
		}
	}
}

// deadlines reads the next wake-ups from the live generation; ok is false
// once the store is closed.
func (c *Certs) deadlines() (leafAt, rootAt, lookAt time.Time, armRoot, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() {
		return leafAt, rootAt, lookAt, false, false
	}
	g := c.gen.Load()
	leafAt = c.retryAt
	if leafAt.IsZero() {
		leafAt = g.leaf.cert.NotAfter.Add(-leafRenewWindow)
	}
	c.checkFinalWindow()
	return leafAt, finalWindowOpens(g.root), c.outside.lookAt, !c.windowMarked, true
}

// renew re-issues the live generation's leaf. Its commit point is the
// pointer store; the leaf file is a projection of it.
func (c *Certs) renew(ctx context.Context) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() {
		return false
	}
	now := c.clock.now()
	g := c.gen.Load()
	leaf, err := newLeaf(c.rand, now, g.root, c.fixedName, g.auth)
	if err != nil {
		c.retryAt = now.Add(reissueRetry)
		c.failed(&c.facts.reissue, now, msgReissueFailed, err)
		return true
	}
	c.gen.Store(newGeneration(g.auth, g.root, leaf, g.gates))
	c.afterPublish(now, c.dir.writeLeaf(ctx, leaf), "renewal_window")
	return true
}

// wake is the root deadline: the warning transition, made once.
func (c *Certs) wake() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() {
		return false
	}
	c.checkFinalWindow()
	return true
}

// afterPublish follows a publication's pointer store: the leaf file's
// condition, the end of a re-issue failure, and the re-issue line. The
// caller holds mu.
func (c *Certs) afterPublish(now time.Time, werr error, reason string) {
	if werr != nil {
		c.failed(&c.facts.leafFile, now, msgLeafUnwritten, werr)
	} else {
		c.recovered(&c.facts.leafFile, now, msgLeafWritten)
	}
	c.recovered(&c.facts.reissue, now, msgReissueOK)
	c.retryAt = time.Time{}
	c.logger.Info(msgReissued, "reason", reason)
}

// checkFinalWindow makes the one warning transition per live root, once the
// root is inside its final window. The caller holds mu, or is start.
func (c *Certs) checkFinalWindow() {
	root := c.gen.Load().root
	if c.windowMarked || c.clock.now().Before(finalWindowOpens(root)) {
		return
	}
	c.windowMarked = true
	fp := fingerprint(root.cert.Raw)
	c.logger.Warn(msgFinalWindow, "not_after", root.cert.NotAfter.UTC().Format(time.RFC3339),
		"root_fingerprint", hex.EncodeToString(fp[:]))
}

// failed records a standing failure, logging it only when it starts or its
// class changes, so a retry every 10 minutes is one line.
func (c *Certs) failed(s *standing, now time.Time, msg string, err error) {
	class := failureClass(err)
	c.factsMu.Lock()
	log := s.since.IsZero() || s.class != class
	if s.since.IsZero() {
		s.since = utcSecond(now)
	}
	s.class = class
	c.factsMu.Unlock()
	if log {
		c.logger.Warn(msg, "error", err)
	}
}

// recovered ends a standing failure, logging how long it lasted.
func (c *Certs) recovered(s *standing, now time.Time, msg string) {
	c.factsMu.Lock()
	since := s.since
	*s = standing{}
	c.factsMu.Unlock()
	if !since.IsZero() {
		c.logger.Info(msg, "failed_seconds", int64(now.Sub(since)/time.Second))
	}
}

// failureClass is a write's phase, or the innermost error's type.
func failureClass(err error) string {
	if we, ok := errors.AsType[*filesafe.WriteError](err); ok {
		return we.Phase.String()
	}
	for u := errors.Unwrap(err); u != nil; u = errors.Unwrap(err) {
		err = u
	}
	return fmt.Sprintf("%T", err)
}
