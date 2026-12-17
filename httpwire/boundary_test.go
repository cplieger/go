package httpwire_test

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// misframed names how head breaks the framing rule: one Content-Length or
// chunked, never both, and no Trailer declaration, since no answer carries
// a trailer.
func misframed(head string) string {
	cl, te := wireFields(head, "Content-Length"), wireFields(head, "Transfer-Encoding")
	var bad []string
	if once := len(cl) == 1 && te == nil || cl == nil && slices.Equal(te, []string{"chunked"}); !once {
		bad = append(bad, fmt.Sprintf("Content-Length %q beside Transfer-Encoding %q", cl, te))
	}
	if decl := wireFields(head, "Trailer"); decl != nil {
		bad = append(bad, fmt.Sprintf("Trailer %q", decl))
	}
	return strings.Join(bad, "; ")
}

// framingAliases sets every framing field under its lowercase key, as a
// handler or middleware writing the map directly does, the declaration
// naming each of them a trailer.
func framingAliases(h http.Header, length string) {
	h["content-length"] = []string{length}
	h["transfer-encoding"] = []string{"chunked"}
	h["trailer"] = []string{"Content-Length, transfer-encoding, Trailer"}
}

// A framing field a producer sets under any spelling never reaches the
// wire beside Go's own framing: the bytes carry one Content-Length or
// chunked, never both, no Trailer declaration, and a client reads the
// whole body. TestEveryWritePathOwnsItsFields holds every write path to
// the same with the framing a middleware in front set.
func TestFramingAliasesOnTheWire(t *testing.T) {
	for name, set := range map[string]func(http.Header){
		"lowercase aliases":          func(h http.Header) { framingAliases(h, "2") },
		"a length under two keys":    func(h http.Header) { h["Content-Length"], h["content-length"] = []string{"2"}, []string{"9"} },
		"a padded length":            func(h http.Header) { h["content-length"] = []string{" \t2 "} },
		"a chunked alias, no length": func(h http.Header) { h["transfer-encoding"] = []string{"chunked"} },
	} {
		t.Run(name, func(t *testing.T) {
			api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				set(w.Header())
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
			})
			srv, _ := serveOver(t, api)
			r := wireRequest(t, srv, http.MethodPost, "/api/archive")
			raw := rawAnswer(t, srv, r)
			head, _, _ := strings.Cut(raw, "\r\n\r\n")
			resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(raw)), r)
			if err != nil {
				t.Fatalf("a client refused\n%s\n%v", raw, err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if bad := misframed(head); resp.StatusCode != http.StatusOK || bad != "" || err != nil || string(body) != "PK" ||
				wireFields(head, "Content-Length") != nil && !slices.Equal(wireFields(head, "Content-Length"), []string{"2"}) {
				t.Errorf("answered\n%s\nread %q, %v; want 200 PK framed once by the length 2 or chunked: %s", head, body, err, bad)
			}
		})
	}
}

// A Raw producer's Content-Type set under its lowercase key alone goes out
// as the one Content-Type, with no type net/http sniffs beside it.
func TestALowercaseContentTypeGoesOutOnce(t *testing.T) {
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["content-type"] = []string{"application/zip"}
		_, _ = w.Write([]byte("PK"))
	})
	srv, _ := serveOver(t, api)
	head := onTheWire(t, srv, wireRequest(t, srv, http.MethodPost, "/api/archive"))
	if got := wireFields(head, "Content-Type"); !strings.HasPrefix(head, "HTTP/1.1 200 ") || !slices.Equal(got, []string{"application/zip"}) {
		t.Errorf("answered\n%s\nwant 200 with the one Content-Type application/zip", head)
	}
}

