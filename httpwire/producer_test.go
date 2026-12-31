package httpwire_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// producerAPI is the fixture with archive.export, a Raw write, bound to h,
// after edit.
func producerAPI(t *testing.T, edit func(*httpwire.Table), h http.HandlerFunc) (*httpwire.API, *logSink) {
	t.Helper()
	c := newCase(t)
	if edit != nil {
		edit(c.tb)
	}
	if h != nil {
		c.binds["archive.export"] = bindHandler("archive.export", h)
	}
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	return c.mustBuild(t), sink
}

// serveOver serves api on a real HTTP/1.1 listener, so a test reads what
// a client receives, and answers its client.
func serveOver(t *testing.T, api http.Handler) (*httptest.Server, *http.Client) {
	t.Helper()
	srv := httptest.NewServer(gateHandler(api))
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
	expectSession(req)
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
	})
	srv, cl := serveOver(t, api)
	status, body, err := post(t, cl, srv.URL+"/api/archive/export")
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
	})
	srv, cl := serveOver(t, api)
	status, body, err := post(t, cl, srv.URL+"/api/archive/export")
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
	})
	srv, cl := serveOver(t, api)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive/export", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	expectSession(req)
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatalf("the client read no answer: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError || resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("Account-Hint") != fixtureExpect {
		t.Errorf("answered %d Set-Cookie %q Account-Hint %q, want 500 with no cookie and the old hint", resp.StatusCode, resp.Header.Get("Set-Cookie"), resp.Header.Get("Account-Hint"))
	}
}

// A Raw handler does not reach the connection beneath the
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
	for name, path := range map[string]string{"a Raw handler": "/api/archive/export"} {
		t.Run(name, func(t *testing.T) {
			api, _ := producerAPI(t, nil, probe)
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

// The writer owns its headers in any ASCII case: a lowercase map key the
// app's middleware or a handler sets never goes beside the stamped field,
// and no field goes out as a trailer. A key folding to one only outside
// ASCII names no field and stays as set.
func TestOwnedHeadersMatchInAnyCase(t *testing.T) {
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h["wire-version"] = []string{"stale"}
		h["account-hint"] = []string{`"GCeNNWzHjTlMS4OcIz2OHA"`}
		h["x-request-id"] = []string{"stripped"}
		h["Wire-Verſion"] = []string{"lookalike"}
		h.Set("Trailer", "Wire-Version, X-Kept")
		h.Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		h.Set("Wire-Version", "late")
		h.Set(http.TrailerPrefix+"X-Request-Id", "late")
		h.Set("X-Kept", "yes")
	})
	mw := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["cache-control"] = []string{"public, max-age=60"}
		api.ServeHTTP(w, r)
	})
	rec := answer(mw, request(http.MethodPost, "/api/archive/export", "", "X-Request-Id", "req-p"))
	res := rec.Result()
	for k := range res.Header {
		if canon := http.CanonicalHeaderKey(k); k != canon && slices.Contains([]string{"Wire-Version", "Account-Hint", "X-Request-Id", "Cache-Control"}, canon) {
			t.Errorf("the answer carries %q beside the stamped field", k)
		}
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" || res.Header.Get("Wire-Version") != "1.0" || res.Header.Get("X-Request-Id") != "req-p" {
		t.Errorf("sent Cache-Control %q, Wire-Version %q and X-Request-Id %q, want no-store, the document's version and the inbound req-p", got, res.Header.Get("Wire-Version"), res.Header.Get("X-Request-Id"))
	}
	if got := res.Header["Wire-Verſion"]; !slices.Equal(got, []string{"lookalike"}) {
		t.Errorf("the lookalike key holds %q, want it as the handler set it", got)
	}
	if len(res.Trailer) != 0 {
		t.Errorf("trailers %v, want none", res.Trailer)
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
			})
			srv, cl := serveOver(t, api)
			var got1xx atomic.Int64
			req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
				Got1xxResponse: func(int, textproto.MIMEHeader) error { got1xx.Add(1); return nil },
			}), http.MethodPost, srv.URL+"/api/archive/export", http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			expectSession(req)
			resp, err := cl.Do(req)
			if err != nil {
				t.Fatalf("the client read no answer: %v", err)
			}
			defer resp.Body.Close()
			if got1xx.Load() != 0 || resp.StatusCode != http.StatusOK {
				t.Errorf("the client read %d informational answers and a %d, want none and the 200", got1xx.Load(), resp.StatusCode)
			}
			switch dropped := sink.named("httpwire.handler.switch_dropped"); {
			case code != http.StatusSwitchingProtocols:
				if len(dropped) != 0 {
					t.Errorf("a %d logged %v, want no dropped switch", code, dropped)
				}
			case len(dropped) != 1 || dropped[0].level != slog.LevelError || !strings.Contains(fmt.Sprint(dropped[0].fields["detail"]), "status 101"):
				t.Errorf("logged %v, want one ERROR whose detail names the status 101", dropped)
			}
		})
	}
}

