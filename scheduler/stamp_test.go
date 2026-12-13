package scheduler

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/filesafe"
)

func stampPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "last-run")
}

// seedStamp writes a record directly in the stamp's file format, so tests
// control the recorded time (Record always stamps the current time).
func seedStamp(t *testing.T, path string, ts time.Time, outcome string) {
	t.Helper()
	line := ts.UTC().Format(time.RFC3339Nano) + " " + outcome + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatalf("seeding stamp file: %v", err)
	}
}

func TestStampRecordThenLast(t *testing.T) {
	t.Parallel()
	for _, ok := range []bool{true, false} {
		t.Run(fmt.Sprintf("ok=%v", ok), func(t *testing.T) {
			t.Parallel()
			s := NewStamp(stampPath(t))

			before := time.Now()
			if err := s.Record(ok); err != nil {
				t.Fatalf("Record(%v) = %v, want nil", ok, err)
			}

			rec, known := s.Last()
			if !known {
				t.Fatal("Last() after Record known = false, want true")
			}
			if rec.OK != ok {
				t.Errorf("Last().OK = %v, want %v", rec.OK, ok)
			}
			// The recorded time is written at Record, so it sits between the
			// pre-record timestamp and now (allowing a small clock slack).
			if rec.Time.Before(before.Add(-time.Second)) || rec.Time.After(time.Now().Add(time.Second)) {
				t.Errorf("Last().Time = %s, want near %s", rec.Time, before)
			}
		})
	}
}

func TestStampLastMissingFile(t *testing.T) {
	t.Parallel()
	rec, known := NewStamp(stampPath(t)).Last()
	if known {
		t.Error("Last(missing) known = true, want false")
	}
	if !rec.Time.IsZero() || rec.OK {
		t.Errorf("Last(missing) rec = %+v, want zero value", rec)
	}
}

func TestStampLastMalformed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
	}{
		{name: "empty", content: ""},
		{name: "garbage", content: "not-a-record\n"},
		{name: "time_only", content: "2026-09-02T12:00:00Z\n"},
		{name: "torn_outcome", content: "2026-09-02T12:00:00Z o\n"},
		{name: "unknown_outcome", content: "2026-09-02T12:00:00Z done\n"},
		{name: "extra_field", content: "2026-09-02T12:00:00Z ok trailing-junk\n"},
		{name: "bad_time", content: "yesterday ok\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "last-run")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("seeding stamp file: %v", err)
			}
			rec, known := NewStamp(path).Last()
			if known {
				t.Errorf("Last(%q) known = true, want false", tc.content)
			}
			if !rec.Time.IsZero() || rec.OK {
				t.Errorf("Last(%q) rec = %+v, want zero value", tc.content, rec)
			}
		})
	}
}

func TestStampLastUnreadablePath(t *testing.T) {
	t.Parallel()
	// Opening a directory succeeds but ReadAt fails with a non-EOF error, so
	// Last must report unknown rather than parse garbage.
	_, known := NewStamp(t.TempDir()).Last()
	if known {
		t.Error("Last(directory) known = true, want false")
	}
}

// TestStampLastPaddedFile pins that the fixed read buffer is a window, not a
// size requirement: trailing whitespace past the record still parses.
func TestStampLastPaddedFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "last-run")
	want := time.Date(2026, 9, 2, 10, 30, 0, 0, time.UTC)
	padded := want.Format(time.RFC3339Nano) + " ok\n   "
	if err := os.WriteFile(path, []byte(padded), 0o600); err != nil {
		t.Fatalf("seeding stamp file: %v", err)
	}

	rec, known := NewStamp(path).Last()
	if !known {
		t.Fatal("Last(padded) known = false, want true")
	}
	if !rec.Time.Equal(want) || !rec.OK {
		t.Errorf("Last(padded) rec = %+v, want {%s true}", rec, want)
	}
}

// TestStampRecordTruncatesStaleTail pins that a shorter record fully replaces
// a longer previous one instead of leaving a stale tail behind.
func TestStampRecordTruncatesStaleTail(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "last-run")
	seed := "2099-12-31T23:59:59.999999999Z failed leftover-stale-tail-bytes\n"
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		t.Fatalf("seeding stamp file: %v", err)
	}

	s := NewStamp(path)
	if err := s.Record(true); err != nil {
		t.Fatalf("Record over a longer record = %v, want nil", err)
	}

	rec, known := s.Last()
	if !known {
		t.Fatal("Last() after Record over a longer record: known = false, want true (stale tail not truncated)")
	}
	if !rec.OK {
		t.Error("Last().OK = false, want true (the fresh record)")
	}
	if d := time.Since(rec.Time); d < 0 || d > time.Minute {
		t.Errorf("Last().Time = %s (age %s), want a fresh near-now timestamp", rec.Time, d)
	}
}

func TestStampRecordError(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "tok3n-abc123", "last-run")
	err := NewStamp(path).Record(true)
	if err == nil {
		t.Fatal("Record into a missing directory = nil, want an error")
	}
	wantPathError(t, err, path, fs.ErrNotExist)
}

