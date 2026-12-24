package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestCleanupStaleTemps(t *testing.T) {
	t.Parallel()

	t.Run("removes_old_keeps_recent_and_returns_count", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		oldTime := time.Now().Add(-2 * time.Hour)

		stale := filepath.Join(dir, ".atomicfile-987654321.tmp")
		if err := os.WriteFile(stale, []byte("partial"), 0o644); err != nil {
			t.Fatalf("seed stale: %v", err)
		}
		if err := os.Chtimes(stale, oldTime, oldTime); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}

		recent := filepath.Join(dir, ".atomicfile-111222333.tmp")
		if err := os.WriteFile(recent, []byte("new"), 0o644); err != nil {
			t.Fatalf("seed recent: %v", err)
		}

		removed, err := CleanupStaleTemps(t.Context(), dir, time.Hour)
		if err != nil {
			t.Fatalf("CleanupStaleTemps: %v", err)
		}
		if removed.Removed != 1 {
			t.Errorf("removed = %d, want 1", removed)
		}
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Errorf("stale temp not removed: stat err = %v", err)
		}
		if _, err := os.Stat(recent); err != nil {
			t.Errorf("recent temp wrongly removed: %v", err)
		}
	})

	t.Run("missing_dir_is_not_an_error", func(t *testing.T) {
		t.Parallel()
		removed, err := CleanupStaleTemps(t.Context(), filepath.Join(t.TempDir(), "nope"), time.Hour)
		if err != nil {
			t.Fatalf("CleanupStaleTemps(missing) = %v, want nil", err)
		}
		if removed.Removed != 0 {
			t.Errorf("removed = %d, want 0", removed)
		}
	})

	t.Run("spares_caller_files_that_share_prefix_or_suffix", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		oldTime := time.Now().Add(-2 * time.Hour)

		// Caller-owned files that must never be reclaimed even when old.
		spared := []string{
			".atomicfile-notes.tmp",  // non-digit middle
			"config.tmp-backup",      // not the package shape at all
			".atomicfilebackup.tmp",  // no separating digits
			".atomicfile-12ab34.tmp", // mixed alnum middle
		}
		for _, name := range spared {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte("keep"), 0o644); err != nil {
				t.Fatalf("seed %q: %v", name, err)
			}
			if err := os.Chtimes(p, oldTime, oldTime); err != nil {
				t.Fatalf("Chtimes %q: %v", name, err)
			}
		}

		// A genuine package temp, old enough to reclaim.
		realTemp := filepath.Join(dir, ".atomicfile-123456.tmp")
		if err := os.WriteFile(realTemp, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed real temp: %v", err)
		}
		if err := os.Chtimes(realTemp, oldTime, oldTime); err != nil {
			t.Fatalf("Chtimes real temp: %v", err)
		}

		removed, err := CleanupStaleTemps(t.Context(), dir, time.Hour)
		if err != nil {
			t.Fatalf("CleanupStaleTemps: %v", err)
		}
		if removed.Removed != 1 {
			t.Errorf("removed = %d, want 1 (only the digit-suffixed temp)", removed)
		}
		for _, name := range spared {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Errorf("caller file %q wrongly removed: %v", name, err)
			}
		}
		if _, err := os.Stat(realTemp); !os.IsNotExist(err) {
			t.Errorf("real temp not removed")
		}
	})

	t.Run("real_writes_leave_reclaimable_temps_only_when_orphaned", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "live.txt")
		if _, err := WriteFile(t.Context(), path, []byte("data")); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		// A successful write leaves no temp, so even a sweep that reclaims
		// every temp older than a nanosecond finds nothing.
		removed, err := CleanupStaleTemps(t.Context(), dir, time.Nanosecond)
		if err != nil {
			t.Fatalf("CleanupStaleTemps: %v", err)
		}
		if removed.Removed != 0 {
			t.Errorf("removed = %d, want 0 (no orphaned temps after a clean write)", removed)
		}
	})
}

