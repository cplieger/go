//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const (
	liveLabel   Label   = "sealed-test/live"
	livePurpose Purpose = "sealed-test/live"
)

// TestDeriveFollowsTheKeyFile checks Derive's contract on a key file: taken
// before the key exists it answers ErrNoKey, it seals once Create installs a
// key, with the key RFC 5869 derives for its label and no ttl bound; a
// rotation leaves it the new key alone, so a value it sealed before no
// longer opens; and once the key file closes it answers ErrNoKey and holds
// no derived key.
func TestDeriveFollowsTheKeyFile(t *testing.T) {
	f := openKeyFile(t, filepath.Join(privateDir(t), "sealing.key"), WithLongestTTL(time.Second))
	d := f.Sealer().Derive(liveLabel)
	checkNoKey(t, d)

	if err := f.Create(t.Context()); err != nil {
		t.Fatal(err)
	}
	v, err := d.Seal(livePurpose, []byte("p"), 24*time.Hour)
	if err != nil {
		t.Fatalf("Seal(24h) after Create = %v, want nil: a derived Sealer takes no ttl bound", err)
	}
	cur := f.Sealer().load().keys[0]
	want := refHKDF(cur.bytes(), nil, "sealed/subkey\x00"+string(liveLabel), keyLen)
	if got, err := derivedBytes(f.Sealer(), liveLabel); err != nil || string(got[:]) != string(want) {
		t.Errorf("derived key = %x, %v; want %x", got, err, want)
	}
	if p, current, err := New([keyLen]byte(want)).Open(livePurpose, v); err != nil || !current || string(p) != "p" {
		t.Errorf("New(the reference key).Open = %q, %v, %v; want p, current", p, current, err)
	}

	if err := f.rotate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ids := d.KeyIDs(); ids.Current == "" || ids.Previous != "" {
		t.Errorf("KeyIDs after rotate = %+v, want a current key and no previous one", ids)
	}
	if _, _, err := d.Open(livePurpose, v); !errors.Is(err, ErrInvalid) {
		t.Errorf("Open of a value sealed before the rotation = %v, want ErrInvalid", err)
	}

	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	checkNoKey(t, d)
	if d.src.derived.Load() != nil {
		t.Error("the derived key is still held after the key file closed and a call ran")
	}
}

// TestDeriveOfKeylessAndFixedParents checks that Derive never panics on a
// Sealer that holds no key, and holds none itself, and that it works on a
// Sealer whose key never changes, such as NewEphemeral's.
func TestDeriveOfKeylessAndFixedParents(t *testing.T) {
	for name, s := range map[string]*Sealer{
		"a nil *KeyFile's":   (*KeyFile)(nil).Sealer(),
		"the zero KeyFile's": (&KeyFile{}).Sealer(),
		"a nil *Sealer":      nil,
		"the zero Sealer":    {},
		"New's of zero":      New([keyLen]byte{}),
	} {
		t.Run(name, func(t *testing.T) { checkNoKey(t, s.Derive(liveLabel)) })
	}
	t.Run("NewEphemeral's", func(t *testing.T) {
		parent := NewEphemeral()
		d := parent.Derive(liveLabel)
		v, err := d.Seal(livePurpose, []byte("p"), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if p, _, err := parent.Derive(liveLabel).Open(livePurpose, v); err != nil || string(p) != "p" {
			t.Errorf("a second Derive of the label opens = %q, %v; want p", p, err)
		}
		if _, _, err := parent.Derive("sealed-test/other").Open(livePurpose, v); !errors.Is(err, ErrInvalid) {
			t.Errorf("Derive of another label opens with %v, want ErrInvalid", err)
		}
		if _, _, err := parent.Open(livePurpose, v); !errors.Is(err, ErrInvalid) {
			t.Errorf("the parent opens a derived value with %v, want ErrInvalid", err)
		}
	})
}

// TestDeriveConcurrentWithCreateAndClose seals and opens on a derived Sealer
// while its key file creates its key and then closes, under the race
// detector: every call answers a value or ErrNoKey, and at least one Seal
// and Open round trip succeeds under the key before the close.
func TestDeriveConcurrentWithCreateAndClose(t *testing.T) {
	f := openKeyFile(t, filepath.Join(privateDir(t), "sealing.key"))
	d := f.Sealer().Derive(liveLabel)
	stop := make(chan struct{})
	worked := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				v, err := d.Seal(livePurpose, []byte("p"), time.Minute)
				if err != nil {
					if !errors.Is(err, ErrNoKey) {
						t.Errorf("Seal = %v, want nil or ErrNoKey", err)
					}
					continue
				}
				p, _, err := d.Open(livePurpose, v)
				switch {
				case err == nil && string(p) == "p":
					once.Do(func() { close(worked) })
				case !errors.Is(err, ErrNoKey):
					t.Errorf("Open = %q, %v; want p or ErrNoKey", p, err)
				}
			}
		})
	}
	if err := f.Create(t.Context()); err != nil {
		t.Error(err)
	}
	select {
	case <-worked:
	case <-time.After(10 * time.Second):
		t.Error("no Seal and Open round trip succeeded under the key")
	}
	if err := f.Close(); err != nil {
		t.Error(err)
	}
	close(stop)
	wg.Wait()
	checkNoKey(t, d)
}

// TestDeriveCloseDuringFirstCall closes the key file inside a derived
// Sealer's first call, after it read the parent's key and before it caches
// the derived one, while another call on it sees the closed parent: the
// first call answers ErrNoKey and leaves no derived key cached.
func TestDeriveCloseDuringFirstCall(t *testing.T) {
	f := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"))
	d := f.Sealer().Derive(liveLabel)
	derivedPublishHook = func() {
		derivedPublishHook = nil
		if err := f.Close(); err != nil {
			t.Error(err)
		}
		if ids := d.KeyIDs(); ids.Current != "" {
			t.Errorf("KeyIDs after Close = %+v, want none", ids)
		}
	}
	t.Cleanup(func() { derivedPublishHook = nil })
	if v, err := d.SealAtRest(livePurpose, []byte("p")); !errors.Is(err, ErrNoKey) {
		t.Errorf("SealAtRest across the Close = %q, %v; want ErrNoKey", v, err)
	}
	if d.src.derived.Load() != nil {
		t.Error("a derived key is cached after the key file closed")
	}
}
