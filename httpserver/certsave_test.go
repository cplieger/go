//go:build unix

package httpserver

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
)

// failingReader fails every read, so the next certificate issue fails.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// setRand swaps the store's randomness source under its save lock.
func setRand(t *testing.T, c *Certs, r io.Reader) {
	t.Helper()
	c.mu.Lock()
	prev := c.rand
	c.rand = r
	c.mu.Unlock()
	t.Cleanup(func() { c.mu.Lock(); c.rand = prev; c.mu.Unlock() })
}

func list(t *testing.T, publicURLs ...string) *Authorities {
	t.Helper()
	a, refused := NewAuthorities(publicURLs, nil)
	if len(refused.PublicURLs) != 0 {
		t.Fatalf("refused %v", refused.PublicURLs)
	}
	return a
}

// unchanged reports what a refused Save must leave as it was.
func unchanged(t *testing.T, f *certsFixture, c *Certs, a *Authorities, fp [32]byte, leaf []byte) {
	t.Helper()
	if c.Authorities() != a {
		t.Error("the live list changed")
	}
	if c.ServingFingerprint() != fp {
		t.Error("the served leaf changed")
	}
	if !bytes.Equal(f.read(t, leafFileName), leaf) {
		t.Error("the leaf file changed")
	}
}

func TestSaveRefusedAtTheStageChangesNothing(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	a, fp, leaf := c.Authorities(), c.ServingFingerprint(), f.read(t, leafFileName)
	setRand(t, c, failingReader{})
	called := false
	if err := c.Save(list(t, "https://app.example"), func() error { called = true; return nil }); err == nil {
		t.Fatal("Save: nil, want the issue error")
	}
	if called {
		t.Error("persist ran after a failed stage")
	}
	unchanged(t, f, c, a, fp, leaf)
}

func TestSaveWhosePersistFailsChangesNothing(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	a, fp, leaf := c.Authorities(), c.ServingFingerprint(), f.read(t, leafFileName)
	errStore := errors.New("store full")
	if err := c.Save(list(t, "https://app.example"), func() error { return errStore }); !errors.Is(err, errStore) {
		t.Fatalf("Save: %v, want persist's error", err)
	}
	unchanged(t, f, c, a, fp, leaf)
}

func TestSaveWhoseLeafFileFailsRollsForward(t *testing.T) {
	f := newCertsFixture(t)
	c, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	oldFP, oldLeaf := c.ServingFingerprint(), f.read(t, leafFileName)
	a := list(t, "https://app.example")
	restore := writeKeyFile
	failLeafWrites(t)
	if err := c.Save(a, func() error { return nil }); err == nil {
		t.Fatal("Save: nil, want the leaf-file error")
	}
	if c.Authorities() != a || c.ServingFingerprint() == oldFP {
		t.Fatal("the persisted list is not live")
	}
	if !slices.Contains(liveLeaf(t, c).DNSNames, "app.example") {
		t.Error("the live leaf does not name the saved list")
	}
	if !bytes.Equal(f.read(t, leafFileName), oldLeaf) {
		t.Error("the failed write changed the leaf file")
	}
	if c.Facts().LeafFileUnwrittenSince.IsZero() {
		t.Error("LeafFileUnwrittenSince is zero after the failed write")
	}
	writeKeyFile = restore

	t.Run("a second Save repairs it", func(t *testing.T) {
		if err := c.Save(a, func() error { return nil }); err != nil {
			t.Fatalf("Save: %v", err)
		}
		if got := f.pair(t, leafFileName); fingerprint(got.cert.Raw) != c.ServingFingerprint() {
			t.Error("the leaf file is not the served leaf")
		}
		if !c.Facts().LeafFileUnwrittenSince.IsZero() {
			t.Error("the condition did not clear")
		}
	})
	t.Run("a restart repairs it", func(t *testing.T) {
		failLeafWrites(t)
		_ = c.Save(list(t, "https://next.example"), func() error { return nil })
		writeKeyFile = restore
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		c2 := f.mustOpen(t, "https://next.example")
		got := f.pair(t, leafFileName)
		if fingerprint(got.cert.Raw) != c2.ServingFingerprint() || !slices.Contains(got.cert.DNSNames, "next.example") {
			t.Error("the restart left no leaf file for the persisted list")
		}
		if !c2.Facts().LeafFileUnwrittenSince.IsZero() {
			t.Error("the condition is raised after the restart wrote the file")
		}
	})
}

func TestSaveConcurrentEndsWithTheLaterSave(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	var mu sync.Mutex
	var persisted *Authorities
	var wg sync.WaitGroup
	for _, u := range []string{"https://one.example", "https://two.example"} {
		a := list(t, u)
		wg.Go(func() {
			if err := c.Save(a, func() error { mu.Lock(); persisted = a; mu.Unlock(); return nil }); err != nil {
				t.Errorf("Save: %v", err)
			}
		})
	}
	wg.Wait()
	if c.Authorities() != persisted {
		t.Error("the live list is not the one persisted last")
	}
	host := persisted.entries[0].host
	if !slices.Contains(liveLeaf(t, c).DNSNames, host) {
		t.Errorf("the live leaf does not name %s", host)
	}
}

// taggedHandler is a gate handler a test can tell apart by pointer.
type taggedHandler struct{ a *Authorities }

func (*taggedHandler) ServeHTTP(http.ResponseWriter, *http.Request) {}

func TestSaveBuildsEachRegisteredGate(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	var fail bool
	i, err := c.register(func(a *Authorities) (http.Handler, error) {
		if fail {
			return nil, errors.New("httpserver: gate refused")
		}
		return &taggedHandler{a: a}, nil
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	h, ok := c.gen.Load().gate(i).(*taggedHandler)
	if !ok || h.a != c.Authorities() {
		t.Fatal("register did not build the gate for the live list")
	}
	a := list(t, "https://app.example")
	if err := c.Save(a, func() error { return nil }); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if h, ok := c.gen.Load().gate(i).(*taggedHandler); !ok || h.a != a {
		t.Error("the Save did not rebuild the gate for its list")
	}

	t.Run("a failing builder refuses the Save", func(t *testing.T) {
		fail = true
		before, fp := c.gen.Load().gate(i), c.ServingFingerprint()
		called := false
		if err := c.Save(list(t, "https://next.example"), func() error { called = true; return nil }); err == nil {
			t.Fatal("Save: nil, want the builder's error")
		}
		if called || c.Authorities() != a || c.ServingFingerprint() != fp || c.gen.Load().gate(i) != before {
			t.Error("a refused Save changed something")
		}
	})
}
