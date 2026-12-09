//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

const boundPurpose Purpose = "sealed-test/bound"

// TestKeyFileSealBound checks the bound WithLongestTTL declares on the
// Sealer a KeyFile hands out: a Seal at the bound seals, one over it
// answers ErrLongTTL, a key file opened with no bound or a zero one
// refuses every Seal and allows SealAtRest, and a Sealer from New or
// NewEphemeral takes any ttl.
func TestKeyFileSealBound(t *testing.T) {
	t.Run("at and over the bound", func(t *testing.T) {
		s := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"), WithLongestTTL(time.Hour)).Sealer()
		v, err := s.Seal(boundPurpose, []byte("p"), time.Hour)
		if err != nil {
			t.Fatalf("Seal at the bound = %v, want nil", err)
		}
		if p, cur, err := s.Open(boundPurpose, v); err != nil || !cur || string(p) != "p" {
			t.Errorf("Open = %q, %v, %v; want p, current", p, cur, err)
		}
		for _, ttl := range []time.Duration{time.Hour + time.Nanosecond, 24 * time.Hour} {
			if _, err := s.Seal(boundPurpose, []byte("p"), ttl); !errors.Is(err, ErrLongTTL) {
				t.Errorf("Seal(%v) = %v, want ErrLongTTL", ttl, err)
			}
		}
	})
	zero := map[string][]KeyFileOption{
		"no bound declared":  nil,
		"a zero bound":       {WithLongestTTL(0)},
		"a negative bound":   {WithLongestTTL(-time.Hour)},
		"a sub-second bound": {WithLongestTTL(time.Second - time.Nanosecond)},
	}
	for name, opts := range zero {
		t.Run(name, func(t *testing.T) {
			s := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"), opts...).Sealer()
			if _, err := s.Seal(boundPurpose, []byte("p"), time.Second); !errors.Is(err, ErrLongTTL) {
				t.Errorf("Seal(1s) = %v, want ErrLongTTL", err)
			}
			v, err := s.SealAtRest(boundPurpose, []byte("p"))
			if err != nil {
				t.Fatalf("SealAtRest = %v, want nil", err)
			}
			if p, _, err := s.OpenAtRest(boundPurpose, v); err != nil || string(p) != "p" {
				t.Errorf("OpenAtRest = %q, %v; want p", p, err)
			}
		})
	}
	t.Run("the last option wins", func(t *testing.T) {
		s := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"), WithLongestTTL(time.Minute), nil, WithLongestTTL(time.Hour)).Sealer()
		if _, err := s.Seal(boundPurpose, []byte("p"), time.Hour); err != nil {
			t.Errorf("Seal(1h) = %v, want nil", err)
		}
	})
	t.Run("a Sealer taken before Create", func(t *testing.T) {
		f := openKeyless(t, filepath.Join(privateDir(t), "sealing.key"), WithLongestTTL(time.Hour))
		s := f.Sealer()
		if _, err := s.Seal(boundPurpose, []byte("p"), 2*time.Hour); !errors.Is(err, ErrLongTTL) {
			t.Errorf("Seal(2h) with no key = %v, want ErrLongTTL", err)
		}
		if _, err := s.Seal(boundPurpose, []byte("p"), time.Hour); !errors.Is(err, ErrNoKey) {
			t.Errorf("Seal(1h) with no key = %v, want ErrNoKey", err)
		}
		if err := f.Create(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Seal(boundPurpose, []byte("p"), 2*time.Hour); !errors.Is(err, ErrLongTTL) {
			t.Errorf("Seal(2h) = %v, want ErrLongTTL", err)
		}
		if _, err := s.Seal(boundPurpose, []byte("p"), time.Hour); err != nil {
			t.Errorf("Seal(1h) = %v, want nil", err)
		}
	})
	t.Run("an existing key file opened with a bound", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := reopen(t, createKeyFile(t, path), path, WithLongestTTL(time.Hour))
		if _, err := f.Sealer().Seal(boundPurpose, []byte("p"), time.Hour); err != nil {
			t.Errorf("Seal(1h) = %v, want nil", err)
		}
	})
	t.Run("New and NewEphemeral take no bound", func(t *testing.T) {
		for name, s := range map[string]*Sealer{"New": New([32]byte{1}), "NewEphemeral": NewEphemeral()} {
			if _, err := s.Seal(boundPurpose, []byte("p"), 10000*time.Hour); err != nil {
				t.Errorf("%s: Seal(10000h) = %v, want nil", name, err)
			}
		}
	})
}

// TestKeyFileLongestTTL checks that a key file reads back the bound it was
// opened with, and zero where none was declared.
func TestKeyFileLongestTTL(t *testing.T) {
	cases := map[string]struct {
		opts []KeyFileOption
		want time.Duration
	}{
		"24 hours":   {[]KeyFileOption{WithLongestTTL(24 * time.Hour)}, 24 * time.Hour},
		"none":       {nil, 0},
		"last wins":  {[]KeyFileOption{WithLongestTTL(time.Hour), WithLongestTTL(24 * time.Hour)}, 24 * time.Hour},
		"negative":   {[]KeyFileOption{WithLongestTTL(-time.Hour)}, 0},
		"sub-second": {[]KeyFileOption{WithLongestTTL(1500 * time.Millisecond)}, 1500 * time.Millisecond},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			if got := openKeyless(t, path, c.opts...).LongestTTL(); got != c.want {
				t.Errorf("keyless LongestTTL() = %v, want %v", got, c.want)
			}
			if got := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"), c.opts...).LongestTTL(); got != c.want {
				t.Errorf("LongestTTL() = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("nil and zero KeyFile", func(t *testing.T) {
		var f *KeyFile
		if got := f.LongestTTL(); got != 0 {
			t.Errorf("nil LongestTTL() = %v, want 0", got)
		}
		if got := (&KeyFile{}).LongestTTL(); got != 0 {
			t.Errorf("zero LongestTTL() = %v, want 0", got)
		}
	})
}
