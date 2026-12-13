//go:build unix

package httpserver

import (
	"crypto/rand"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"
)

const reissueRetryCount = 3

func TestRenewalReissuesOnceAtTheWindowOpening(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	due := leafDue(t, c)
	if want := f.clock.now().Truncate(time.Second).Add(leafLifetime - leafRenewWindow); !due.Equal(want) {
		t.Fatalf("leaf window opens %v, want %v", due, want)
	}
	f.clock.waitArmed(t, due)
	fp := c.ServingFingerprint()
	f.clock.advanceTo(due.Add(-time.Second))
	if !f.clock.isArmed(due) || c.ServingFingerprint() != fp {
		t.Fatal("the loop woke before the window opened")
	}
	f.clock.advance(time.Second)
	f.clock.waitArmed(t, due.Add(leafLifetime-leafRenewWindow))
	if c.ServingFingerprint() == fp {
		t.Error("the window opened and nothing was re-issued")
	}
	if got := f.pair(t, leafFileName); fingerprint(got.cert.Raw) != c.ServingFingerprint() {
		t.Error("the leaf file is not the renewed leaf")
	}
	if n := f.logs.countWith(msgReissued, "reason=renewal_window"); n != 1 {
		t.Errorf("%d renewal re-issue lines, want 1:\n%s", n, f.logs)
	}
}

func TestRenewalRetriesEveryTenMinutesAndLogsTheStandingState(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	due := leafDue(t, c)
	f.clock.waitArmed(t, due)
	fp := c.ServingFingerprint()
	setRand(t, c, failingReader{})
	f.clock.advanceTo(due)
	at := due
	for range reissueRetryCount {
		at = at.Add(reissueRetry)
		f.clock.waitArmed(t, at)
		if c.ServingFingerprint() != fp {
			t.Fatal("a failed re-issue changed the served leaf")
		}
		if got := c.Facts().ReissueFailedSince; !got.Equal(due) {
			t.Errorf("ReissueFailedSince %v, want the first failure %v", got, due)
		}
		f.clock.advance(reissueRetry - time.Second)
		if !f.clock.isArmed(at) {
			t.Fatal("the retry fired before 10 minutes")
		}
		if at.Sub(due) < reissueRetryCount*reissueRetry {
			f.clock.advance(time.Second)
		}
	}
	c.mu.Lock()
	c.rand = rand.Reader
	c.mu.Unlock()
	f.clock.advance(time.Second)
	f.clock.waitArmed(t, at.Add(leafLifetime-leafRenewWindow))
	if c.ServingFingerprint() == fp || !c.Facts().ReissueFailedSince.IsZero() {
		t.Error("the recovery did not publish and clear the condition")
	}
	if n := f.logs.count(msgReissueFailed); n != 1 {
		t.Errorf("%d failure lines over %d failures, want 1:\n%s", n, reissueRetryCount, f.logs)
	}
	if n := f.logs.count(msgReissueOK); n != 1 {
		t.Errorf("%d recovery lines, want 1:\n%s", n, f.logs)
	}
	want := regexp.MustCompile(`failed_seconds=` + "1800" + `\b`)
	if !want.MatchString(f.logs.String()) {
		t.Errorf("the recovery line does not carry failed_seconds=1800:\n%s", f.logs)
	}
}

