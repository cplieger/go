package httpwire_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// overEach serves h on a real HTTP/1.1 and a real HTTP/2 listener and runs
// fn against each.
func overEach(t *testing.T, h http.Handler, fn func(t *testing.T, srv *httptest.Server)) {
	t.Helper()
	for _, proto := range []string{"HTTP/1.1", "HTTP/2"} {
		t.Run(proto, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(gateHandler(h))
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			if proto == "HTTP/2" {
				srv.EnableHTTP2 = true
				srv.StartTLS()
			} else {
				srv.Start()
			}
			t.Cleanup(srv.Close)
			fn(t, srv)
		})
	}
}

// fetched is what a client read: the answer's status and headers, its
// body, and the error reading it ended with.
type fetched struct {
	header http.Header
	err    error
	body   string
	status int
}

// fetch sends method to path on srv, following no redirect, and reads the
// whole answer.
func fetch(t *testing.T, srv *httptest.Server, method, path string) fetched {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	expectSession(req)
	cl := srv.Client()
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cl.Do(req)
	if err != nil {
		return fetched{err: err}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return fetched{status: resp.StatusCode, header: resp.Header, body: string(b), err: err}
}

// whole reports whether the client read a complete answer of status.
func (f fetched) whole(status int) bool { return f.err == nil && f.status == status }

// refused reports whether the client read a complete internal_error.
func (f fetched) refused() bool {
	return f.whole(http.StatusInternalServerError) && strings.Contains(f.body, `"internal_error"`)
}

// producing builds the fixture with row bound to p, after edit.
func producing(t *testing.T, edit func(*httpwire.Table), row string, p func(http.ResponseWriter, *http.Request) error) http.Handler {
	t.Helper()
	c := newCase(t)
	if edit != nil {
		edit(c.tb)
	}
	c.binds[row] = httpwire.BindProducer(row, func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error { return p(w, r) })
	c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
	return c.mustBuild(t)
}

var errProducer = errors.New("the source went away")

func setsCredential(row string) func(*httpwire.Table) {
	return func(tb *httpwire.Table) { rowOf(tb, row).SetsCredential = true }
}

// rowOf is row for a table edit.
func rowOf(tb *httpwire.Table, name string) *httpwire.Endpoint { return row(tb, name) }

// Test 1: the framing is fixed at the first final status, a declared
// length is exact, and a failed delivery aborts a started answer.
func TestTheFramingIsFixedAtTheFirstStatus(t *testing.T) {
	var wrote atomic.Pointer[error]
	for name, tc := range map[string]struct {
		edit    func(*httpwire.Table)
		wrap    func(http.Handler) http.Handler
		p       func(http.ResponseWriter, *http.Request) error
		check   func(fetched) bool
		row     string
		method  string
		path    string
		wantErr error // what the producer's refused write answered
	}{
		"header edits after the status go nowhere": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("X-Edit", "first")
				w.WriteHeader(http.StatusOK)
				w.Header().Set("X-Edit", "late")
				w.Header().Set("Location", "/late")
				_, err := w.Write([]byte("PK"))
				return err
			},
			check: func(f fetched) bool {
				return f.whole(http.StatusOK) && f.body == "PK" && f.header.Get("X-Edit") == "first" && f.header.Get("Location") == ""
			},
		},
		"Content-Length 0 refuses a body and the answer stays held": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Length", "0")
				_, err := w.Write([]byte("PK"))
				wrote.Store(&err)
				return errProducer
			},
			check: fetched.refused, wantErr: http.ErrContentLength,
		},
		"a held write past Content-Length 0 is internal_error though the producer returns nil": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Length", "0")
				_, err := w.Write([]byte("PK"))
				wrote.Store(&err)
				return nil
			},
			check: fetched.refused, wantErr: http.ErrContentLength,
		},
		"a started write past its length is aborted though the producer returns nil": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("Content-Length", "2")
				_, err := w.Write([]byte("PKPK"))
				wrote.Store(&err)
				return nil
			},
			check: func(f fetched) bool { return f.err != nil }, wantErr: http.ErrContentLength,
		},
		"an empty file is a whole empty answer": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("Content-Length", "0")
				_, err := w.Write(nil)
				return err
			},
			check: func(f fetched) bool { return f.whole(http.StatusOK) && f.body == "" },
		},
		"an empty write after an exact payload keeps it whole": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("Content-Length", "2")
				if _, err := w.Write([]byte("PK")); err != nil {
					return err
				}
				_, err := w.Write([]byte{})
				return err
			},
			check: func(f fetched) bool { return f.whole(http.StatusOK) && f.body == "PK" },
		},
		"a refusal after a planned length is whole": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, r *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("Content-Length", "4096")
				catalogOf(r).WriteError(w, r, &httpwire.Error{Code: "not_found", Message: "the source is gone"})
				return nil
			},
			check: func(f fetched) bool { return f.whole(http.StatusNotFound) && strings.Contains(f.body, `"not_found"`) },
		},
		"a refusal through an opaque writer after a prefix is aborted": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, r *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
				_ = http.NewResponseController(w).Flush()
				catalogOf(r).WriteError(opaqueWriter{w}, r, &httpwire.Error{Code: "not_found", Message: "the source is gone"})
				return nil
			},
			check: func(f fetched) bool { return f.err != nil },
		},
		"a refusal through an opaque writer after a held redirect replaces it": {
			row: "auth.sso", method: http.MethodGet, path: "/api/sso",
			p: func(w http.ResponseWriter, r *http.Request) error {
				http.Redirect(w, r, "/signed-in", http.StatusFound)
				catalogOf(r).WriteError(opaqueWriter{w}, r, &httpwire.Error{Code: "not_found", Message: "the flow is gone"})
				return nil
			},
			check: func(f fetched) bool { return f.refused() && f.header.Get("Location") == "" },
		},
		"a held answer declared one byte past 1 MiB is internal_error": {
			row: "auth.sso", method: http.MethodGet, path: "/api/sso",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Location", "/signed-in")
				w.Header().Set("Content-Length", strconv.Itoa(1<<20+1))
				w.WriteHeader(http.StatusFound)
				_, err := w.Write(bytes.Repeat([]byte("x"), 1<<20+1))
				return err
			},
			check: fetched.refused,
		},
		"a held short length is internal_error": {
			row: "auth.sso", method: http.MethodGet, path: "/api/sso",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Location", "/signed-in")
				w.Header().Set("Content-Length", "4")
				w.WriteHeader(http.StatusFound)
				_, err := w.Write([]byte("abc"))
				return err
			},
			check: fetched.refused,
		},
		"a started short length is aborted": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("Content-Length", "4")
				_, err := w.Write([]byte("PKP"))
				return err
			},
			check: func(f fetched) bool { return f.err != nil },
		},
		"a started short length behind Gzip is aborted": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			wrap: httpserver.Gzip(httpserver.WithGzipTypes("application/zip"), httpserver.WithGzipMinBytes(1)),
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("Content-Length", "4")
				_, err := w.Write([]byte("PKP"))
				return err
			},
			check: func(f fetched) bool { return f.err != nil },
		},
		"a write error from below aborts a started answer": {
			row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			wrap: failSecondWrite,
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("AB"))
				_ = http.NewResponseController(w).Flush()
				_, _ = w.Write([]byte("CD"))
				return nil
			},
			check: func(f fetched) bool { return f.err != nil },
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := producing(t, nil, tc.row, tc.p)
			if tc.wrap != nil {
				h = tc.wrap(h)
			}
			overEach(t, h, func(t *testing.T, srv *httptest.Server) {
				wrote.Store(nil)
				f := fetch(t, srv, tc.method, tc.path)
				if !tc.check(f) {
					t.Errorf("the client read %d %v %q (err %v)", f.status, f.header, f.body, f.err)
				}
				var got error
				if p := wrote.Load(); p != nil {
					got = *p
				}
				if tc.wantErr != nil && !errors.Is(got, tc.wantErr) {
					t.Errorf("the refused write answered %v, want %v", got, tc.wantErr)
				}
			})
		})
	}
}