// trailing sets every kind of trailer a producer can on h, each carrying
// value: a Trailer declaration under two spellings, a framing field among
// its names, and keys under http.TrailerPrefix with a canonical and a
// lowercase suffix, then the value of each declared name.
func trailing(h http.Header, value string) {
	h["Trailer"] = []string{"X-Kept, Content-Length"}
	h["trailer"] = []string{"x-other"}
	h[http.TrailerPrefix+"X-Checksum"] = []string{value}
	h[http.TrailerPrefix+"x-digest"] = []string{value}
	h.Set("X-Kept", value)
	h.Set("X-Other", value)
}

// trailerRow is one way a row answers while its handler sets trailers.
type trailerRow struct {
	build        func(t *testing.T) http.Handler
	method, path string
	status       int
	body         string // what the body a client reads holds
}

func trailerRows() map[string]trailerRow {
	raw := func(h http.HandlerFunc) func(*testing.T) http.Handler {
		return func(t *testing.T) http.Handler { api, _ := producerAPI(t, nil, h); return api }
	}
	return map[string]trailerRow{
		"set before the status": {build: raw(func(w http.ResponseWriter, _ *http.Request) {
			trailing(w.Header(), "early")
			_, _ = w.Write([]byte("PK"))
		}), method: http.MethodPost, path: "/api/archive", status: http.StatusOK, body: "PK"},
		"set after the status, the body short and unflushed": {build: raw(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			trailing(w.Header(), "late")
			_, _ = w.Write([]byte("PK"))
		}), method: http.MethodPost, path: "/api/archive", status: http.StatusOK, body: "PK"},
		"set after a write and a flush": {build: raw(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("PK"))
			_ = http.NewResponseController(w).Flush()
			trailing(w.Header(), "late")
		}), method: http.MethodPost, path: "/api/archive", status: http.StatusOK, body: "PK"},
		"set beside the producer's length": {build: raw(func(w http.ResponseWriter, _ *http.Request) {
			trailing(w.Header(), "early")
			w.Header().Set("Content-Length", "2")
			_, _ = w.Write([]byte("PK"))
		}), method: http.MethodPost, path: "/api/archive", status: http.StatusOK, body: "PK"},
		"set on a 204": {build: raw(func(w http.ResponseWriter, _ *http.Request) {
			trailing(w.Header(), "early")
			w.WriteHeader(http.StatusNoContent)
		}), method: http.MethodPost, path: "/api/archive", status: http.StatusNoContent},
		"set around a refusal": {build: func(t *testing.T) http.Handler {
			c := newCase(t)
			cat := c.tb.Catalog
			c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				trailing(w.Header(), "early")
				cat.WriteError(w, r, &httpwire.Error{Code: httpwire.CodeInternalError, Message: "failed"})
				trailing(w.Header(), "late")
			}))
			return c.mustBuild(t)
		}, method: http.MethodPost, path: "/api/archive", status: http.StatusInternalServerError, body: `"internal_error"`},
		"set on a Stream": {build: func(t *testing.T) http.Handler {
			c := newCase(t)
			c.binds["live.stream"] = httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				trailing(w.Header(), "early")
				_, _ = io.WriteString(w, "event: changed\ndata: {}\n\n")
				_ = http.NewResponseController(w).Flush()
				trailing(w.Header(), "late")
			}))
			return c.mustBuild(t)
		}, method: http.MethodGet, path: "/api/stream", status: http.StatusOK, body: "event: changed"},
		"set on a Redirect": {build: func(t *testing.T) http.Handler {
			c := newCase(t)
			c.binds["auth.sso"] = bindHandler("auth.sso", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				trailing(w.Header(), "early")
				w.Header().Set("Location", "/signed-in")
				w.WriteHeader(http.StatusFound)
				trailing(w.Header(), "late")
			}))
			return c.mustBuild(t)
		}, method: http.MethodGet, path: "/api/sso", status: http.StatusFound},
		"set on a Changes row, Feed-Position among them": {build: func(t *testing.T) http.Handler {
			c := newCase(t)
			ep := row(c.tb, "archive.export")
			ep.Method, ep.Changes, ep.PersonActions = http.MethodGet, []string{"jobs"}, nil
			c.opts["schema"] = httpwire.WithSchema(editDoc(t, func(paths map[string]any) {
				p := paths["/api/archive"].(map[string]any)
				p["get"] = p["post"]
				delete(p, "post")
			}))
			c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				h := w.Header()
				trailing(h, "early")
				h["trailer"] = append(h["trailer"], "feed-position")
				_, _ = w.Write([]byte("PK"))
				_ = http.NewResponseController(w).Flush()
				h[http.TrailerPrefix+"feed-position"] = []string{"late"}
			}))
			return c.mustBuild(t)
		}, method: http.MethodGet, path: "/api/archive", status: http.StatusOK, body: "PK"},
	}
}

