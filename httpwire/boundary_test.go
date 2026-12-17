package httpwire_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// framingNames are the fields that frame a message, which no answer
// declares or sends as a trailer.
var framingNames = []string{"Content-Length", "Transfer-Encoding", "Trailer"}

// misframed names how head breaks the framing rule: one Content-Length or
// chunked, never both, and no framing field declared a trailer.
func misframed(head string) string {
	cl, te := wireFields(head, "Content-Length"), wireFields(head, "Transfer-Encoding")
	var bad []string
	if once := len(cl) == 1 && te == nil || cl == nil && slices.Equal(te, []string{"chunked"}); !once {
		bad = append(bad, fmt.Sprintf("Content-Length %q beside Transfer-Encoding %q", cl, te))
	}
	for _, decl := range wireFields(head, "Trailer") {
		for name := range strings.SplitSeq(decl, ",") {
			if slices.Contains(framingNames, http.CanonicalHeaderKey(strings.TrimSpace(name))) {
				bad = append(bad, "Trailer declares "+name)
			}
		}
	}
	return strings.Join(bad, "; ")
}

// sentTrailers is the trailer section of a chunked raw answer holding one
// data chunk.
func sentTrailers(raw string) string {
	_, rest, _ := strings.Cut(raw, "\r\n\r\n")
	_, tail, _ := strings.Cut(rest, "\r\n0\r\n")
	return tail
}

// framingAliases sets every framing field under its lowercase key, as a
// handler or middleware writing the map directly does, the declaration
// naming each of them a trailer.
func framingAliases(h http.Header, length string) {
	h["content-length"] = []string{length}
	h["transfer-encoding"] = []string{"chunked"}
	h["trailer"] = []string{"Content-Length, transfer-encoding, Trailer"}
}

// A framing field set under any spelling never reaches the wire beside
// Go's own framing: the bytes carry one Content-Length or chunked, never
// both, and no framing field declared a trailer, on a row's answer, on
// the binder's own refusal (WriteError) and on a listener refusal.
func TestFramingAliasesOnTheWire(t *testing.T) {
	t.Run("a row's answer", func(t *testing.T) {
		for name, set := range map[string]func(http.Header){
			"lowercase aliases":          func(h http.Header) { framingAliases(h, "2") },
			"a length under two keys":    func(h http.Header) { h["Content-Length"], h["content-length"] = []string{"2"}, []string{"9"} },
			"a chunked alias, no length": func(h http.Header) { h["transfer-encoding"] = []string{"chunked"} },
		} {
			t.Run(name, func(t *testing.T) {
				api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
					set(w.Header())
					w.Header().Set("Content-Type", "application/zip")
					_, _ = w.Write([]byte("PK"))
				})
				srv, _ := serveOver(t, api)
				head := onTheWire(t, srv, wireRequest(t, srv, http.MethodPost, "/api/archive"))
				if bad := misframed(head); !strings.HasPrefix(head, "HTTP/1.1 200 ") || bad != "" ||
					wireFields(head, "Content-Length") != nil && !slices.Equal(wireFields(head, "Content-Length"), []string{"2"}) {
					t.Errorf("answered\n%s\nwant 200 framed once by the length 2 or chunked: %s", head, bad)
				}
			})
		}
	})
	t.Run("the binder's refusal", func(t *testing.T) {
		api := newCase(t).mustBuild(t)
		srv, _ := serveOver(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			framingAliases(w.Header(), "9")
			api.ServeHTTP(w, r)
		}))
		head := onTheWire(t, srv, wireRequest(t, srv, http.MethodDelete, "/api/jobs"))
		if bad := misframed(head); !strings.HasPrefix(head, "HTTP/1.1 405 ") || bad != "" {
			t.Errorf("answered\n%s\nwant 405 framed once: %s", head, bad)
		}
	})
	t.Run("a handler's WriteError", func(t *testing.T) {
		c := newCase(t)
		cat := c.tb.Catalog
		c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			framingAliases(w.Header(), "9")
			cat.WriteError(w, r, &httpwire.Error{Code: httpwire.CodeInternalError, Message: "failed"})
		}))
		srv, _ := serveOver(t, c.mustBuild(t))
		head := onTheWire(t, srv, wireRequest(t, srv, http.MethodPost, "/api/archive"))
		if bad := misframed(head); !strings.HasPrefix(head, "HTTP/1.1 500 ") || bad != "" {
			t.Errorf("answered\n%s\nwant 500 framed once: %s", head, bad)
		}
	})
	t.Run("a listener refusal", func(t *testing.T) {
		b := documentAPI(t, "/b", documentDoc("/b"))
		respond := b.Responder()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			framingAliases(w.Header(), "9")
			respond(w, r, http.StatusTeapot, httpwire.CodeHostNotAllowed, "not served")
		}))
		t.Cleanup(srv.Close)
		head := onTheWire(t, srv, wireRequest(t, srv, http.MethodGet, "/b/jobs"))
		if bad := misframed(head); bad != "" || wireFields(head, "Wire-Version") == nil {
			t.Errorf("answered\n%s\nwant a refusal framed once, naming its version: %s", head, bad)
		}
	})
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

