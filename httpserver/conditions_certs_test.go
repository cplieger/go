//go:build unix

package httpserver

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
)

// All four certificate conditions at once, from a store started off a whole
// second in another zone, each derived from Facts and held to its code.
func TestConditionsFromCertFactsPassCheck(t *testing.T) {
	f := newCertsFixture(t)
	first, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	notAfter := first.RootExpiry()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	putFile(t, f.keys, candidateFileName, []byte("corrupt"), 0o600)
	start := notAfter.Add(-89*24*time.Hour + 123456789*time.Nanosecond).In(time.FixedZone("x", 3600))
	f.clock = newFakeClock(start)
	c := f.mustOpen(t)
	due := leafDue(t, c)
	f.clock.waitArmed(t, due)
	failLeafWrites(t)
	a, _ := NewAuthorities([]string{"https://app.example"}, nil)
	if err := c.Save(a, func() error { return nil }); err == nil {
		t.Fatal("Save: nil, want the leaf-file error")
	}
	setRand(t, c, failingReader{})
	due = leafDue(t, c)
	f.clock.advanceTo(due)
	f.clock.waitArmed(t, due.Add(reissueRetry))

	facts := c.Facts()
	expiring := condition(t, "tls_root_expiring", "", facts.RootFinalWindowSince)
	expiring.Facts.SetInstant("not_after_at", facts.RootNotAfter)
	expiring.Facts.SetText("root_fingerprint", health.Text(hex.EncodeToString(facts.RootFingerprint[:])))
	checkConditions(t,
		expiring,
		condition(t, "tls_reissue_failed", "", facts.ReissueFailedSince),
		condition(t, "tls_leaf_file_unwritten", "", facts.LeafFileUnwrittenSince),
		condition(t, "tls_candidate_root_invalid", "", facts.CandidateInvalidSince),
	)
}