// No answer carries a trailer, whatever its row and whenever its handler
// sets one: before the status, after it, after a flush, beside a length,
// on a 204, around a refusal, on a stream, a redirect or a Changes row.
// The bytes on HTTP/1.1 declare none and end the chunked body with an
// empty trailer section, and a client reads none on HTTP/1.1 or HTTP/2.
func TestNoAnswerCarriesATrailer(t *testing.T) {
	for name, tr := range trailerRows() {
		t.Run(name+" on HTTP/1.1", func(t *testing.T) {
			srv, cl := serveOver(t, tr.build(t))
			raw := rawAnswer(t, srv, wireRequest(t, srv, tr.method, tr.path))
			head, _, _ := strings.Cut(raw, "\r\n\r\n")
			chunked := slices.Equal(wireFields(head, "Transfer-Encoding"), []string{"chunked"})
			if bad := misframed(head); tr.status != http.StatusNoContent && bad != "" || wireFields(head, "Trailer") != nil || chunked && !strings.HasSuffix(raw, "\r\n0\r\n\r\n") {
				t.Errorf("sent\n%s\nwant it framed once (%s), no Trailer declaration and no trailer", raw, bad)
			}
			noTrailer(t, cl, wireRequest(t, srv, tr.method, tr.path), 1, tr)
		})
		t.Run(name+" on HTTP/2", func(t *testing.T) {
			srv := httptest.NewUnstartedServer(gateHandler(tr.build(t)))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			t.Cleanup(srv.Close)
			noTrailer(t, srv.Client(), wireRequest(t, srv, tr.method, tr.path), 2, tr)
		})
	}
}

// noTrailer checks a client cl, over HTTP/proto, reads tr's status and
// body through EOF with no trailer and no Trailer declaration.
func noTrailer(t *testing.T, cl *http.Client, r *http.Request, proto int, tr trailerRow) {
	t.Helper()
	plain := *cl
	plain.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := plain.Do(r)
	if err != nil {
		t.Fatalf("the client refused the answer: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != tr.status || !strings.Contains(string(body), tr.body) || resp.ProtoMajor != proto {
		t.Errorf("a client read %d %q, %v over %s, want %d holding %q over HTTP/%d", resp.StatusCode, body, err, resp.Proto, tr.status, tr.body, proto)
	}
	if len(resp.Trailer) != 0 || resp.Header.Values("Trailer") != nil {
		t.Errorf("a client read the trailers %q and the declaration %q over %s, want none", resp.Trailer, resp.Header.Values("Trailer"), resp.Proto)
	}
}

// cookieGuard is fixtureGuard recording each Cookie it is handed, and
// each key of its header naming Cookie.
type cookieGuard struct {
	fixtureGuard
	seen, keys *[]string
}

func (g cookieGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	*g.keys = append(*g.keys, keysNaming(r.Header, "Cookie")...)
	*g.seen = append(*g.seen, r.Header.Values("Cookie")...)
	for _, c := range r.Cookies() {
		*g.seen = append(*g.seen, c.String())
	}
	return g.fixtureGuard.Admit(r, row, a, holds)
}

// The guard admits the request as it was sent, in the spelling the gate
// in front checked: a Cookie a middleware sets under another key after
// the gate stays under that key in the guard's copy, so it is no Cookie
// to net/http's accessors, and the handler holds no Cookie under any key,
// while the caller's header map stays as the caller left it.
func TestTheGuardAdmitsTheRequestAsSent(t *testing.T) {
	var seen, keys, handed []string
	c := newCase(t)
	c.opts["guard"] = httpwire.WithGuard(cookieGuard{seen: &seen, keys: &keys})
	c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handed = keysNaming(r.Header, "Cookie")
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	}))
	api := c.mustBuild(t)
	r := request(http.MethodPost, "/api/archive", "")
	rec := answer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header["cookie"] = []string{"session=forged"}
		api.ServeHTTP(w, r)
	}), r)
	if rec.Code != http.StatusOK || len(seen) != 0 || !slices.Equal(keys, []string{"cookie"}) || len(handed) != 0 {
		t.Errorf("answered %d; the guard read the Cookie %q under the keys %q and the handler %q, want 200, the alias key alone and no Cookie", rec.Code, seen, keys, handed)
	}
	if !slices.Equal(keysNaming(r.Header, "Cookie"), []string{"cookie"}) {
		t.Errorf("the caller's header holds Cookie under %q, want its own lowercase key alone", keysNaming(r.Header, "Cookie"))
	}
}

