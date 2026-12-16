package scheduler

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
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

func TestSlotFileInPlaceEditIsWritten(t *testing.T) {
	t.Parallel()
	s := NewSlotFile(filepath.Join(t.TempDir(), ".slot"))
	if _, err := s.Mutate(func([]byte) []byte { return []byte("a") }); err != nil {
		t.Fatalf("seed Mutate err = %v", err)
	}
	before, err := s.Mutate(func(cur []byte) []byte {
		cur[0] = 'b'
		return cur
	})
	if err != nil || string(before) != "a" {
		t.Errorf("in-place Mutate = (%q, %v), want (a, nil)", before, err)
	}
	got, err := s.Mutate(func(cur []byte) []byte { return cur })
	if err != nil || string(got) != "b" {
		t.Errorf("stored content = (%q, %v), want (b, nil)", got, err)
	}
}

// slotCap is the 64 KiB contract, written out so a change to the constant
// fails these tests.
const slotCap = 64 << 10

// wantEFBIG checks err is an *Error with op whose cause matches EFBIG.
func wantEFBIG(t *testing.T, err error, op string) {
	t.Helper()
	var se *Error
	if !errors.As(err, &se) || se.Op != op || !errors.Is(err, syscall.EFBIG) {
		t.Errorf("err = %v, want an *Error %q matching EFBIG", err, op)
	}
}

func TestSlotFileOverCapWriteIsRefused(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".slot")
	s := NewSlotFile(path)
	if _, err := s.Mutate(func([]byte) []byte { return []byte("keep") }); err != nil {
		t.Fatalf("seed Mutate err = %v", err)
	}
	before, err := s.Mutate(func([]byte) []byte { return bytes.Repeat([]byte("x"), slotCap+1) })
	wantEFBIG(t, err, "write slot file")
	if string(before) != "keep" {
		t.Errorf("before beside a refused write = %q, want keep", before)
	}
	if raw, rerr := os.ReadFile(path); rerr != nil || string(raw) != "keep" {
		t.Errorf("content after a refused write = (%q, %v), want (keep, nil)", raw, rerr)
	}
	full := bytes.Repeat([]byte("x"), slotCap)
	if _, err := s.Mutate(func([]byte) []byte { return full }); err != nil {
		t.Fatalf("Mutate writing exactly the cap = %v, want nil", err)
	}
	if got, err := s.Mutate(func(cur []byte) []byte { return cur }); err != nil || !bytes.Equal(got, full) {
		t.Errorf("reading exactly the cap = (%d bytes, %v), want the %d bytes", len(got), err, slotCap)
	}
}

func TestSlotFileOverCapFileIsRefused(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".slot")
	big := bytes.Repeat([]byte("y"), slotCap+1)
	if err := os.WriteFile(path, big, 0o644); err != nil {
		t.Fatalf("seeding: %v", err)
	}
	before, err := NewSlotFile(path).Mutate(func(cur []byte) []byte {
		t.Errorf("fn ran on a %d-byte prefix, want no call", len(cur))
		return nil
	})
	wantEFBIG(t, err, "read slot file")
	if before != nil {
		t.Errorf("before beside a refused read = %d bytes, want nil", len(before))
	}
	if raw, rerr := os.ReadFile(path); rerr != nil || !bytes.Equal(raw, big) {
		t.Errorf("over-cap file changed (len %d, %v), want it left as it was", len(raw), rerr)
	}
}