// failSecondWrite is a middleware whose writer fails every body write
// after the first, as a connection gone mid-answer does.
func failSecondWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&failingWriter{ResponseWriter: w}, r)
	})
}

type failingWriter struct {
	http.ResponseWriter
	writes int
}

func (f *failingWriter) Write(p []byte) (int, error) {
	if f.writes++; f.writes > 1 {
		return 0, errors.New("the connection went away")
	}
	return f.ResponseWriter.Write(p)
}

func (f *failingWriter) Unwrap() http.ResponseWriter { return f.ResponseWriter }

// Test 2: nothing that makes an answer read as whole leaves before the
// producer returned nil.
func TestNoAnswerLooksCompleteBeforeTheProducerSucceeds(t *testing.T) {
	for name, tc := range map[string]struct {
		h     func(t *testing.T) http.Handler
		check func(fetched) bool
		row   string
		path  string
		meth  string
	}{
		"an unknown length flushed, then failing": {
			meth: http.MethodPost, path: "/api/archive/export",
			h: func(t *testing.T) http.Handler {
				return producing(t, nil, "archive.export", func(w http.ResponseWriter, _ *http.Request) error {
					w.Header().Set("Content-Type", "application/zip")
					_, _ = w.Write([]byte("PK"))
					_ = http.NewResponseController(w).Flush()
					return errProducer
				})
			},
			check: func(f fetched) bool { return f.err != nil },
		},
		"a redirect flushed, then failing": {
			meth: http.MethodGet, path: "/api/sso",
			h: func(t *testing.T) http.Handler {
				return producing(t, nil, "auth.sso", func(w http.ResponseWriter, r *http.Request) error {
					http.Redirect(w, r, "/signed-in", http.StatusFound)
					_ = http.NewResponseController(w).Flush()
					return errProducer
				})
			},
			check: func(f fetched) bool { return f.refused() && f.header.Get("Location") == "" },
		},
		"a HEAD flushed, then panicking": {
			meth: http.MethodHead, path: "/api/poster",
			h: func(t *testing.T) http.Handler {
				return cacheAPI(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("ETag", `"v1"`)
					w.Header().Set("Content-Type", "image/webp")
					_, _ = w.Write([]byte("RIFF"))
					_ = http.NewResponseController(w).Flush()
					panic("the poster failed after its headers")
				})
			},
			// A HEAD's held answer is replaced whole: a bodiless 500.
			check: func(f fetched) bool { return f.whole(http.StatusInternalServerError) && f.body == "" },
		},
		// Why no producer holds a recoverer: one inside it turns a panic
		// after a prefix into a nil return, which completes the prefix.
		"a recoverer inside the producer completes a prefix": {
			meth: http.MethodPost, path: "/api/archive/export",
			h: func(t *testing.T) http.Handler {
				inner := httpserver.Recoverer()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/zip")
					_, _ = w.Write([]byte("PK"))
					_ = http.NewResponseController(w).Flush()
					panic("the export failed")
				}))
				return producing(t, nil, "archive.export", func(w http.ResponseWriter, r *http.Request) error {
					inner.ServeHTTP(w, r)
					return nil
				})
			},
			check: func(f fetched) bool { return f.whole(http.StatusOK) && f.body == "PK" },
		},
	} {
		t.Run(name, func(t *testing.T) {
			overEach(t, tc.h(t), func(t *testing.T, srv *httptest.Server) {
				if f := fetch(t, srv, tc.meth, tc.path); !tc.check(f) {
					t.Errorf("the client read %d %v %q (err %v)", f.status, f.header, f.body, f.err)
				}
			})
		})
	}
}

