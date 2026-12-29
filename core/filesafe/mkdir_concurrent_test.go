package filesafe

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// A writer that fills a level this call just made, before its mode is proved,
// costs neither of them the write. Serial: levelMadeHook is package state.
func TestMkdirMode_ALevelAnotherWriterFilledIsUsed(t *testing.T) {
	level := filepath.Join(t.TempDir(), "a")
	orig := levelMadeHook
	t.Cleanup(func() { levelMadeHook = orig })
	levelMadeHook = func() {
		levelMadeHook = nil
		if err := os.WriteFile(filepath.Join(level, "theirs.txt"), []byte("theirs"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := WriteFile(t.Context(), filepath.Join(level, "mine.txt"), []byte("mine"), WithMkdirMode(0o700)); err != nil {
		t.Fatalf("WriteFile beside another writer = %v, want nil", err)
	}
	assertContent(t, filepath.Join(level, "theirs.txt"), "theirs")
	assertContent(t, filepath.Join(level, "mine.txt"), "mine")
	if got := permOf(t, level); got != 0o700 {
		t.Errorf("the level's mode = %#o, want 0700", got)
	}
}

func TestMkdirMode_ConcurrentWritersShareNewDirectories(t *testing.T) {
	t.Parallel()
	const writers = 8
	for round := range 50 {
		root := mustOpenRoot(t, t.TempDir())
		errs := make([]error, writers)
		var wg sync.WaitGroup
		for i := range writers {
			wg.Go(func() {
				_, errs[i] = WriteFileInRoot(t.Context(), root, fmt.Sprintf("a/b/c/%d.json", i), []byte("{}"), WithMkdirMode(0o700))
			})
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, writer %d of %d: %v", round, i, writers, err)
			}
		}
	}
}
