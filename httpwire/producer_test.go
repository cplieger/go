package httpwire_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// producerAPI is the fixture with archive.export, a Raw write, bound to h
// and the mount answering through m, after edit.
func producerAPI(t *testing.T, edit func(*httpwire.Table), h, m http.HandlerFunc) (*httpwire.API, *logSink) {
	t.Helper()
	c := newCase(t)
	if edit != nil {
		edit(c.tb)
	}
	if m != nil {
		c.tb.Mounts[0].Handler = m
	}
	if h != nil {
		c.binds["archive.export"] = httpwire.BindRaw("archive.export", h)
	}
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	return c.mustBuild(t), sink
}

// serveOver serves api on a real HTTP/1.1 listener, so a test reads what
// a client receives, and answers its client.
func serveOver(t *testing.T, api http.Handler) (*httptest.Server, *http.Client) {
	t.Helper()
	srv := httptest.NewServer(api)
	srv.Config.ErrorLog = nil
	t.Cleanup(srv.Close)
	return srv, srv.Client()
}

// post answers the status and body a client reads for a POST to url.
func post(t *testing.T, cl *http.Client, url string) (int, []byte, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

// A Raw answer of a declared length is never complete for a producer that
// fails after writing it: its last byte waits for the handler's return.
func TestAProducerFailingAfterItsLastByteNeverCompletes(t *testing.T) {
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Length", "4")
		_, _ = w.Write([]byte("PKPK"))
		_ = http.NewResponseController(w).Flush()
		panic("the export failed after its last byte")
	}, nil)
	srv, cl := serveOver(t, api)
	status, body, err := post(t, cl, srv.URL+"/api/archive")
	if err == nil && status == http.StatusOK && string(body) == "PKPK" {
		t.Errorf("the client read a whole 200 %q from a failed producer", body)
	}
}

// A bodiless answer's final headers wait for the producer too: one that
// flushes a 204 and then fails answers internal_error.
func TestABodilessAnswerWaitsForTheProducer(t *testing.T) {
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		_ = http.NewResponseController(w).Flush()
		panic("the producer failed after its 204")
	}, nil)
	srv, cl := serveOver(t, api)
	status, body, err := post(t, cl, srv.URL+"/api/archive")
	if err != nil || status != http.StatusInternalServerError || !strings.Contains(string(body), `"internal_error"`) {
		t.Errorf("answered %d %s %v, want 500 internal_error", status, body, err)
	}
}

// A SetsCredential answer holds its cookie and its new hint until the
// handler returns: one that flushes a sign-in and then fails sets nothing.
func TestASetsCredentialAnswerWaitsForTheProducer(t *testing.T) {
	sets := func(tb *httpwire.Table) { row(tb, "archive.export").SetsCredential = true }
	api, _ := producerAPI(t, sets, func(w http.ResponseWriter, r *http.Request) {
		httpwire.SetAccountHint(r.Context(), newHint)
		w.Header().Set("Set-Cookie", "session=new; Path=/; HttpOnly")
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		_ = http.NewResponseController(w).Flush()
		panic("the sign-in failed to commit")
	}, nil)
	srv, cl := serveOver(t, api)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Account-Expect", `""`)
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatalf("the client read no answer: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError || resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("Account-Hint") != `""` {
		t.Errorf("answered %d Set-Cookie %q Account-Hint %q, want 500 with no cookie and the old hint", resp.StatusCode, resp.Header.Get("Set-Cookie"), resp.Header.Get("Account-Hint"))
	}
}

// A mount answer that returns having written no final status is the 200
// net/http would send, stamped with the writer's headers.
func TestAMountAnswerWritingNothingIsStamped(t *testing.T) {
	for name, m := range map[string]http.HandlerFunc{
		"nothing":          func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Cache-Control", "public, max-age=60") },
		"only early hints": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusEarlyHints) },
	} {
		t.Run(name, func(t *testing.T) {
			api, _ := producerAPI(t, nil, nil, m)
			rec := answer(api, request(http.MethodGet, "/api/auth/keys", ""))
			if rec.Code != http.StatusOK || rec.Header().Get("Wire-Version") == "" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("answered %d Wire-Version %q Cache-Control %q, want a stamped no-store 200", rec.Code, rec.Header().Get("Wire-Version"), rec.Header().Get("Cache-Control"))
			}
		})
	}
}