// A declared length is held to exactly its bytes: a write past it is
// refused with http.ErrContentLength and fails the answer even when the
// producer returns, so the client never reads a cut answer as whole.
func TestAWritePastTheDeclaredLengthIsRefused(t *testing.T) {
	excess := make(chan error, 1)
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Length", "4")
		_, _ = w.Write([]byte("ABCD"))
		_, err := w.Write([]byte("X"))
		excess <- err
	})
	srv, cl := serveOver(t, api)
	status, body, err := post(t, cl, srv.URL+"/api/archive/export")
	if err == nil {
		t.Errorf("the client read %d %q whole, want the started answer aborted", status, body)
	}
	if got := <-excess; !errors.Is(got, http.ErrContentLength) {
		t.Errorf("the write past the length answered %v, want http.ErrContentLength", got)
	}
}

// A HEAD answer's final headers wait for the producer like a body's last
// byte: a HEAD whose producer writes, flushes and then fails answers
// internal_error, never a complete success.
func TestAHeadWaitsForTheProducer(t *testing.T) {
	api := cacheAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write([]byte("RIFF"))
		_ = http.NewResponseController(w).Flush()
		panic("the poster failed after its headers")
	})
	srv := httptest.NewServer(gateHandler(api))
	srv.Config.ErrorLog = nil
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, srv.URL+"/api/poster", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	expectSession(req)
	resp, err := srv.Client().Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Errorf("HEAD answered a complete 200 from a failed producer")
		}
	}
}

// A Raw upload read past its cap is answered upload_over_cap whatever the
// handler had started, while nothing of its answer went out.
func TestARawUploadPastItsCapAfterAStatus(t *testing.T) {
	api, runs := rawWriteAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(io.Discard, r.Body)
	})
	rec := answer(api, chunked("123456789"))
	if rec.Code != http.StatusRequestEntityTooLarge || codeOf(t, rec) != "upload_over_cap" || *runs != 1 {
		t.Errorf("answered %d %s after %d runs, want 413 upload_over_cap", rec.Code, rec.Body, *runs)
	}
}

// A bytes row's body is required, so an empty one, announced or not, is
// refused as bad_body before the handler runs.
func TestAnEmptyUploadIsRefused(t *testing.T) {
	for name, r := range map[string]*http.Request{"announced": exportUpload(""), "unannounced": chunked("")} {
		t.Run(name, func(t *testing.T) {
			api, runs := rawWriteAPI(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			rec := answer(api, r)
			if rec.Code != http.StatusBadRequest || codeOf(t, rec) != "bad_body" || *runs != 0 {
				t.Errorf("answered %d %s after %d runs, want 400 bad_body and no run", rec.Code, rec.Body, *runs)
			}
		})
	}
}

// A producer bound with BindProducer reports its failure by returning it:
// before anything went out the answer is internal_error, after a prefix
// the connection aborts, so the client never reads the prefix as whole.
func TestAProducerErrorIsNeverASuccess(t *testing.T) {
	fail := errors.New("the source went away")
	for name, tc := range map[string]struct {
		prefix bool
	}{"before any byte": {false}, "after a prefix": {true}} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, _ *http.Request, _ httpwire.NoParts) error {
				w.Header().Set("Content-Type", "application/zip")
				if tc.prefix {
					_, _ = w.Write([]byte("PK"))
					_ = http.NewResponseController(w).Flush()
				}
				return fail
			})
			c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
			srv, cl := serveOver(t, c.mustBuild(t))
			status, body, err := post(t, cl, srv.URL+"/api/archive/export")
			switch {
			case tc.prefix && err == nil:
				t.Errorf("the client read a whole %d %q after the producer failed", status, body)
			case !tc.prefix && (err != nil || status != http.StatusInternalServerError || !strings.Contains(string(body), `"internal_error"`)):
				t.Errorf("answered %d %s %v, want 500 internal_error", status, body, err)
			}
		})
	}
}

// A bodiless status carries no body: a write after a 204 or 304 answers
// http.ErrBodyNotAllowed and sends nothing.
func TestABodilessStatusCarriesNoBody(t *testing.T) {
	for _, code := range []int{http.StatusNoContent, http.StatusNotModified} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var err error
			api := cacheAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", `"v1"`)
				w.WriteHeader(code)
				_, err = w.Write([]byte("RIFF"))
			})
			rec := answer(api, request(http.MethodGet, "/api/poster", "", "If-None-Match", `"v1"`))
			if rec.Code != code || rec.Body.Len() != 0 || !errors.Is(err, http.ErrBodyNotAllowed) {
				t.Errorf("answered %d %q, the write %v; want %d with no body and http.ErrBodyNotAllowed", rec.Code, rec.Body, err, code)
			}
		})
	}
}

// A form a Raw producer parses from its upload is removed when the request
// ends, its temporary files included: net/http cleans only the form of the
// request it served, not the producer's copy.
func TestAProducersParsedFormIsRemoved(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(bytes.Repeat([]byte("x"), 4096))
	_ = mw.Close()
	parsed := false
	api, _ := producerAPI(t, func(tb *httpwire.Table) {
		ep := rowOf(tb, "archive.export")
		ep.RequestTypes, ep.MaxBody = []string{"multipart/form-data"}, 1<<20
	}, func(w http.ResponseWriter, r *http.Request) {
		parsed = r.ParseMultipartForm(1) == nil
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	})
	rec := answer(api, request(http.MethodPost, "/api/archive/export", body.String(), "Content-Type", mw.FormDataContentType()))
	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !parsed || len(left) != 0 {
		t.Errorf("answered %d, parsed %v, left %d temporary files; want 200, parsed and none", rec.Code, parsed, len(left))
	}
}