// TestCleanupStaleTemps_reaps_past_the_first_read_batch pins the batched
// readdir's purpose: the sweep drains a directory a batch at a time and keeps
// going until it is exhausted. A drain that stopped after its first batch would
// still report a healthy Removed count while orphans pile up behind the batch
// boundary, so only a directory bigger than one batch shows it.
func TestCleanupStaleTemps_reaps_past_the_first_read_batch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// More than the 128 entries one ReadDir call takes, so the drain has to span
	// at least two of them.
	const orphans = 165
	old := time.Now().Add(-2 * time.Hour)
	for i := range orphans {
		p := filepath.Join(dir, fmt.Sprintf(".atomicfile-%06d.tmp", i))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %q = %v, want nil", p, err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes %q = %v, want nil", p, err)
		}
	}

	got, err := CleanupStaleTemps(t.Context(), dir, time.Hour)
	if err != nil {
		t.Fatalf("CleanupStaleTemps = %v, want nil", err)
	}
	want := SweepResult{Removed: orphans}
	if got != want {
		t.Errorf("CleanupStaleTemps(dir holding %d stale temps) = %+v, want %+v", orphans, got, want)
	}
}

func TestCleanupStaleTemps_NonPositiveMaxAge_SparesOldTemp(t *testing.T) {
	t.Parallel()
	for _, maxAge := range []time.Duration{0, -time.Hour} {
		dir := t.TempDir()
		stale := filepath.Join(dir, ".atomicfile-987654321.tmp")
		if err := os.WriteFile(stale, []byte("partial"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		old := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(stale, old, old); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
		removed, err := CleanupStaleTemps(t.Context(), dir, maxAge)
		if !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("CleanupStaleTemps(%v) = %v, want ErrInvalidArgument", maxAge, err)
		}
		if removed.Removed != 0 {
			t.Errorf("CleanupStaleTemps(maxAge=%v) removed = %d, want 0", maxAge, removed)
		}
		if _, err := os.Stat(stale); err != nil {
			t.Errorf("CleanupStaleTemps(maxAge=%v) wrongly removed old temp: %v", maxAge, err)
		}
	}
}

func TestIsStaleTempName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"digit suffix temp", ".atomicfile-123456.tmp", true},
		{"single digit", ".atomicfile-7.tmp", true},
		{"word tail spared", ".atomicfile-notes.tmp", false},
		{"backup tail spared", ".atomicfile-backup.tmp", false},
		{"mixed alnum spared", ".atomicfile-12ab34.tmp", false},
		{"empty middle spared", ".atomicfile-.tmp", false},
		{"no prefix", "atomicfile-123.tmp", false},
		{"wrong prefix", ".atomicfilebackup.tmp", false},
		{"wrong suffix", ".atomicfile-123.bak", false},
		{"unrelated", "config.tmp-backup", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isStaleTempName(tt.in); got != tt.want {
				t.Errorf("isStaleTempName(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestIsAllDigits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want bool
	}{
		{"0", true},
		{"123456", true},
		{"", false},
		{"12a", false},
		{"a12", false},
		{" 12", false},
		{"-12", false},
	}
	for _, tt := range tests {
		if got := isAllDigits(tt.in); got != tt.want {
			t.Errorf("isAllDigits(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

// CleanupStaleTemps must never reclaim a non-regular entry that merely shares
// the .atomicfile-<digits>.tmp shape (os.CreateTemp only makes regular files).
// The dir is aged past the cutoff so only the non-regular skip spares it, not
// the mtime guard.
func TestCleanupStaleTemps_SkipsNonRegularTempNamedDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	staleDir := filepath.Join(dir, ".atomicfile-555000111.tmp")
	if err := os.Mkdir(staleDir, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(staleDir, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	removed, err := CleanupStaleTemps(t.Context(), dir, time.Hour)
	if err != nil {
		t.Fatalf("CleanupStaleTemps: %v", err)
	}
	if removed.Removed != 0 {
		t.Errorf("removed = %d, want 0 (a temp-named directory must never be reclaimed)", removed)
	}
	if fi, statErr := os.Stat(staleDir); statErr != nil || !fi.IsDir() {
		t.Errorf("temp-named directory removed/altered (stat err=%v); IsRegular guard must spare it", statErr)
	}
}

// The sweep reports its outcome via SweepResult and does not also narrate it
// with an aggregate Info/Warn line; per-entry Debug diagnostics stay, since
// those carry details the counts cannot.
func TestCleanupStaleTemps_ReportsCountsWithoutNarratingThem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, ".atomicfile-123456.tmp")
	if err := os.WriteFile(stale, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed stale temp: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	h := &captureHandler{}

	got, err := CleanupStaleTemps(t.Context(), dir, time.Hour, WithLogger(slog.New(h)))
	if err != nil {
		t.Fatalf("CleanupStaleTemps = %v, want nil", err)
	}
	want := SweepResult{Removed: 1}
	if got != want {
		t.Errorf("SweepResult = %+v, want %+v", got, want)
	}
	if n := h.CountLevelExact(slog.LevelInfo, msgStaleRemoved); n != 0 {
		t.Errorf("Info %q count = %d, want 0: the counts are the report", msgStaleRemoved, n)
	}
	if n := h.CountLevelExact(slog.LevelWarn, msgStaleRemoveFail); n != 0 {
		t.Errorf("Warn %q count = %d, want 0: the counts are the report", msgStaleRemoveFail, n)
	}
}

// An already-cancelled context does no work, and a context cancelled mid-sweep
// stops it, so a sweep of a large tree cannot hold up shutdown.
func TestCleanupStaleTemps_HonorsContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, ".atomicfile-123456.tmp")
	if err := os.WriteFile(stale, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed stale temp: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, recursive := range []bool{false, true} {
		got, err := CleanupStaleTemps(ctx, dir, time.Hour, WithRecursive(recursive))
		if !errors.Is(err, context.Canceled) {
			t.Errorf("CleanupStaleTemps(cancelled, recursive=%v) = %v, want context.Canceled", recursive, err)
		}
		if got.Removed != 0 {
			t.Errorf("Removed = %d on a cancelled sweep, want 0", got.Removed)
		}
	}
	if _, statErr := os.Stat(stale); statErr != nil {
		t.Errorf("Stat(stale) = %v; a cancelled sweep must remove nothing", statErr)
	}
}

// TestReapStaleTempInRoot_RevalidatesBeforeRemove pins the TOCTOU repair: the
// reap decision must come from a fresh Lstat through the pinned parent
// immediately before the unlink, not from the readdir-cached DirEntry info. A temp-shaped name whose file was
// replaced AFTER the directory scan — the cached entry says stale, the disk
// says fresh — must be spared, because the fresh file is someone's in-flight
// write, not the scanned orphan.
func TestReapStaleTempInRoot_RevalidatesBeforeRemove(t *testing.T) {
	t.Parallel()

	t.Run("freshened_file_is_spared", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		name := ".atomicfile-424242.tmp"
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("orphan"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		old := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}

		// The race: the name is freshened by an in-flight write between the
		// scan that listed it stale and this entry's reap turn.
		now := time.Now()
		if err := os.Chtimes(p, now, now); err != nil {
			t.Fatalf("Chtimes(fresh): %v", err)
		}

		didRemove, didFail := reapStaleTempInRoot(mustOpenRoot(t, dir), name, name, time.Now().Add(-time.Hour), slog.Default())
		if didRemove || didFail {
			t.Errorf("reapStaleTempInRoot(freshened file) = (%v, %v), want (false, false)", didRemove, didFail)
		}
		if _, statErr := os.Stat(p); statErr != nil {
			t.Errorf("freshened file was removed: %v (the fresh Lstat gate must spare it)", statErr)
		}
	})

	t.Run("file_replaced_by_dir_is_spared", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		name := ".atomicfile-434343.tmp"
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("orphan"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		old := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}

		// Replace the regular file with a directory of the same name after the
		// scan; the fresh Lstat must see the non-regular entry and spare it.
		if err := os.Remove(p); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes(dir): %v", err)
		}

		didRemove, didFail := reapStaleTempInRoot(mustOpenRoot(t, dir), name, name, time.Now().Add(-time.Hour), slog.Default())
		if didRemove || didFail {
			t.Errorf("reapStaleTempInRoot(replaced by dir) = (%v, %v), want (false, false)", didRemove, didFail)
		}
		if fi, statErr := os.Stat(p); statErr != nil || !fi.IsDir() {
			t.Errorf("directory at temp-shaped name was altered (stat err=%v)", statErr)
		}
	})

	t.Run("vanished_file_is_a_silent_skip", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		name := ".atomicfile-454545.tmp"
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("orphan"), 0o644); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatalf("remove: %v", err)
		}

		didRemove, didFail := reapStaleTempInRoot(mustOpenRoot(t, dir), name, name, time.Now(), slog.Default())
		if didRemove || didFail {
			t.Errorf("reapStaleTempInRoot(vanished file) = (%v, %v), want (false, false)", didRemove, didFail)
		}
	})
}

