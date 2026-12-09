package scheduler

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestStampLastRunNeverAfterNow pins LastRun's contract across record
// presence, outcome, time (past and future) and both policies: zero exactly
// when no run qualifies, the record's time when it is not after now, and never
// a time after now.
func TestStampLastRunNeverAfterNow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var iteration int

	rapid.Check(t, func(t *rapid.T) {
		iteration++
		policy := rapid.SampledFrom([]FailurePolicy{RetryFailed, CountFailed}).Draw(t, "policy")
		path := filepath.Join(dir, fmt.Sprintf("last-run-%d", iteration))

		recorded := rapid.Bool().Draw(t, "recorded")
		ok := rapid.Bool().Draw(t, "ok")
		age := time.Duration(rapid.Int64Range(-int64(48*time.Hour), int64(48*time.Hour)).Draw(t, "age"))
		at := time.Now().Add(-age).Round(0)
		if recorded {
			outcome := "failed"
			if ok {
				outcome = "ok"
			}
			line := at.UTC().Format(time.RFC3339Nano) + " " + outcome + "\n"
			if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
				t.Fatalf("seeding stamp file: %v", err)
			}
		}

		before := time.Now()
		got := NewStamp(path).LastRun(policy)
		after := time.Now()

		qualifies := recorded && (ok || policy == CountFailed)
		switch {
		case !qualifies:
			if !got.IsZero() {
				t.Fatalf("LastRun(%d) = %s, want zero when no run qualifies", policy, got)
			}
		case got.After(after):
			t.Fatalf("LastRun(%d) = %s, after now %s", policy, got, after)
		case !at.After(before) && !got.Equal(at):
			t.Fatalf("LastRun(%d) = %s, want the record's %s", policy, got, at)
		case at.After(after) && got.Before(before):
			t.Fatalf("LastRun(%d) = %s for a future record, want now (%s to %s)", policy, got, before, after)
		}
	})
}