// http10 sends one HTTP/1.0 request to srv and reads its whole answer.
func http10(t *testing.T, srv *httptest.Server, method, path string, header ...string) fetched {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req := fmt.Sprintf("%s %s HTTP/1.0\r\nHost: %s\r\nContent-Length: 0\r\n", method, path, srv.Listener.Addr())
	for i := 0; i+1 < len(header); i += 2 {
		req += header[i] + ": " + header[i+1] + "\r\n"
	}
	if _, err := io.WriteString(conn, req+"\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("the answer did not read whole: %v", err)
	}
	return fetched{status: resp.StatusCode, header: resp.Header, body: string(b)}
}

// Test 3: a Raw producer row refuses HTTP/1.0 at admission, whatever its
// producer would write; a JSON and a Redirect row serve it.
func TestARawRowRefusesHTTP10(t *testing.T) {
	for name, tc := range map[string]struct {
		p      func(http.ResponseWriter, *http.Request) error
		method string
		path   string
		header []string
		status int
	}{
		"a Raw row of no declared length": {
			method: http.MethodPost, path: "/api/archive/export", header: []string{"Account-Expect", fixtureExpect}, status: http.StatusUpgradeRequired,
			p: func(w http.ResponseWriter, _ *http.Request) error { _, err := w.Write([]byte("PK")); return err },
		},
		"a Raw row declaring its length": {
			method: http.MethodPost, path: "/api/archive/export", header: []string{"Account-Expect", fixtureExpect}, status: http.StatusUpgradeRequired,
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Length", "2")
				_, err := w.Write([]byte("PK"))
				return err
			},
		},
		"a JSON row":     {method: http.MethodGet, path: "/api/jobs", status: http.StatusOK},
		"a Redirect row": {method: http.MethodGet, path: "/api/sso", status: http.StatusFound},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			var entries atomic.Int64
			if tc.p != nil {
				c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
					entries.Add(1)
					return tc.p(w, r)
				})
			}
			srv := httptest.NewServer(gateHandler(c.mustBuild(t)))
			t.Cleanup(srv.Close)
			f := http10(t, srv, tc.method, tc.path, tc.header...)
			if f.status != tc.status {
				t.Fatalf("answered %d %s, want %d", f.status, f.body, tc.status)
			}
			if tc.status != http.StatusUpgradeRequired {
				if n := f.header.Get("Content-Length"); tc.path == "/api/sso" && (n == "" || n == "0" || n != strconv.Itoa(len(f.body))) {
					t.Errorf("the redirect's Content-Length is %q for %d bytes, want its body's", n, len(f.body))
				}
				return
			}
			if !strings.Contains(f.body, `"http11_required"`) || f.header.Get("Upgrade") != "HTTP/1.1" || f.header.Get("Connection") != "Upgrade, close" || entries.Load() != 0 {
				t.Errorf("answered %s with Upgrade %q Connection %q after %d entries, want http11_required, HTTP/1.1, \"Upgrade, close\" and none",
					f.body, f.header.Get("Upgrade"), f.header.Get("Connection"), entries.Load())
			}
			spec, ok := c.tb.Catalog.Lookup("http11_required")
			if !ok || spec.Status != http.StatusUpgradeRequired || !spec.NoEffect || !c.tb.Catalog.PreLookup("http11_required") {
				t.Errorf("the catalog's http11_required is %+v (held %v), want 426, NoEffect and PreLookup", spec, ok)
			}
		})
	}
}