// A sweep handed a stale temp-named FILE refuses it with ENOTDIR in both
// modes, naming the caller's path, rather than reaping the path as its own
// entry. Windows gives that error no errno at the open (rootOpenErr).
func TestCleanupStaleTemps_FileIsNotADirectory(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), ".atomicfile-1.tmp")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	for _, recursive := range []bool{false, true} {
		_, err := CleanupStaleTemps(t.Context(), file, time.Hour, WithRecursive(recursive))
		if !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("CleanupStaleTemps(file, recursive=%v) = %v, want ENOTDIR", recursive, err)
		}
		if name, ok := FailedName(err); !ok || name != file {
			t.Errorf("recursive=%v: FailedName = (%q, %v), want (%q, true)", recursive, name, ok, file)
		}
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != file {
			t.Errorf("CleanupStaleTemps(file, recursive=%v) = %v, want a *fs.PathError naming %s", recursive, err, file)
		}
		if _, statErr := os.Lstat(file); statErr != nil {
			t.Errorf("recursive=%v: Lstat(file) = %v, want the file kept", recursive, statErr)
		}
	}
}

func TestCleanupStaleTemps_readdir_error_does_not_panic(t *testing.T) {
	if u, err := user.Current(); err == nil && u.Uid == "0" {
		t.Skip("root bypasses EACCES")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "inaccessible")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("Mkdir error = %v", err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatalf("Chmod error = %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := CleanupStaleTemps(t.Context(), dir, time.Hour); err == nil {
		t.Error("CleanupStaleTemps(EACCES dir) = nil error, want readdir error")
	}
}

func TestCleanupStaleTemps_continues_after_remove_failure(t *testing.T) {
	if u, err := user.Current(); err == nil && u.Uid == "0" {
		t.Skip("root bypasses directory-write EACCES")
	}
	dir := t.TempDir()
	blocked := filepath.Join(dir, ".atomicfile-111.tmp")
	other := filepath.Join(dir, ".atomicfile-222.tmp")
	for _, p := range []string{blocked, other} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("WriteFile(%q) error = %v", p, err)
		}
		oldTime := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatalf("Chtimes(%q) error = %v", p, err)
		}
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatalf("Chmod error = %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	// A read-only dir blocks unlink; CleanupStaleTemps must not panic and must
	// report zero removed since every remove fails.
	removed, err := CleanupStaleTemps(t.Context(), dir, time.Hour)
	if err != nil {
		t.Fatalf("CleanupStaleTemps = %v, want nil (per-file failures are skipped)", err)
	}
	if removed.Removed != 0 {
		t.Errorf("removed = %d, want 0 (all removes blocked)", removed)
	}
	_ = os.Chmod(dir, 0o755)
	for _, p := range []string{blocked, other} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("CleanupStaleTemps removed %q despite EACCES: %v", p, err)
		}
	}
}