func TestRenewalWhoseLeafFileFailsKeepsTheRenewedLeaf(t *testing.T) {
	f := newCertsFixture(t)
	c, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	due := leafDue(t, c)
	f.clock.waitArmed(t, due)
	fp := c.ServingFingerprint()
	restore := writeKeyFile
	failLeafWrites(t)
	f.clock.advanceTo(due)
	f.clock.waitArmed(t, due.Add(leafLifetime-leafRenewWindow))
	if c.ServingFingerprint() == fp {
		t.Fatal("the renewed leaf is not live")
	}
	if got := c.Facts().LeafFileUnwrittenSince; !got.Equal(due) {
		t.Errorf("LeafFileUnwrittenSince %v, want %v", got, due)
	}
	if n := f.logs.count(msgLeafUnwritten); n != 1 {
		t.Errorf("%d unwritten lines, want 1:\n%s", n, f.logs)
	}
	setRand(t, c, failingReader{})
	f.clock.advanceTo(due.Add(leafLifetime - leafRenewWindow))
	f.clock.waitArmed(t, due.Add(leafLifetime-leafRenewWindow+reissueRetry))
	if got := c.Facts(); got.ReissueFailedSince.IsZero() || got.LeafFileUnwrittenSince.IsZero() {
		t.Errorf("Facts %+v, want both a re-issue failure and an unwritten file", got)
	}
	writeKeyFile = restore
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	f.mustOpen(t)
	root, leaf := f.pair(t, rootFileName), f.pair(t, leafFileName)
	if err := leaf.cert.CheckSignatureFrom(root.cert); err != nil {
		t.Errorf("the restart left no leaf signed by the root: %v", err)
	}
}

func TestRenewalCarriesTheGatesOver(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	builds := 0
	i, err := c.register(func(a *Authorities) (http.Handler, error) {
		builds++
		return &taggedHandler{a: a}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h := c.gen.Load().gate(i)
	due := leafDue(t, c)
	f.clock.waitArmed(t, due)
	f.clock.advanceTo(due)
	f.clock.waitArmed(t, due.Add(leafLifetime-leafRenewWindow))
	c.mu.Lock()
	got := c.gen.Load().gate(i)
	c.mu.Unlock()
	if got != h || builds != 1 {
		t.Errorf("the renewal rebuilt the gate (%d builds)", builds)
	}
}

func TestRootFinalWindowTransitionsOnce(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	open := c.RootExpiry().Add(-rootFinalWindow)
	f.clock.waitArmed(t, leafDue(t, c))
	f.clock.advanceTo(open.Add(-time.Second))
	f.clock.waitArmed(t, open.Add(-time.Second).Add(leafLifetime-leafRenewWindow))
	if c.RootFinalWindow() || !c.Facts().RootFinalWindowSince.IsZero() {
		t.Fatal("RootFinalWindow is true before the window")
	}
	f.clock.advance(time.Second)
	next := leafDue(t, c)
	f.clock.waitArmed(t, next)
	if !c.RootFinalWindow() {
		t.Error("RootFinalWindow is false at the window's first instant")
	}
	if got := c.Facts().RootFinalWindowSince; !got.Equal(open) {
		t.Errorf("RootFinalWindowSince %v, want %v", got, open)
	}
	for range 3 {
		f.clock.advanceTo(next)
		next = next.Add(leafLifetime - leafRenewWindow)
		f.clock.waitArmed(t, next)
	}
	if n := f.logs.count(msgFinalWindow); n != 1 {
		t.Errorf("%d final-window lines across three re-issues, want 1:\n%s", n, f.logs)
	}
}

func TestRootFinalWindowAtStart(t *testing.T) {
	f := newCertsFixture(t)
	c, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	notAfter := c.RootExpiry()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	f.clock = newFakeClock(notAfter.Add(-89 * 24 * time.Hour))
	c2 := f.mustOpen(t)
	if !c2.RootFinalWindow() {
		t.Error("a start 89 days before NotAfter reports RootFinalWindow false")
	}
	if n := f.logs.count(msgFinalWindow); n != 1 {
		t.Errorf("%d final-window lines at start, want 1:\n%s", n, f.logs)
	}
	got := c2.Facts()
	if !got.RootFinalWindowSince.Equal(notAfter.Add(-rootFinalWindow)) || !got.RootNotAfter.Equal(notAfter) {
		t.Errorf("Facts %+v, want the window from %v", got, notAfter.Add(-rootFinalWindow))
	}
	f.clock.waitArmed(t, leafDue(t, c2))
	if slices.Contains(f.clock.armedAll(), notAfter.Add(-rootFinalWindow)) {
		t.Error("a root deadline is armed for a window already open")
	}
}