// A producer's trailers reach a client under their canonical names, and
// no framing field is declared or sent as one, whatever its spelling: a
// prefixed trailer set before the body, one set after a write and a
// flush, and a declaration under two keys, on HTTP/1.1 and HTTP/2.
func TestTrailersOnTheWire(t *testing.T) {
	for name, tc := range map[string]struct {
		early, late func(http.Header)
		kept        string // the X-Kept trailer a client reads
	}{
		"prefixed before the body": {early: func(h http.Header) {
			h[http.TrailerPrefix+"x-kept"] = []string{"early"}
			h[http.TrailerPrefix+"transfer-encoding"] = []string{"chunked"}
			h[http.TrailerPrefix+"trailer"] = []string{"X-Kept"}
		}, kept: "early"},
		"prefixed after a write and a flush": {late: func(h http.Header) {
			h[http.TrailerPrefix+"x-kept"] = []string{"late"}
			h[http.TrailerPrefix+"content-length"] = []string{"9"}
			h[http.TrailerPrefix+"Transfer-encoding"] = []string{"chunked"}
		}, kept: "late"},
		"declared under two keys": {early: func(h http.Header) {
			h["Trailer"] = []string{"content-length"}
			h["trailer"] = []string{"x-kept, Transfer-Encoding"}
		}, late: func(h http.Header) { h.Set("X-Kept", "declared") }, kept: "declared"},
	} {
		producer := func(w http.ResponseWriter, _ *http.Request) {
			h := w.Header()
			if tc.early != nil {
				tc.early(h)
			}
			h.Set("Content-Type", "application/zip")
			_, _ = w.Write([]byte("PK"))
			_ = http.NewResponseController(w).Flush()
			if tc.late != nil {
				tc.late(h)
			}
		}
		t.Run(name+" on HTTP/1.1", func(t *testing.T) {
			api, _ := producerAPI(t, nil, producer)
			srv, cl := serveOver(t, api)
			raw := rawAnswer(t, srv, wireRequest(t, srv, http.MethodPost, "/api/archive"))
			head, _, _ := strings.Cut(raw, "\r\n\r\n")
			if bad := misframed(head); bad != "" {
				t.Errorf("answered\n%s\nwant it framed once: %s", head, bad)
			}
			for _, f := range framingNames {
				if vs := wireFields(sentTrailers(raw), f); vs != nil {
					t.Errorf("sent the trailer %s %q", f, vs)
				}
			}
			readTrailers(t, cl, wireRequest(t, srv, http.MethodPost, "/api/archive"), tc.kept)
		})
		t.Run(name+" on HTTP/2", func(t *testing.T) {
			api, _ := producerAPI(t, nil, producer)
			srv := httptest.NewUnstartedServer(gateHandler(api))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			t.Cleanup(srv.Close)
			readTrailers(t, srv.Client(), wireRequest(t, srv, http.MethodPost, "/api/archive"), tc.kept)
		})
	}
}

// readTrailers checks a client reads the body PK through EOF, then the
// X-Kept trailer kept alone.
func readTrailers(t *testing.T, cl *http.Client, r *http.Request, kept string) {
	t.Helper()
	resp, err := cl.Do(r)
	if err != nil {
		t.Fatalf("the client refused the answer: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "PK" || !slices.Equal(resp.Trailer.Values("X-Kept"), []string{kept}) || len(resp.Trailer) != 1 {
		t.Errorf("a client read %q, %v with trailers %v over %s, want PK and X-Kept %q alone", body, err, resp.Trailer, resp.Proto, kept)
	}
}

// A Changes row's Feed-Position goes out as the one field the writer
// stamps, never as a trailer, declared before the body or set after it
// under any spelling.
func TestFeedPositionIsNeverATrailer(t *testing.T) {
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
		h.Set("Content-Type", "application/zip")
		h["trailer"] = []string{"feed-position, X-Kept"}
		_, _ = w.Write([]byte("PK"))
		_ = http.NewResponseController(w).Flush()
		h[http.TrailerPrefix+"feed-position"] = []string{"late"}
		h[http.TrailerPrefix+"X-Kept"] = []string{"kept"}
	}))
	srv, cl := serveOver(t, c.mustBuild(t))
	raw := rawAnswer(t, srv, wireRequest(t, srv, http.MethodGet, "/api/archive"))
	head, _, _ := strings.Cut(raw, "\r\n\r\n")
	if got := wireFields(head, "Feed-Position"); !strings.HasPrefix(head, "HTTP/1.1 200 ") || !slices.Equal(got, []string{`store=1;epoch="a"`}) ||
		!slices.Equal(wireFields(head, "Trailer"), []string{"X-Kept"}) || wireFields(sentTrailers(raw), "Feed-Position") != nil {
		t.Errorf("answered\n%s\nwant 200 with the stamped Feed-Position alone, declaring X-Kept alone", raw)
	}
	readTrailers(t, cl, wireRequest(t, srv, http.MethodGet, "/api/archive"), "kept")
}

// cookieGuard is fixtureGuard recording each Cookie it is handed.
type cookieGuard struct {
	fixtureGuard
	seen *[]string
}

func (g cookieGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	*g.seen = append(*g.seen, r.Header.Values("Cookie")...)
	for _, c := range r.Cookies() {
		*g.seen = append(*g.seen, c.String())
	}
	return g.fixtureGuard.Admit(r, row, a, holds)
}

// The guard admits the request as it was sent, in the spelling the gate
// in front checked: a Cookie a middleware sets under another key after
// the gate never reaches admission, and the handler holds no Cookie under
// any key, while the caller's header map stays as the caller left it.
func TestTheGuardAdmitsTheRequestAsSent(t *testing.T) {
	var seen, handed []string
	c := newCase(t)
	c.opts["guard"] = httpwire.WithGuard(cookieGuard{seen: &seen})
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
	if rec.Code != http.StatusOK || len(seen) != 0 || len(handed) != 0 {
		t.Errorf("answered %d; the guard was handed %q and the handler %q, want 200 and no Cookie", rec.Code, seen, handed)
	}
	if !slices.Equal(keysNaming(r.Header, "Cookie"), []string{"cookie"}) {
		t.Errorf("the caller's header holds Cookie under %q, want its own lowercase key alone", keysNaming(r.Header, "Cookie"))
	}
}