// strip clears a credential from the request's trailers as from its
// header, under any spelling: a middleware that read the body to its end,
// which fills r.Trailer, hands the producer no credential there.
func TestStripClearsCredentialTrailers(t *testing.T) {
	var got http.Header
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, r *http.Request) {
		got = r.Trailer.Clone()
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	})
	r := request(http.MethodPost, "/api/archive", "")
	expectSession(r)
	r.Trailer = http.Header{"authorization": {"Bearer t"}, "Cookie": {"s=1"}, "proxy-authorization": {"Basic x"}, "X-Checksum": {"c"}}
	rec := answer(gateHandler(api), r)
	if want := (http.Header{"X-Checksum": {"c"}}); rec.Code != http.StatusOK || !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("answered %d; the producer read the trailers %q, want %q", rec.Code, got, want)
	}
}

// A stream's handler reads a request field under any spelling, as every
// row's handler does: a Last-Event-ID a client sent lowercase is the
// field sse resumes from.
func TestAStreamReadsAFieldUnderAnySpelling(t *testing.T) {
	var got string
	c := newCase(t)
	c.binds["live.stream"] = httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Last-Event-ID")
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	r := request(http.MethodGet, "/api/stream", "")
	r.Header["last-event-id"] = []string{"7"}
	if rec := answer(gateHandler(c.mustBuild(t)), r); rec.Code != http.StatusOK || got != "7" {
		t.Errorf("answered %d; the stream read Last-Event-ID %q, want 200 and 7", rec.Code, got)
	}
}

// A producer an inner http.TimeoutHandler gave up on, which then refuses
// through WriteError, leaves the row's answer as the wrapper sent it: a
// client reads the wrapper's 503, and the late refusal touches nothing of
// the row's from the producer's goroutine, which -race checks.
func TestARefusalAfterAnInnerTimeoutStaysInTheWrapper(t *testing.T) {
	refused := make(chan struct{})
	c := newCase(t)
	cat := c.tb.Catalog
	producer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(refused)
		<-r.Context().Done()
		cat.WriteError(w, r, &httpwire.Error{Code: httpwire.CodeInternalError, Message: "gave up"})
	})
	c.binds["archive.export"] = bindHandler("archive.export", http.TimeoutHandler(producer, time.Millisecond, "timed out"))
	srv, cl := serveOver(t, c.mustBuild(t))
	status, body, err := post(t, cl, srv.URL+"/api/archive")
	<-refused
	if err != nil || status != http.StatusServiceUnavailable || string(body) != "timed out" {
		t.Errorf("a client read %d %q, %v, want the wrapper's 503 timed out", status, body, err)
	}
}
