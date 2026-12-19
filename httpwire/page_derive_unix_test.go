//go:build unix

package httpwire_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sealed/v2"
)

// openKeyFile opens a key file under a new private directory, with opts,
// and creates its key when create is set.
func openKeyFile(t *testing.T, create bool, opts ...sealed.KeyFileOption) *sealed.KeyFile {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "keys")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	kf, err := sealed.OpenKeyFile(t.Context(), filepath.Join(dir, "cursor.key"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kf.Close() })
	if create {
		if err := kf.Create(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return kf
}

// sealHandle seals a handle for ttl in a handles row's handler, answering
// it, or the error's text after "error ".
func sealHandle(t *testing.T, s *pageStore, ttl time.Duration) string {
	t.Helper()
	return sealOn(t, s, "/api/handles/seal", sessionA, func(ctx context.Context) string {
		v, err := httpwire.Seal(ctx, "state", []byte("payload"), ttl)
		if err != nil {
			return "error " + err.Error()
		}
		return v
	})
}

// openHandle answers what Open gave for v in a handles row's handler.
func openHandle(t *testing.T, s *pageStore, v string) string {
	t.Helper()
	return sealOn(t, s, "/api/handles/seal", sessionA, func(ctx context.Context) string {
		return describe(httpwire.Open(ctx, "state", v))
	})
}

// TestHTTPWireSealsUnderItsOwnDerivedKey: New seals every cursor and handle
// under Derive("httpwire/v1") of WithSealer's sealer, never the sealer
// itself, so a key file's WithLongestTTL never bounds httpwire's 24-hour
// cursors or a handler's handle (sealed's Derive godoc: a derived Sealer
// holds no ttl bound).
func TestHTTPWireSealsUnderItsOwnDerivedKey(t *testing.T) {
	const purpose sealed.Purpose = "k10g/probe"
	kf := openKeyFile(t, true, sealed.WithLongestTTL(time.Hour))
	parent := kf.Sealer()
	s := newPageStore(t, 10, httpwire.WithSealer(parent))
	for name, check := range map[string]func(t *testing.T){
		"a list pages twice under a key file bounded to an hour": func(t *testing.T) {
			c := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
			next := pageOf(t, s.get(withCursor("/api/items", c, "limit", "3"), sessionA))
			wantPage(t, next, span(4, 6), 3, 10)
			wantPage(t, pageOf(t, s.get(withCursor("/api/items", next.NextCursor, "limit", "3"), sessionA)), span(7, 9), 6, 10)
		},
		"a handle sealed past the key file's bound opens": func(t *testing.T) {
			if got := openHandle(t, s, sealHandle(t, s, 2*time.Hour)); got != "opened payload" {
				t.Errorf("Open = %s, want opened payload", got)
			}
		},
		"a value Derive(httpwire/v1) sealed opens": func(t *testing.T) {
			v, err := parent.Derive("httpwire/v1").Seal(purpose, []byte("p"), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := httpwire.SealerOf(s.api).Open(purpose, v); err != nil {
				t.Errorf("Open = %v, want it to open", err)
			}
		},
		"a value the passed sealer sealed does not open": func(t *testing.T) {
			v, err := parent.Seal(purpose, []byte("p"), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := httpwire.SealerOf(s.api).Open(purpose, v); !errors.Is(err, sealed.ErrInvalid) {
				t.Errorf("Open = %v, want sealed.ErrInvalid", err)
			}
		},
	} {
		t.Run(name, check)
	}
}

// TestTheDerivedKeyFollowsTheKeyFile: New takes a key file with no key yet,
// list reads answer sealing_key_unavailable until a key created after New,
// then pages and handles seal and open with no restart, and once the key
// file closes list reads answer sealing_key_unavailable again (sealed's
// Derive godoc: it follows its parent's key and its close).
func TestTheDerivedKeyFollowsTheKeyFile(t *testing.T) {
	kf := openKeyFile(t, false)
	s := newPageStore(t, 10, httpwire.WithSealer(kf.Sealer()))
	var cursor, handle string
	for _, step := range []struct {
		act   func(t *testing.T)
		check func(t *testing.T)
		name  string
	}{
		{name: "keyless: a first page", check: func(t *testing.T) { wantKeyless(t, s.get("/api/items?limit=3", sessionA)) }},
		{name: "keyless: a handler's Seal", check: func(t *testing.T) {
			if got := sealHandle(t, s, time.Hour); got != "error httpwire: Seal: "+sealed.ErrNoKey.Error() {
				t.Errorf("Seal = %q, want sealed.ErrNoKey", got)
			}
		}},
		{
			name: "a key created after New: a page seals its cursor", act: func(t *testing.T) {
				if err := kf.Create(t.Context()); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T) { cursor = pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor },
		},
		{name: "the cursor opens", check: func(t *testing.T) {
			wantPage(t, pageOf(t, s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA)), span(4, 6), 3, 10)
		}},
		{name: "a handle seals and opens", check: func(t *testing.T) {
			handle = sealHandle(t, s, time.Hour)
			if got := openHandle(t, s, handle); got != "opened payload" {
				t.Errorf("Open = %s, want opened payload", got)
			}
		}},
		{
			name: "closed: the cursor's page", act: func(t *testing.T) {
				if err := kf.Close(); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T) { wantKeyless(t, s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA)) },
		},
		{name: "closed: a first page", check: func(t *testing.T) { wantKeyless(t, s.get("/api/items?limit=3", sessionA)) }},
	} {
		if step.act != nil {
			step.act(t)
		}
		t.Run(step.name, step.check)
	}
}
