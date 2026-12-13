package scheduler

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
)

func TestSlotFileFirstUseIsEmpty(t *testing.T) {
	t.Parallel()
	s := NewSlotFile(filepath.Join(t.TempDir(), ".slot"))

	before, err := s.Mutate(func(cur []byte) []byte {
		if len(cur) != 0 {
			t.Errorf("first-use content = %q, want empty", cur)
		}
		return []byte("payload\n")
	})
	if err != nil {
		t.Fatalf("Mutate err = %v, want nil", err)
	}
	if len(before) != 0 {
		t.Errorf("before = %q, want empty on first use", before)
	}

	// The write landed and the next transaction sees it.
	got, err := s.Mutate(func(cur []byte) []byte { return cur })
	if err != nil {
		t.Fatalf("read Mutate err = %v, want nil", err)
	}
	if string(got) != "payload\n" {
		t.Errorf("stored content = %q, want %q", got, "payload\n")
	}
}

func TestSlotFileUnchangedContentSkipsWrite(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".slot")
	s := NewSlotFile(path)
	if _, err := s.Mutate(func([]byte) []byte { return []byte("keep") }); err != nil {
		t.Fatalf("seed Mutate err = %v", err)
	}

	// Returning the argument (the read idiom) must leave the file untouched;
	// so must returning any byte-equal copy.
	if _, err := s.Mutate(func(cur []byte) []byte { return cur }); err != nil {
		t.Fatalf("identity Mutate err = %v", err)
	}
	if _, err := s.Mutate(func([]byte) []byte { return []byte("keep") }); err != nil {
		t.Fatalf("byte-equal Mutate err = %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "keep" {
		t.Errorf("content after no-op transactions = (%q, %v), want (keep, nil)", raw, err)
	}
}

func TestSlotFileNilClears(t *testing.T) {
	t.Parallel()
	s := NewSlotFile(filepath.Join(t.TempDir(), ".slot"))
	if _, err := s.Mutate(func([]byte) []byte { return []byte("full") }); err != nil {
		t.Fatalf("seed Mutate err = %v", err)
	}
	if _, err := s.Mutate(func([]byte) []byte { return nil }); err != nil {
		t.Fatalf("clear Mutate err = %v", err)
	}
	got, err := s.Mutate(func(cur []byte) []byte { return cur })
	if err != nil || len(got) != 0 {
		t.Errorf("content after clear = (%q, %v), want empty", got, err)
	}
}

func TestSlotFileShrinkLeavesNoStaleTail(t *testing.T) {
	t.Parallel()
	s := NewSlotFile(filepath.Join(t.TempDir(), ".slot"))
	if _, err := s.Mutate(func([]byte) []byte { return []byte("a-much-longer-first-payload\n") }); err != nil {
		t.Fatalf("seed Mutate err = %v", err)
	}
	if _, err := s.Mutate(func([]byte) []byte { return []byte("x\n") }); err != nil {
		t.Fatalf("shrink Mutate err = %v", err)
	}
	got, err := s.Mutate(func(cur []byte) []byte { return cur })
	if err != nil || string(got) != "x\n" {
		t.Errorf("content after shrink = (%q, %v), want (x\\n, nil) — truncate must drop the stale tail", got, err)
	}
}

func TestSlotFileOpenError(t *testing.T) {
	t.Parallel()
	// A slot path under a regular-file parent cannot be created (ENOTDIR,
	// root-safe unlike a permissions test).
	notADir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatalf("setup: %v", err)
	}
	path := filepath.Join(notADir, ".slot")
	_, err := NewSlotFile(path).Mutate(func(cur []byte) []byte { return cur })
	if err == nil {
		t.Fatal("Mutate on an uncreatable path err = nil, want an error")
	}
	wantPathError(t, err, path, syscall.ENOTDIR)
}

// TestSlotFileConcurrentCountersAreLossless is the mutual-exclusion property:
// N goroutines, each incrementing a text counter through its own SlotFile
// handle (flock is per open-file-description, so every Mutate contends for
// real), must produce exactly N increments — a lost update means two
// transactions interleaved.
func TestSlotFileConcurrentCountersAreLossless(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".slot")

	const workers, perWorker = 8, 50
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			s := NewSlotFile(path)
			for range perWorker {
				_, err := s.Mutate(func(cur []byte) []byte {
					n, _ := strconv.Atoi(strings.TrimSpace(string(cur)))
					return []byte(strconv.Itoa(n+1) + "\n")
				})
				if err != nil {
					t.Errorf("concurrent Mutate err = %v, want nil", err)
				}
			}
		})
	}
	wg.Wait()

	raw, err := NewSlotFile(path).Mutate(func(cur []byte) []byte { return cur })
	if err != nil {
		t.Fatalf("final read err = %v", err)
	}
	got, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	if want := workers * perWorker; got != want {
		t.Errorf("counter = %d, want %d (lost updates under concurrent Mutate)", got, want)
	}
}