func TestCleanupStaleTemps_RemoveFailure_CountsAsFailed(t *testing.T) {
	if u, err := user.Current(); err == nil && u.Uid == "0" {
		t.Skip("root bypasses directory-write EACCES")
	}
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	for _, name := range []string{".atomicfile-111.tmp", ".atomicfile-222.tmp"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %q: %v", name, err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes %q: %v", name, err)
		}
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	// Both unreclaimable candidates must reach the caller as Failed: the number
	// that says orphans are accumulating and could not be reclaimed.
	h := &captureHandler{}
	got, err := CleanupStaleTemps(t.Context(), dir, time.Hour, WithLogger(slog.New(h)))
	if err != nil {
		t.Fatalf("CleanupStaleTemps = %v, want nil (per-file failures are counted, not returned)", err)
	}
	want := SweepResult{Failed: 2}
	if got != want {
		t.Errorf("SweepResult = %+v, want %+v", got, want)
	}
	// The per-entry Debug diagnostics stay: they carry which path and which errno,
	// which the counts cannot.
	if n := h.CountLevel(slog.LevelDebug); n != 2 {
		t.Errorf("Debug record count = %d, want 2 (one per candidate)", n)
	}
	if n := h.CountLevel(slog.LevelWarn); n != 0 {
		t.Errorf("Warn record count = %d, want 0: SweepResult.Failed is the report", n)
	}
}

