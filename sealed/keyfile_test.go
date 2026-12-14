package sealed

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe"
)

// TestZeroKeyFile checks the zero KeyFile against its godoc ("The zero
// KeyFile has no path: its Sealer holds no key, its writes fail with
// filesafe.ErrEmptyPath, and its Close answers nil") and Go's rule that a
// zero value works or says it does not: each write answers ErrEmptyPath
// before and after Close, which answers nil twice, the Sealer answers
// ErrNoKey from every call, and nothing appears in the working directory,
// where a path of "" would land.
func TestZeroKeyFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var f KeyFile
	writes := func(when string) {
		for name, write := range map[string]func(context.Context) error{"Create": f.Create, "rotate": f.rotate, "retire": f.retire} {
			if err := write(t.Context()); !errors.Is(err, filesafe.ErrEmptyPath) {
				t.Errorf("%s %s = %v, want filesafe.ErrEmptyPath", name, when, err)
			}
		}
	}
	writes("before Close")
	for _, name := range []string{"first Close", "second Close"} {
		if err := f.Close(); err != nil {
			t.Errorf("%s = %v, want nil", name, err)
		}
	}
	writes("after Close")
	checkNoKey(t, f.Sealer())
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		t.Errorf("the zero KeyFile made %s", e.Name())
	}
}

// TestNilKeyFileSealer checks the Sealer of a nil *KeyFile, what an app
// holds after OpenKeyFile failed, against the Sealer godoc ("a nil *Sealer
// hold[s] no key, so every call that needs one answers ErrNoKey"): it holds
// no key, while Seal and SealAtRest refuse an over-long payload
// (ErrTooLarge) and Seal a ttl under one second (ErrShortTTL) before they
// look for a key, so a caller's input error shows whatever the key state.
func TestNilKeyFileSealer(t *testing.T) {
	var f *KeyFile
	s := f.Sealer()
	checkNoKey(t, s)
	const purpose Purpose = "example/nil"
	if v, err := s.Seal(purpose, make([]byte, MaxPayload+1), time.Hour); v != "" || !errors.Is(err, ErrTooLarge) {
		t.Errorf("Seal(an over-long payload) = %q, %v; want ErrTooLarge", v, err)
	}
	if v, err := s.Seal(purpose, []byte("x"), time.Second-1); v != "" || !errors.Is(err, ErrShortTTL) {
		t.Errorf("Seal(a short ttl) = %q, %v; want ErrShortTTL", v, err)
	}
	if v, err := s.SealAtRest(purpose, make([]byte, MaxAtRestPayload+1)); v != "" || !errors.Is(err, ErrTooLarge) {
		t.Errorf("SealAtRest(an over-long payload) = %q, %v; want ErrTooLarge", v, err)
	}
}

// TestOpenKeyFilePath checks that OpenKeyFile refuses, before anything else
// on every system, a path filesafe.ValidatePath refuses (its godoc: empty
// is ErrEmptyPath; relative or holding a NUL is ErrUnsafePath), answering
// no KeyFile, and that OpenKeyFileReadOnly refuses it in the same words.
func TestOpenKeyFilePath(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		want       error
	}{
		{"empty", "", filesafe.ErrEmptyPath},
		{"relative", "sealing.key", filesafe.ErrUnsafePath},
		{"NUL", string(os.PathSeparator) + "sealing\x00.key", filesafe.ErrUnsafePath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := OpenKeyFile(t.Context(), tc.path)
			if f != nil || !errors.Is(err, tc.want) {
				t.Errorf("OpenKeyFile(%q) = a KeyFile %v, %v; want none, %v", tc.path, f != nil, err, tc.want)
			}
			o, roErr := OpenKeyFileReadOnly(t.Context(), tc.path)
			if o != nil || roErr == nil || err == nil || roErr.Error() != err.Error() {
				t.Errorf("OpenKeyFileReadOnly(%q) = an Opener %v, %v; want none, %v", tc.path, o != nil, roErr, err)
			}
		})
	}
}