// Derive publishes http11_required on every Raw row and on no other kind.
func TestHTTP11RequiredIsInRawUnionsOnly(t *testing.T) {
	tb := fixtureTable(t)
	for _, ep := range tb.Endpoints {
		want := ep.Kind == httpwire.Raw
		if got := slices.Contains(httpwire.Union(tb, &ep, guardCodes), "http11_required"); got != want {
			t.Errorf("%s: the union holds http11_required: %v, want %v", ep.Name, got, want)
		}
	}
}

// Test 4: a failed producer's held answer is replaced, never cut.
func TestAHeldAnswerIsReplacedNotAborted(t *testing.T) {
	h := producing(t, nil, "archive.export", func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Length", "1")
		_, _ = w.Write([]byte("P"))
		return errProducer
	})
	overEach(t, h, func(t *testing.T, srv *httptest.Server) {
		if f := fetch(t, srv, http.MethodPost, "/api/archive/export"); !f.refused() {
			t.Errorf("the client read %d %q (err %v), want internal_error", f.status, f.body, f.err)
		}
	})
}

// A download that is not there says so as a JSON row does, and takes nothing
// along of what it was going to be.
func TestAProducersErrorIsAnswered(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"a code of the row":        {fmt.Errorf("export: %w", &httpwire.Error{Code: "job_missing", Message: "no such job"}), "job_missing"},
		"a code of another row":    {&httpwire.Error{Code: "stale_version", Message: "no"}, "internal_error"},
		"an error nobody has told": {errProducer, "internal_error"},
	} {
		t.Run(name, func(t *testing.T) {
			h := producing(t, func(tb *httpwire.Table) {
				rowOf(tb, "archive.export").Codes = []errcode.Code{"job_missing"}
			}, "archive.export", func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				w.Header().Set("Content-Disposition", "attachment")
				return tc.err
			})
			overEach(t, h, func(t *testing.T, srv *httptest.Server) {
				f := fetch(t, srv, http.MethodPost, "/api/archive/export")
				env, err := httpwire.DecodeEnvelope([]byte(f.body))
				if err != nil || string(env.Code) != tc.want || f.header.Get("Content-Disposition") != "" || f.header.Get("Content-Type") != "application/json" {
					t.Errorf("%d %v %q, want %s and none of the download's headers", f.status, f.header, f.body, tc.want)
				}
			})
		})
	}
}