// TestStampRecordRefusesASymlinkAtPath pins that Record never writes through
// a link planted at the stamp's path: it fails with filesafe's symlink class,
// and the link and its target keep what they held.
func TestStampRecordRefusesASymlinkAtPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	const victim = "not a stamp\n"
	if err := os.WriteFile(target, []byte(victim), 0o600); err != nil {
		t.Fatalf("seeding the link target: %v", err)
	}
	path := filepath.Join(dir, "tok3n-abc123")
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("planting the link: %v", err)
	}

	err := NewStamp(path).Record(true)
	if err == nil {
		t.Fatal("Record over a symlink = nil, want a refusal")
	}
	wantPathError(t, err, path, filesafe.ErrSymlinkTarget)
	if got, rerr := os.ReadFile(target); rerr != nil || string(got) != victim {
		t.Errorf("link target after Record = %q, %v; want %q untouched", got, rerr, victim)
	}
	if fi, lerr := os.Lstat(path); lerr != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("Lstat(path) after Record = %v, %v; want the link left in place", fi, lerr)
	}
}

// TestStampRecordMode pins the stamp's mode: 0600 on a fresh file.
func TestStampRecordMode(t *testing.T) {
	t.Parallel()
	path := stampPath(t)
	if err := NewStamp(path).Record(true); err != nil {
		t.Fatalf("Record = %v, want nil", err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat(stamp) = %v", err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Errorf("stamp mode = %v, want a regular file at 0600", fi.Mode())
	}
}

// TestStampRecordRelativePath pins that a relative stamp path names a file
// under the working directory, for Record and Last alike. t.Chdir rules out
// t.Parallel.
func TestStampRecordRelativePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	s := NewStamp("last-run")
	if err := s.Record(false); err != nil {
		t.Fatalf("Record(relative) = %v, want nil", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "last-run")); err != nil {
		t.Errorf("stamp under the working directory: %v", err)
	}
	if rec, known := s.Last(); !known || rec.OK {
		t.Errorf("Last(relative) = %+v, %v; want the failed record", rec, known)
	}
}

// wantPolicyPanic fails the test unless v is the fixed FailurePolicy panic,
// which names no policy value.
func wantPolicyPanic(t *testing.T, v any, call string) {
	t.Helper()
	if v == nil {
		t.Errorf("%s(unknown policy) did not panic", call)
		return
	}
	text := fmt.Sprint(v)
	if want := "scheduler: FailurePolicy outside the declared constants"; text != want {
		t.Errorf("%s(unknown policy) panicked with %q, want %q", call, text, want)
	}
	if strings.Contains(text, "42") {
		t.Errorf("%s(unknown policy) panicked with %q, must not render the policy value", call, text)
	}
}

func TestStampLastRun(t *testing.T) {
	t.Parallel()
	// A synctest bubble's clock reads 2000-01-01T00:00:00Z until it sleeps.
	now := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	past, future := now.Add(-30*time.Minute), now.Add(30*time.Minute)

	tests := []struct {
		name   string
		raw    string // file content; empty for no file
		policy FailurePolicy
		want   time.Time
	}{
		{name: "no record answers zero", policy: RetryFailed},
		{name: "no record answers zero under CountFailed", policy: CountFailed},
		{name: "a malformed record answers zero", raw: "junk\n", policy: CountFailed},
		{name: "an ok run answers its time", raw: line(past, "ok"), policy: RetryFailed, want: past},
		{name: "an ok run answers its time under CountFailed", raw: line(past, "ok"), policy: CountFailed, want: past},
		{name: "RetryFailed discounts a failed run", raw: line(past, "failed"), policy: RetryFailed},
		{name: "CountFailed counts a failed run", raw: line(past, "failed"), policy: CountFailed, want: past},
		{name: "a record at now answers now", raw: line(now, "ok"), policy: RetryFailed, want: now},
		{name: "a future-dated record answers now", raw: line(future, "ok"), policy: RetryFailed, want: now},
		{name: "a future-dated failed record answers now under CountFailed", raw: line(future, "failed"), policy: CountFailed, want: now},
		{name: "RetryFailed discounts a future-dated failed run", raw: line(future, "failed"), policy: RetryFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := stampPath(t)
			if tc.raw != "" {
				if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
					t.Fatalf("seeding stamp file: %v", err)
				}
			}
			synctest.Test(t, func(t *testing.T) {
				if got := NewStamp(path).LastRun(tc.policy); !got.Equal(tc.want) {
					t.Errorf("LastRun(%d) over %q = %s, want %s", tc.policy, tc.raw, got, tc.want)
				}
			})
		})
	}
}

// line is one stamp record in the file format Record writes.
func line(at time.Time, outcome string) string {
	return at.UTC().Format(time.RFC3339Nano) + " " + outcome + "\n"
}

// TestStampLastRunCostsAtMostOneCadence pins what the future cap is for: a
// record dated a day ahead delays RunLoop's first run by one cadence, not by
// that day plus a cadence.
func TestStampLastRunCostsAtMostOneCadence(t *testing.T) {
	t.Parallel()
	path := stampPath(t)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		seedStamp(t, path, start.Add(24*time.Hour), "ok")
		last := NewStamp(path).LastRun(RetryFailed)
		ran, _ := loopRuns(t, LoopOptions{Cadence: Scheduled(time.Hour), Last: last}, 1, 0)
		wantRuns(t, ran, start.Add(time.Hour))
	})
}

func TestStampLastRunUnknownPolicyPanics(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{false, true} {
		t.Run(fmt.Sprintf("recorded=%v", recorded), func(t *testing.T) {
			t.Parallel()
			path := stampPath(t)
			if recorded {
				seedStamp(t, path, time.Now(), "ok")
			}
			defer func() { wantPolicyPanic(t, recover(), "LastRun") }()
			// The policy is checked before the file, so the programmer error
			// surfaces at first boot, not after the first Record.
			NewStamp(path).LastRun(FailurePolicy(42))
		})
	}
}