func TestSlotFileGarbageReachesParserVerbatim(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".slot")
	garbage := []byte("torn\x00garbage")
	if err := os.WriteFile(path, garbage, 0o644); err != nil {
		t.Fatalf("seeding garbage: %v", err)
	}
	before, err := NewSlotFile(path).Mutate(func(cur []byte) []byte {
		if !bytes.Equal(cur, garbage) {
			t.Errorf("fn saw %q, want the on-disk bytes verbatim (self-healing is the parser's job)", cur)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Mutate err = %v", err)
	}
	if !bytes.Equal(before, garbage) {
		t.Errorf("before = %q, want the garbage bytes", before)
	}
}

func TestSlotFileRefusesASymlinkAtPath(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".slot")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}

	_, err := NewSlotFile(path).Mutate(func([]byte) []byte { return []byte("over") })
	if err == nil {
		t.Fatal("Mutate writing through a symlink err = nil, want a refusal")
	}
	wantPathError(t, err, path, filesafe.ErrSymlinkTarget)
	if raw, rerr := os.ReadFile(target); rerr != nil || string(raw) != "keep" {
		t.Errorf("symlink target after Mutate = (%q, %v), want it untouched", raw, rerr)
	}
}

func TestSlotFileRefusesASymlinkAtItsLockFile(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".slot")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), path+".lock"); err != nil {
		t.Fatal(err)
	}

	_, err := NewSlotFile(path).Mutate(func([]byte) []byte { return []byte("x") })
	if err == nil {
		t.Fatal("Mutate with a symlinked lock file err = nil, want a refusal")
	}
	wantPathError(t, err, path, filesafe.ErrSymlinkTarget)
	if _, serr := os.Lstat(path); !errors.Is(serr, fs.ErrNotExist) {
		t.Errorf("slot after a refused lease: lstat err = %v, want nothing written", serr)
	}
}

func TestSlotFileWritesPrivateFiles(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".slot")
	if _, err := NewSlotFile(path).Mutate(func([]byte) []byte { return []byte("1\n") }); err != nil {
		t.Fatalf("Mutate err = %v", err)
	}
	for _, p := range []string{path, path + ".lock"} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Errorf("lstat %s: %v", filepath.Base(p), err)
			continue
		}
		if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, want a regular file at 0600", filepath.Base(p), fi.Mode())
		}
	}
}

// TestSlotFileOversizeReadsEmptyAndHeals pins the read cap: a file past 64 KiB
// reaches fn as the zero value, and fn's answer replaces it.
func TestSlotFileOversizeReadsEmptyAndHeals(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".slot")
	if err := os.WriteFile(path, bytes.Repeat([]byte("9"), 1<<16+1), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := NewSlotFile(path).Mutate(func(cur []byte) []byte {
		if len(cur) != 0 {
			t.Errorf("fn saw %d bytes, want none for an oversize slot", len(cur))
		}
		return []byte("1\n")
	})
	if err != nil || len(before) != 0 {
		t.Fatalf("Mutate = (%d bytes, %v), want (0 bytes, nil)", len(before), err)
	}
	if raw, rerr := os.ReadFile(path); rerr != nil || string(raw) != "1\n" {
		t.Errorf("slot after healing = (%q, %v), want (1\\n, nil)", raw, rerr)
	}
}

func TestSlotFileRefusesAnOversizePayload(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".slot")
	_, err := NewSlotFile(path).Mutate(func([]byte) []byte { return bytes.Repeat([]byte("9"), 1<<16+1) })
	if !errors.Is(err, filesafe.ErrFileTooLarge) {
		t.Fatalf("Mutate(oversize payload) err = %v, want filesafe.ErrFileTooLarge", err)
	}
	if _, serr := os.Lstat(path); !errors.Is(serr, fs.ErrNotExist) {
		t.Errorf("slot after a refused write: lstat err = %v, want nothing written", serr)
	}
}