// Test 4's upload case: a producer that read past its cap after its
// answer started is aborted.
func TestAStartedAnswerOverItsUploadCapIsAborted(t *testing.T) {
	c := newCase(t)
	bytesExport(t, c)
	rowOf(c.tb, "archive.export").MaxBody = 8
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
		// Full duplex keeps the upload readable on HTTP/1.1 once the
		// answer started, so the read reaches the cap.
		_ = http.NewResponseController(w).EnableFullDuplex()
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		_ = http.NewResponseController(w).Flush()
		_, err := io.Copy(io.Discard, r.Body)
		return err
	})
	log := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(log))
	srv, cl := serveOver(t, c.mustBuild(t))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive/export", io.NopCloser(strings.NewReader("123456789")))
	if err != nil {
		t.Fatal(err)
	}
	expectSession(req)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatalf("the client read no answer start: %v", err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err == nil || string(body) != "PK" {
		t.Errorf("the client read %q (err %v), want PK and then a cut", body, err)
	}
	if !log.has("ERROR", "a row's producer read past its upload cap after its answer started", "aborted=true") {
		t.Errorf("log %q, want the cut answer past the cap logged", log.all())
	}
}

// Test 5: a replacement starts from the row's starting headers, so what
// the producer sets after its upload was refused goes nowhere.
func TestAReplacementStartsFromCleanHeaders(t *testing.T) {
	api, _ := rawWriteAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		w.Header().Set("Set-Cookie", "session=late; Path=/")
		w.Header().Set("X-Late", "yes")
		_, _ = w.Write([]byte("PK"))
	})
	srv, cl := serveOver(t, api)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive/export", io.NopCloser(strings.NewReader("123456789")))
	if err != nil {
		t.Fatal(err)
	}
	expectSession(req)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	h := resp.Header
	if resp.StatusCode != http.StatusRequestEntityTooLarge || h.Get("Set-Cookie") != "" || h.Get("X-Late") != "" || h.Get("Account-Hint") != fixtureExpect {
		t.Errorf("answered %d Set-Cookie %q X-Late %q Account-Hint %q, want 413 with neither and the admitted hint", resp.StatusCode, h.Get("Set-Cookie"), h.Get("X-Late"), h.Get("Account-Hint"))
	}
}

// Test 6: a Redirect or SetsCredential answer is held whole up to 1 MiB;
// one byte more answers internal_error with nothing of it sent.
func TestAWholeHeldAnswerIsBounded(t *testing.T) {
	big := strings.Repeat("x", 1<<20+1)
	for name, tc := range map[string]struct {
		edit         func(*httpwire.Table)
		p            func(http.ResponseWriter, *http.Request) error
		row          string
		method, path string
	}{
		"a SetsCredential answer": {
			edit: setsCredential("archive.export"), row: "archive.export", method: http.MethodPost, path: "/api/archive/export",
			p: func(w http.ResponseWriter, r *http.Request) error {
				httpwire.SetAccountHint(r.Context(), newHint)
				w.Header().Set("Set-Cookie", "session=new; Path=/; HttpOnly")
				w.Header().Set("Content-Type", "application/zip")
				_, _ = io.WriteString(w, big)
				return nil
			},
		},
		"a Redirect answer": {
			row: "auth.sso", method: http.MethodGet, path: "/api/sso",
			p: func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Location", "/signed-in")
				w.WriteHeader(http.StatusFound)
				_, _ = io.WriteString(w, big)
				return nil
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			overEach(t, producing(t, tc.edit, tc.row, tc.p), func(t *testing.T, srv *httptest.Server) {
				f := fetch(t, srv, tc.method, tc.path)
				if !f.refused() || f.header.Get("Set-Cookie") != "" || f.header.Get("Location") != "" {
					t.Errorf("the client read %d %v (err %v), want internal_error with no cookie or Location", f.status, f.header, f.err)
				}
			})
		})
	}
}

