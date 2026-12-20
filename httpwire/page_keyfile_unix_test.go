//go:build unix

package httpwire_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sealed/v2"
)

// TestAClosedKeyFileAnswersSealingKeyUnavailable closes the key file under
// a running API: its Sealer then holds no key, which is the server's fault,
// so no answer tells the client to drop its cursor.
func TestAClosedKeyFileAnswersSealingKeyUnavailable(t *testing.T) {
	sink := &logSink{}
	s, kf := keyFileStore(t, httpwire.WithLogger(slog.New(sink)))
	c := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
	handle := sealOn(t, s, "/api/handles/seal", sessionA, func(ctx context.Context) string {
		v, err := httpwire.Seal(ctx, "state", []byte("payload"), time.Hour)
		if err != nil {
			return "error " + err.Error()
		}
		return v
	})
	if err := kf.Close(); err != nil {
		t.Fatal(err)
	}
	t.Run("a cursor", func(t *testing.T) {
		n := s.runs()
		rec := s.get(withCursor("/api/items", c, "limit", "3"), sessionA)
		wantKeyless(t, rec)
		if s.runs() != n {
			t.Error("the handler ran")
		}
		if !sink.has("ERROR", "row=items.list") {
			t.Errorf("no ERROR line naming the row: %q", sink.all())
		}
	})
	t.Run("a first page", func(t *testing.T) {
		wantKeyless(t, s.get("/api/items?limit=3", sessionA))
	})
	t.Run("Seal", func(t *testing.T) {
		got := sealOn(t, s, "/api/handles/seal", sessionA, func(ctx context.Context) string {
			_, err := httpwire.Seal(ctx, "state", []byte("payload"), time.Hour)
			return strconv.FormatBool(errors.Is(err, sealed.ErrNoKey))
		})
		if got != "true" {
			t.Error("Seal did not answer sealed.ErrNoKey")
		}
	})
	t.Run("Open", func(t *testing.T) {
		got := sealOn(t, s, "/api/handles/seal", sessionA, func(ctx context.Context) string {
			_, err := httpwire.Open(ctx, "state", handle)
			return strconv.FormatBool(errors.Is(err, sealed.ErrNoKey) && !errors.Is(err, httpwire.ErrSealed))
		})
		if got != "true" {
			t.Error("Open did not answer sealed.ErrNoKey, apart from ErrSealed")
		}
	})
}

// keyFileStore serves pageStore under a new key file's Sealer.
func keyFileStore(t *testing.T, opts ...httpwire.Option) (*pageStore, *sealed.KeyFile) {
	t.Helper()
	kf := openKeyFile(t, true)
	return newPageStore(t, 10, append([]httpwire.Option{httpwire.WithSealer(kf.Sealer())}, opts...)...), kf
}

func TestABoundCursorOpensAfterARestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "cursor.key")
	open := func() *sealed.KeyFile {
		kf, err := sealed.OpenKeyFile(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = kf.Close() })
		return kf
	}
	first := open()
	if err := first.Create(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := newPageStore(t, 10, httpwire.WithSealer(first.Sealer()))
	s.setBind([]byte("generation 1"))
	cursor := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	s.api = s.build(t, httpwire.WithSealer(open().Sealer()))
	wantPage(t, pageOf(t, s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA)), span(4, 6), 3, 10)
}

// TestAKeyLostInsideAListHandlerIsAHandlerFailure closes the key file after
// the handler opened its cursor, as a shutdown can: the handler has run, so
// its SealNext's sealed.ErrNoKey answers internal_error, never a code saying
// nothing ran.
func TestAKeyLostInsideAListHandlerIsAHandlerFailure(t *testing.T) {
	s, kf := keyFileStore(t)
	s.answer = func(c listCall) (httpwire.List[entry], error) {
		if _, _, err := c.OpenCursor(nil); err != nil {
			return httpwire.List[entry]{}, err
		}
		if err := kf.Close(); err != nil {
			t.Error(err)
		}
		_, err := c.SealNext([]byte("3"))
		return httpwire.List[entry]{}, err
	}
	rec := s.get("/api/items?limit=3", sessionA)
	if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
		t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
	}
	if s.runs() != 1 {
		t.Errorf("the handler ran %d times, want once", s.runs())
	}
}

func TestAKeyLostBeforeOpenCursorAnswersSealingKeyUnavailable(t *testing.T) {
	s, kf := keyFileStore(t)
	cursor := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
	var opened error
	s.answer = func(c listCall) (httpwire.List[entry], error) {
		if err := kf.Close(); err != nil {
			t.Error(err)
		}
		_, _, opened = c.OpenCursor(nil)
		e, ok := errors.AsType[*httpwire.Error](opened)
		if !ok || e == nil || e.Code != "sealing_key_unavailable" {
			t.Fatalf("OpenCursor answered %v, want an *Error with sealing_key_unavailable", opened)
		}
		e.Code, e.Message, e.RetryAfter = "cursor_invalid", "edited", time.Hour
		return httpwire.List[entry]{}, opened
	}
	rec := s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA)
	wantKeyless(t, rec)
	if env := envelopeOf(t, rec); env.Message != "the server's sealing key is not loaded" {
		t.Errorf("message %q, want the binder's own", env.Message)
	}
	for name, rewrite := range map[string]func(*httpwire.Error) error{
		"a copy of it": func(e *httpwire.Error) error { return new(*e) },
		"one made":     func(*httpwire.Error) error { return &httpwire.Error{Code: "sealing_key_unavailable"} },
	} {
		t.Run(name+" after the refusal", func(t *testing.T) {
			s, kf := keyFileStore(t)
			cursor := pageOf(t, s.get("/api/items?limit=3", sessionA)).NextCursor
			s.answer = func(c listCall) (httpwire.List[entry], error) {
				if err := kf.Close(); err != nil {
					t.Error(err)
				}
				_, _, err := c.OpenCursor(nil)
				e, ok := errors.AsType[*httpwire.Error](err)
				if !ok || e == nil || e.Code != "sealing_key_unavailable" {
					t.Fatalf("OpenCursor answered %v, want an *Error with sealing_key_unavailable", err)
				}
				return httpwire.List[entry]{}, rewrite(e)
			}
			rec := s.get(withCursor("/api/items", cursor, "limit", "3"), sessionA)
			if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
				t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
			}
		})
	}
	t.Run("one the handler made after a successful open", func(t *testing.T) {
		s := newPageStore(t, 10)
		s.answer = func(c listCall) (httpwire.List[entry], error) {
			if _, _, err := c.OpenCursor(nil); err != nil {
				t.Fatalf("OpenCursor: %v", err)
			}
			return httpwire.List[entry]{}, &httpwire.Error{Code: "sealing_key_unavailable"}
		}
		rec := s.get("/api/items?limit=3", sessionA)
		if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
			t.Errorf("answered %d %q, want 500 internal_error", rec.Code, env.Code)
		}
	})
}