// An unreadable subdirectory under WithRecursive reaches the caller as a count
// rather than only as a log line, so a caller can tell "swept clean" from
// "could not look in half the tree".
func TestCleanupStaleTemps_UnreadableSubdirectoryIsCounted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root traverses a 0o000 directory")
	}
	t.Parallel()
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o000); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	got, err := CleanupStaleTemps(t.Context(), dir, time.Hour, WithRecursive(true))
	if err != nil {
		t.Fatalf("CleanupStaleTemps = %v, want nil (a partial sweep beats none)", err)
	}
	if got.Unreadable != 1 {
		t.Errorf("SweepResult.Unreadable = %d, want 1", got.Unreadable)
	}
}

// writeStaleTemp writes a temp-named file at path and backdates it two hours,
// past the one-hour maxAge the sweep tests use.
func writeStaleTemp(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

// A recursive sweep handed a symlink to a directory sweeps the target at
// every level, as the flat sweep and a trailing-slash path do; walking it
// with filepath.WalkDir would Lstat the link and sweep nothing.
func TestCleanupStaleTemps_RecursiveSweepsThroughDirSymlink(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	base := filepath.Join(parent, "base")
	if err := os.MkdirAll(filepath.Join(base, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	top := filepath.Join(base, ".atomicfile-1.tmp")
	nested := filepath.Join(base, "sub", ".atomicfile-2.tmp")
	writeStaleTemp(t, top)
	writeStaleTemp(t, nested)
	link := filepath.Join(parent, "link")
	if err := os.Symlink("base", link); err != nil {
		t.Fatal(err)
	}

	got, err := CleanupStaleTemps(t.Context(), link, time.Hour, WithRecursive(true))
	if err != nil {
		t.Fatalf("CleanupStaleTemps(symlink to dir, recursive) = %v, want nil", err)
	}
	if got.Removed != 2 {
		t.Errorf("SweepResult.Removed = %d, want 2 (one temp at each level)", got.Removed)
	}
	for _, p := range []string{top, nested} {
		if _, statErr := os.Lstat(p); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("Lstat(%s) = %v, want the stale temp removed", p, statErr)
		}
	}
}

// A missing dir is a sweep with nothing to reclaim in both modes.
func TestCleanupStaleTemps_MissingDirIsNotAnError(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	for _, recursive := range []bool{false, true} {
		if got, err := CleanupStaleTemps(t.Context(), missing, time.Hour, WithRecursive(recursive)); err != nil || got != (SweepResult{}) {
			t.Errorf("CleanupStaleTemps(missing, recursive=%v) = (%+v, %v), want an empty result and nil", recursive, got, err)
		}
	}
}

// The directory opens append /. to the name, so an error about the
// directory the caller gave is given the caller's own path back, and one
// about a parent this package derived reaches no path error at all.
func TestDirOpenErrors_NameTheCallersPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	_, err := WriteFile(t.Context(), filepath.Join(missing, "x"), []byte("x"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("WriteFile(into a missing parent) = %v, want fs.ErrNotExist", err)
	}
	assertNoPathCause(t, "WriteFile(into a missing parent)", err)
	file := filepath.Join(dir, "file")
	if writeErr := os.WriteFile(file, nil, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	res, err := ProbeWritable(t.Context(), file)
	if err != nil {
		t.Fatalf("ProbeWritable(file) = %v, want the failure in the result", err)
	}
	if pe, ok := errors.AsType[*fs.PathError](res.Err); !ok || pe.Path != file {
		t.Errorf("ProbeWritable(file).Err = %v, want a *fs.PathError naming %s", res.Err, file)
	}
}

// An ambient PendingFile's temp is named as filepath.Join would name it, with
// nothing the directory open added, so its path matches the InRoot sibling's
// and any path a caller builds itself.
func TestNewPendingFile_NameIsClean(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p, err := NewPendingFile(t.Context(), filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Cleanup() })
	if want := filepath.Join(dir, filepath.Base(p.Name())); p.Name() != want {
		t.Errorf("PendingFile.Name() = %q, want %q", p.Name(), want)
	}
}

// A PendingFile staged through the root OpenParentInRoot returns reports a
// clean temp path, though that root's own Name keeps the "/." its open added.
func TestNewPendingFileInRoot_NameIsCleanThroughAPinnedParent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	parent, base, err := OpenParentInRoot(root, "d/out")
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	p, err := NewPendingFileInRoot(t.Context(), parent, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Cleanup() })
	if want := filepath.Join(dir, "d", filepath.Base(p.Name())); p.Name() != want {
		t.Errorf("PendingFile.Name() = %q, want %q", p.Name(), want)
	}
}