// opaqueWriter wraps a writer with no Unwrap, so only the request's mark
// names the row.
type opaqueWriter struct{ w http.ResponseWriter }

func (o opaqueWriter) Header() http.Header         { return o.w.Header() }
func (o opaqueWriter) Write(p []byte) (int, error) { return o.w.Write(p) }
func (o opaqueWriter) WriteHeader(code int)        { o.w.WriteHeader(code) }

// unwrappingWriter wraps a writer and unwraps to it.
type unwrappingWriter struct{ http.ResponseWriter }

func (u unwrappingWriter) Unwrap() http.ResponseWriter { return u.ResponseWriter }

// Test 9's after-entry cases: a code only the binder answers, written by
// a producer through Catalog.WriteError, answers internal_error, unless
// the row declares it among its own codes.
func TestOnlyTheBinderAnswersItsCodes(t *testing.T) {
	type via int
	const (
		_ via = iota
		unwrapping
		opaque
	)
	callback := func(tb *httpwire.Table) { rowOf(tb, "auth.sso").SetsCredential = true }
	declares := func(name string) func(*httpwire.Table) {
		return func(tb *httpwire.Table) { rowOf(tb, name).Codes = []errcode.Code{"bad_query"} }
	}
	type tcase struct {
		edit         func(*httpwire.Table)
		code         errcode.Code
		row          string
		method, path string
		via          via
		want         errcode.Code
	}
	cases := map[string]tcase{
		"bad_query declared by a GET row passes":   {edit: declares("auth.sso"), code: "bad_query", row: "auth.sso", method: http.MethodGet, path: "/api/sso", want: "bad_query"},
		"bad_query declared by a write row passes": {edit: declares("archive.export"), code: "bad_query", row: "archive.export", method: http.MethodPost, path: "/api/archive/export", want: "bad_query"},
		"invalid_body through an unwrapping wrapper": {
			code: "invalid_body", row: "archive.export", method: http.MethodPost, path: "/api/archive/export", via: unwrapping, want: "internal_error",
		},
		"invalid_body through an opaque wrapper by the request's mark": {
			code: "invalid_body", row: "archive.export", method: http.MethodPost, path: "/api/archive/export", via: opaque, want: "internal_error",
		},
	}
	for _, code := range []errcode.Code{"invalid_body", "invalid_path", "internal_not_run", "accounts_unavailable"} {
		cases[string(code)+" natively"] = tcase{code: code, row: "archive.export", method: http.MethodPost, path: "/api/archive/export", want: "internal_error"}
		cases[string(code)+" on a SetsCredential GET callback"] = tcase{edit: callback, code: code, row: "auth.sso", method: http.MethodGet, path: "/api/sso", want: "internal_error"}
	}
	for _, code := range []errcode.Code{"bad_query", "bad_header", "bad_body"} {
		cases[string(code)+" undeclared on a GET row"] = tcase{code: code, row: "auth.sso", method: http.MethodGet, path: "/api/sso", want: "internal_error"}
		cases[string(code)+" undeclared on a write row"] = tcase{code: code, row: "archive.export", method: http.MethodPost, path: "/api/archive/export", want: "internal_error"}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			if tc.edit != nil {
				tc.edit(c.tb)
			}
			c.binds[tc.row] = httpwire.BindProducer(tc.row, func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
				e := &httpwire.Error{Code: tc.code, Message: "downstream"}
				switch tc.via {
				case unwrapping:
					c.tb.Catalog.WriteError(unwrappingWriter{w}, nil, e)
				case opaque:
					c.tb.Catalog.WriteError(opaqueWriter{w}, r, e)
				default:
					c.tb.Catalog.WriteError(w, nil, e)
				}
				return nil
			})
			c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
			rec := answer(c.mustBuild(t), request(tc.method, tc.path, ""))
			if got := codeOf(t, rec); got != tc.want {
				t.Errorf("answered %d %s, want %s", rec.Code, rec.Body, tc.want)
			}
		})
	}
}