// Neither a Raw handler nor a mount reaches the connection beneath the
// writer: nothing unwraps to it and a hijack is refused, while a write
// deadline still applies.
func TestNoProducerReachesTheConnection(t *testing.T) {
	var hijack, deadline, unwrap atomic.Value
	probe := func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		_, _, err := rc.Hijack()
		hijack.Store(errors.Is(err, http.ErrNotSupported))
		deadline.Store(rc.SetWriteDeadline(time.Time{}) == nil)
		_, ok := w.(interface{ Unwrap() http.ResponseWriter })
		unwrap.Store(ok)
		w.WriteHeader(http.StatusNoContent)
	}
	for name, path := range map[string]string{"a Raw handler": "/api/archive", "a mount": "/api/auth/keys"} {
		t.Run(name, func(t *testing.T) {
			api, _ := producerAPI(t, nil, probe, probe)
			srv, cl := serveOver(t, api)
			if _, _, err := post(t, cl, srv.URL+path); err != nil {
				t.Fatal(err)
			}
			if hijack.Load() != true || deadline.Load() != true || unwrap.Load() != false {
				t.Errorf("hijack refused %v, deadline set %v, Unwrap offered %v; want true, true, false", hijack.Load(), deadline.Load(), unwrap.Load())
			}
		})
	}
}

// The writer owns its headers whatever their case and refuses them as
// trailers: a lowercase map key the app's middleware or a handler sets
// never goes beside the stamped field, a lowercase Set-Cookie keeps a
// Cacheable answer no-store, and no owned field is declared or sent as a
// trailer.
func TestOwnedHeadersMatchInAnyCase(t *testing.T) {
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h["wire-version"] = []string{"stale"}
		h["account-hint"] = []string{`"bWlkZGxld2FyZW1pZGRsZXdh"`}
		h["x-request-id"] = []string{"stripped"}
		h.Set("Trailer", "Wire-Version, X-Kept")
		h.Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		h.Set("Wire-Version", "late")
		h.Set(http.TrailerPrefix+"X-Request-Id", "late")
		h.Set("X-Kept", "yes")
	}, nil)
	mw := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["cache-control"] = []string{"public, max-age=60"}
		api.ServeHTTP(w, r)
	})
	rec := answer(mw, request(http.MethodPost, "/api/archive", ""))
	for k := range rec.Header() {
		if lk := strings.ToLower(k); k != http.CanonicalHeaderKey(k) && (lk == "wire-version" || lk == "account-hint" || lk == "x-request-id" || lk == "cache-control") {
			t.Errorf("the answer carries %q beside the stamped field", k)
		}
	}
	tr := rec.Result().Trailer
	if tr.Get("Wire-Version") != "" || tr.Get("X-Request-Id") != "" || tr.Get("X-Kept") != "yes" {
		t.Errorf("trailers %v, want X-Kept only", tr)
	}

	capi := cacheAPI(t, true, func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["set-cookie"] = []string{"seen=1"}
		cacheHandler("public, max-age=60")(w, httptest.NewRequest(http.MethodGet, "/", nil))
	})
	if got := answer(capi, request(http.MethodGet, "/api/poster", "")).Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("a Cacheable answer with a lowercase set-cookie has Cache-Control %q, want no-store", got)
	}
}

// An informational answer a handler writes is not sent, since it would
// carry the handler's fields before the writer stamps any, and a 101 is
// refused and logged: rows take no protocol switch.
func TestInformationalAnswersAreNotSent(t *testing.T) {
	for name, code := range map[string]int{"early hints": http.StatusEarlyHints, "a protocol switch": http.StatusSwitchingProtocols} {
		t.Run(name, func(t *testing.T) {
			api, sink := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Link", "</secret>; rel=preload")
				w.WriteHeader(code)
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
			}, nil)
			srv, cl := serveOver(t, api)
			var got1xx atomic.Int64
			req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
				Got1xxResponse: func(int, textproto.MIMEHeader) error { got1xx.Add(1); return nil },
			}), http.MethodPost, srv.URL+"/api/archive", http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := cl.Do(req)
			if err != nil {
				t.Fatalf("the client read no answer: %v", err)
			}
			defer resp.Body.Close()
			if got1xx.Load() != 0 || resp.StatusCode != http.StatusOK {
				t.Errorf("the client read %d informational answers and a %d, want none and the 200", got1xx.Load(), resp.StatusCode)
			}
			if logged := sink.has("ERROR", "101"); logged != (code == http.StatusSwitchingProtocols) {
				t.Errorf("logged a 101 at ERROR: %v; log %q", logged, sink.all())
			}
		})
	}
}