func TestAListHandlerNeverAnswersItsOwnCursorInvalid(t *testing.T) {
	c := newCase(t)
	c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
		return httpwire.List[job]{}, &httpwire.Error{Code: "cursor_invalid", Message: "gone"}
	})
	rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/jobs", ""))
	if got := codeOf(t, rec); got != "internal_error" {
		t.Errorf("answered %d %s, want internal_error", rec.Code, rec.Body)
	}
}

// sharedCatalog is the fixture's catalog for a producer's own refusal: a
// catalog built from the same sets answers as the API's does.
var sharedCatalog = sync.OnceValue(func() *httpwire.Catalog {
	c, err := httpwire.NewCatalog(fixtureSpecs())
	if err != nil {
		panic(err)
	}
	return c
})

func catalogOf(*http.Request) *httpwire.Catalog { return sharedCatalog() }

// A producer's WriteError with a nil request writes the request id the
// header carries into the body, so the two name one request.
func TestAWriteErrorWithNoRequestNamesTheRequestsID(t *testing.T) {
	c := newCase(t)
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, _ *http.Request, _ httpwire.NoParts) error {
		c.tb.Catalog.WriteError(w, nil, &httpwire.Error{Code: "not_found", Message: "gone"})
		return nil
	})
	rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/archive/export", ""))
	if env := envelopeOf(t, rec); rec.Code != http.StatusNotFound || env.RequestID != rec.Header().Get("X-Request-Id") {
		t.Errorf("answered %d with body id %q and header id %q, want 404 and one id", rec.Code, env.RequestID, rec.Header().Get("X-Request-Id"))
	}
}

// A bodiless status carries no synthesized length: RFC 9110 section 8.6
// forbids Content-Length on a 204.
func TestABodilessHeldAnswerHasNoLength(t *testing.T) {
	h := producing(t, setsCredential("archive.export"), "archive.export", func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	overEach(t, h, func(t *testing.T, srv *httptest.Server) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive/export", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		expectSession(req)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent || len(resp.Header.Values("Content-Length")) != 0 {
			t.Errorf("answered %d with Content-Length %q, want 204 and none", resp.StatusCode, resp.Header.Values("Content-Length"))
		}
	})
}

type traceKey struct{}

// traceSink keeps the trace value each record's context carries.
type traceSink struct {
	mu     sync.Mutex
	traces []any
}

func (*traceSink) Enabled(context.Context, slog.Level) bool { return true }
func (s *traceSink) WithAttrs([]slog.Attr) slog.Handler     { return s }
func (s *traceSink) WithGroup(string) slog.Handler          { return s }

func (s *traceSink) Handle(ctx context.Context, _ slog.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traces = append(s.traces, ctx.Value(traceKey{}))
	return nil
}

// WriteError logs under the caller's request, so the values its context
// carries reach the log line, while the id stays the row's.
func TestAWriteErrorLogsUnderTheCallersRequest(t *testing.T) {
	c := newCase(t)
	sink := &traceSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
		traced := r.WithContext(context.WithValue(r.Context(), traceKey{}, "t1"))
		c.tb.Catalog.WriteError(w, traced, &httpwire.Error{Code: "not_found", Reason: "Not A Code"})
		return nil
	})
	rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/archive/export", ""))
	if env := envelopeOf(t, rec); rec.Code != http.StatusNotFound || env.RequestID != rec.Header().Get("X-Request-Id") {
		t.Errorf("answered %d with body id %q and header id %q, want 404 and one id", rec.Code, env.RequestID, rec.Header().Get("X-Request-Id"))
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if !slices.Contains(sink.traces, any("t1")) {
		t.Errorf("log lines carried traces %v, want the caller's t1", sink.traces)
	}
}
