package httpwire_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// keysNaming is every key of h naming the field name, as a header or as a
// trailer.
func keysNaming(h http.Header, name string) []string {
	canon := http.CanonicalHeaderKey(name)
	var keys []string
	for k := range h {
		if field, _ := strings.CutPrefix(k, http.TrailerPrefix); http.CanonicalHeaderKey(field) == canon {
			keys = append(keys, k)
		}
	}
	return keys
}

// notOnce names each of fields h does not carry exactly once: under its
// canonical key alone, as a header and never as a trailer, with one value.
func notOnce(h http.Header, fields ...string) []string {
	var out []string
	for _, name := range fields {
		canon := http.CanonicalHeaderKey(name)
		if keys := keysNaming(h, name); !slices.Equal(keys, []string{canon}) || len(h[canon]) != 1 {
			out = append(out, fmt.Sprintf("%s under %q holding %q", name, keys, h[canon]))
		}
	}
	return out
}

// aliasing is an app's middleware in front of h that sets each of fields
// under its lowercase key, as one writing the map directly does.
func aliasing(h http.Handler, fields ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, f := range fields {
			w.Header()[strings.ToLower(f)] = []string{"stale"}
		}
		h.ServeHTTP(w, r)
	})
}

// Every field httpwire sets on an answer goes out once, under its
// canonical key, whatever spelling of it the app's middleware left on the
// writer: a JSON answer's Content-Type, X-Content-Type-Options, Location
// and ETag; a kept answer's, on its first answer and its replay, with its
// Content-Length; a kept refusal's Retry-After; and the Allow, Upgrade and
// Connection of the refusals the binder writes itself. An
// X-Content-Type-Options the app set is the app's, every spelling merged.
func TestAnAnswerSendsEachFieldItSetsOnce(t *testing.T) {
	jsonFields := []string{"Content-Type", "X-Content-Type-Options", "Location", "ETag"}
	check := func(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, fields ...string) {
		t.Helper()
		if bad := notOnce(rec.Result().Header, fields...); rec.Code != status || len(bad) > 0 {
			t.Errorf("%s answered %d, want %d; not sent once: %v", what, rec.Code, status, bad)
		}
	}
	launch := func(t *testing.T) http.Handler {
		t.Helper()
		c := newCase(t)
		ep := row(c.tb, "jobs.start")
		ep.Name, ep.Keyed, ep.Window, ep.Status = "jobs.launch", false, 0, http.StatusCreated
		ep.Successes = []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[job]()}, {Status: http.StatusNoContent}}
		c.binds["jobs.start"] = httpwire.Bind("jobs.launch", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.Status[job], error) {
			return httpwire.Status[job]{Code: http.StatusCreated, Body: job{ID: "new"}, Location: "/api/jobs/new", ETag: `"r1"`}, nil
		})
		return c.mustBuild(t)
	}
	launched := func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
		t.Helper()
		return answer(h, request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Wire-Version", httpwire.WireVersion(apiDoc(t))))
	}
	t.Run("a JSON answer", func(t *testing.T) {
		check(t, "a JSON answer", launched(t, aliasing(launch(t), jsonFields...)), http.StatusCreated, jsonFields...)
	})
	t.Run("the app's X-Content-Type-Options", func(t *testing.T) {
		api := launch(t)
		rec := launched(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h["X-Content-Type-Options"] = []string{"NOSNIFF"}
			h["x-content-type-options"] = []string{"stale"}
			h[http.TrailerPrefix+"X-Content-Type-Options"] = []string{"late"}
			h["Trailer"] = []string{"X-Content-Type-Options, X-Other"}
			api.ServeHTTP(w, r)
		}))
		res := rec.Result()
		if got := res.Header["X-Content-Type-Options"]; rec.Code != http.StatusCreated || !slices.Equal(keysNaming(res.Header, "X-Content-Type-Options"), []string{"X-Content-Type-Options"}) ||
			!slices.Equal(got, []string{"NOSNIFF", "stale"}) || !slices.Equal(res.Header["Trailer"], []string{"X-Other"}) {
			t.Errorf("answered %d with X-Content-Type-Options %q under %q and Trailer %q, want 201 with the app's two values under the canonical key alone and X-Other",
				rec.Code, got, keysNaming(res.Header, "X-Content-Type-Options"), res.Header["Trailer"])
		}
	})
	t.Run("a kept answer", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.location, kf.etag = "/api/users/ada", `"u1"`
		fields := append(slices.Clone(jsonFields), "Content-Length")
		api := aliasing(kf.api, fields...)
		for _, round := range []string{"the first answer", "its replay"} {
			check(t, round, answer(api, kf.request(http.MethodPost, "/api/users", `{"name":"ada"}`, testKey("one"))), http.StatusCreated, fields...)
		}
	})
	t.Run("a kept refusal", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full", RetryAfter: 7 * time.Second}
		}
		fields := []string{"Content-Type", "X-Content-Type-Options", "Retry-After", "Content-Length"}
		api := aliasing(kf.api, fields...)
		for _, round := range []string{"the first answer", "its replay"} {
			rec := answer(api, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("r")))
			check(t, round, rec, http.StatusServiceUnavailable, fields...)
			if got := rec.Result().Header.Get("Retry-After"); got != "7" {
				t.Errorf("%s sent Retry-After %q, want the kept 7", round, got)
			}
		}
		if n := kf.runsOf("jobs.quick"); n != 1 {
			t.Errorf("the kept refusal ran %d times, want one run and a replay", n)
		}
	})
	t.Run("the binder's own refusals", func(t *testing.T) {
		api := newCase(t).mustBuild(t)
		check(t, "a method the path does not take", answer(aliasing(api, "Allow"), request(http.MethodDelete, "/api/jobs", "")), http.StatusMethodNotAllowed, "Allow")
		r := request(http.MethodPost, "/api/archive", "")
		r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.0", 1, 0
		check(t, "an HTTP/1.0 Raw request", answer(aliasing(api, "Upgrade", "Connection"), r), http.StatusUpgradeRequired, "Upgrade", "Connection")
	})
}

// The binder reads a field under every key naming it, as net/http reads a
// name in any ASCII case, so a lowercase map key a middleware set counts:
// the inbound X-Request-Id, a JSON body's and an upload's Content-Type
// (two spellings are two fields), If-Match, Idempotency-Key (present when
// empty, as under the canonical key), a typed Headers field, in a Keyed
// row's fingerprint too, a Conditional row's If-None-Match and ETag, and a
// Raw producer's Content-Length, which goes out as the one length the
// writer holds the producer to, or not at all when it is not digits alone
// within 63 bits.
func TestTheBinderReadsAFieldUnderAnySpelling(t *testing.T) {
	alias := func(r *http.Request, field string, vs ...string) *http.Request {
		r.Header.Del(field)
		r.Header[strings.ToLower(field)] = vs
		return r
	}
	t.Run("the inbound request id", func(t *testing.T) {
		rec := answer(newCase(t).mustBuild(t), alias(request(http.MethodGet, "/api/jobs/j1", ""), "X-Request-Id", "req-low"))
		if got := rec.Header().Get("X-Request-Id"); got != "req-low" {
			t.Errorf("answered %d with X-Request-Id %q, want the inbound req-low", rec.Code, got)
		}
	})
	t.Run("Content-Type", func(t *testing.T) {
		c := newCase(t)
		ep := row(c.tb, "jobs.start")
		ep.Keyed, ep.Window, ep.Response = false, 0, nil
		c.binds["jobs.start"] = httpwire.Bind("jobs.start", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.Status[httpwire.None], error) {
			return httpwire.Status[httpwire.None]{}, nil
		})
		api := c.mustBuild(t)
		start := func() *http.Request {
			return request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Wire-Version", httpwire.WireVersion(apiDoc(t)))
		}
		if rec := answer(api, alias(start(), "Content-Type", "application/json")); rec.Code != http.StatusAccepted {
			t.Errorf("a lowercase Content-Type answered %d %s, want 202", rec.Code, rec.Body)
		}
		two := start()
		two.Header["content-type"] = []string{"application/json"}
		if rec := answer(api, two); rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("Content-Type under two spellings answered %d %s, want 415", rec.Code, rec.Body)
		}
	})
	t.Run("an upload's Content-Type", func(t *testing.T) {
		api, runs := rawWriteAPI(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Disposition", "attachment")
			_, _ = w.Write([]byte("ok"))
		})
		if rec := answer(api, alias(exportUpload("PK"), "Content-Type", "application/octet-stream")); rec.Code != http.StatusOK || *runs != 1 {
			t.Errorf("a lowercase Content-Type answered %d %s after %d runs, want 200 and one run", rec.Code, rec.Body, *runs)
		}
		two := exportUpload("PK")
		two.Header["content-type"] = []string{"application/octet-stream"}
		if rec := answer(api, two); rec.Code != http.StatusUnsupportedMediaType || *runs != 1 {
			t.Errorf("Content-Type under two spellings answered %d %s after %d runs, want 415 and no run", rec.Code, rec.Body, *runs)
		}
	})
	t.Run("If-Match", func(t *testing.T) {
		s := newNoteStore(t)
		r := gatedRequest(http.MethodPut, "/api/notes/a", strings.NewReader(`{"text":"y"}`))
		r.Header.Set("Content-Type", "application/json")
		if rec := answer(s.api, alias(r, "If-Match", `"rev-a"`)); rec.Code != http.StatusNoContent {
			t.Errorf("a lowercase If-Match answered %d %s, want 204", rec.Code, rec.Body)
		}
	})
	t.Run("Idempotency-Key", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		for _, round := range []string{"the first answer", "its replay"} {
			r := alias(kf.request(http.MethodPost, "/api/users", `{"name":"ada"}`, ""), "Idempotency-Key", testKey("one"))
			if rec := answer(kf.api, r); rec.Code != http.StatusCreated || kf.runsOf("users.register") != 1 {
				t.Errorf("%s under a lowercase key answered %d %s after %d runs, want 201 and one run", round, rec.Code, rec.Body, kf.runsOf("users.register"))
			}
		}
		for name, vs := range map[string][]string{"a key": {testKey("two")}, "an empty key": {}} {
			r := alias(kf.request(http.MethodPost, "/api/notes/touch", "", ""), "Idempotency-Key", vs...)
			if rec := answer(kf.api, r); rec.Code != http.StatusBadRequest || codeOf(t, rec) != "idempotency_key_unsupported" {
				t.Errorf("%s under a lowercase key on a row not Keyed answered %d %s, want idempotency_key_unsupported", name, rec.Code, rec.Body)
			}
		}
	})
	t.Run("a Headers field", func(t *testing.T) {
		h := newHeaderAPI(t)
		if rec := answer(h.api, alias(request(http.MethodGet, "/api/agents", ""), "Grelot-Session", "abc")); rec.Code != http.StatusNoContent || len(h.headers) != 1 || h.headers[0].Session != "abc" {
			t.Errorf("a lowercase Grelot-Session answered %d, Headers %+v; want 204 and abc", rec.Code, h.headers)
		}
		two := request(http.MethodGet, "/api/agents", "", "Grelot-Session", "abc")
		two.Header["grelot-session"] = []string{"def"}
		if rec := answer(h.api, two); rec.Code != http.StatusBadRequest || len(h.headers) != 1 {
			t.Errorf("Grelot-Session under two spellings answered %d after %d runs, want 400 and no run", rec.Code, len(h.headers))
		}
	})
	t.Run("a Keyed row's Headers", func(t *testing.T) {
		h := newHeaderAPI(t)
		act := func(header ...string) *http.Request {
			return keyedRequest(http.MethodPost, "/api/agent/act", `{"name":"a"}`, testKey("k"), append([]string{"Grelot-Session", "abc", "Wire-Version", h.version}, header...)...)
		}
		first := answer(h.api, act("Grelot-As", "bot"))
		if first.Code != http.StatusOK || h.acted() != 1 {
			t.Fatalf("first act %d %s", first.Code, first.Body)
		}
		if rec := answer(h.api, alias(act(), "Grelot-As", "bot")); rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() || h.acted() != 1 {
			t.Errorf("the same value under a lowercase key answered %d %s after %d runs, want the replay", rec.Code, rec.Body, h.acted())
		}
		if rec := answer(h.api, alias(act(), "Grelot-As", "bat")); codeOf(t, rec) != "idempotency_key_reused" || h.acted() != 1 {
			t.Errorf("another value under a lowercase key answered %d %s after %d runs, want idempotency_key_reused and one run", rec.Code, rec.Body, h.acted())
		}
	})
	t.Run("a Conditional row", func(t *testing.T) {
		for name, tc := range map[string]struct {
			status int
			field  string // the request's If-None-Match, lowercase, when set
		}{"a 200 with a lowercase ETag": {status: http.StatusOK}, "a 304 to a lowercase If-None-Match": {status: http.StatusNotModified, field: `"v1"`}} {
			api, sink := conditionalAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["etag"] = []string{`"v1"`}
				w.WriteHeader(tc.status)
			})
			r := gatedRequest(http.MethodGet, "/api/poster", nil)
			if tc.field != "" {
				alias(r, "If-None-Match", tc.field)
			}
			if rec := answer(api, r); rec.Code != tc.status || sink.has("ERROR", "row=") {
				t.Errorf("%s answered %d and logged %v, want %d and nothing", name, rec.Code, sink.all(), tc.status)
			}
		}
	})
	t.Run("a Raw producer's Content-Length", func(t *testing.T) {
		for length, tc := range map[string]struct {
			body string
			want []string
		}{
			"2": {"PK", []string{"2"}}, "02": {"PK", []string{"2"}}, "0": {"", []string{"0"}},
			"x": {"PK", nil}, "+2": {"PK", nil}, "-0": {"PK", nil}, "9223372036854775808": {"PK", nil},
		} {
			api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["content-length"] = []string{length}
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte(tc.body))
			})
			rec := answer(api, request(http.MethodPost, "/api/archive", ""))
			res := rec.Result()
			if rec.Code != http.StatusOK || !slices.Equal(res.Header["Content-Length"], tc.want) || len(keysNaming(res.Header, "Content-Length")) != len(tc.want) {
				t.Errorf("a lowercase Content-Length %q answered %d with %q, want 200 and %q alone", length, rec.Code, res.Header, tc.want)
			}
		}
	})
}

// wireRequest is a request to srv for path, with the session a write
// carries.
func wireRequest(t *testing.T, srv *httptest.Server, method, path string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	expectSession(r)
	return r
}

// onTheWire is the head of the answer srv sends r, its status line and
// field lines as they cross the connection.
func onTheWire(t *testing.T, srv *httptest.Server, r *http.Request) string {
	t.Helper()
	head, _, _ := strings.Cut(rawAnswer(t, srv, r), "\r\n\r\n")
	return head
}

// rawAnswer is all srv sends r, as it crosses the connection.
func rawAnswer(t *testing.T, srv *httptest.Server, r *http.Request) string {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	r.Close = true
	if err := r.Write(conn); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wireFields is the value of each line of head naming the field name.
func wireFields(head, name string) []string {
	var vs []string
	for line := range strings.SplitSeq(head, "\r\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && http.CanonicalHeaderKey(k) == http.CanonicalHeaderKey(name) {
			vs = append(vs, strings.TrimSpace(v))
		}
	}
	return vs
}

// A held answer reaches a client framed by the one length the writer
// holds the producer to: a HEAD declares it, a 304 and a 204 carry none,
// and no framing field goes out as a trailer or declared as one, which
// net/http's client refuses.
func TestFramingFieldsOnTheWire(t *testing.T) {
	poster := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			h := w.Header()
			h["content-length"] = []string{"04"}
			h.Set("ETag", `"v1"`)
			if status == http.StatusNotModified {
				w.WriteHeader(status)
				return
			}
			h.Set("Content-Type", "image/webp")
			_, _ = w.Write([]byte("RIFF"))
		}
	}
	t.Run("a HEAD", func(t *testing.T) {
		api, _ := conditionalAPI(t, poster(http.StatusOK))
		srv, _ := serveOver(t, api)
		head := onTheWire(t, srv, wireRequest(t, srv, http.MethodHead, "/api/poster"))
		if !strings.HasPrefix(head, "HTTP/1.1 200 ") || !slices.Equal(wireFields(head, "Content-Length"), []string{"4"}) {
			t.Errorf("a HEAD answered\n%s\nwant 200 with the one length 4", head)
		}
	})
	t.Run("a 304", func(t *testing.T) {
		api, _ := conditionalAPI(t, poster(http.StatusNotModified))
		srv, _ := serveOver(t, api)
		r := wireRequest(t, srv, http.MethodGet, "/api/poster")
		r.Header.Set("If-None-Match", `"v1"`)
		if head := onTheWire(t, srv, r); !strings.HasPrefix(head, "HTTP/1.1 304 ") || wireFields(head, "Content-Length") != nil {
			t.Errorf("a 304 answered\n%s\nwant no Content-Length", head)
		}
	})
	for name, length := range map[string][]string{"a 204 with a length": {"0"}, "a 204 declaring one a trailer": nil} {
		t.Run(name, func(t *testing.T) {
			api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				if length != nil {
					w.Header()["content-length"] = length
				}
				w.Header().Set("Trailer", "Content-Length, X-Kept")
				w.WriteHeader(http.StatusNoContent)
			})
			srv, _ := serveOver(t, api)
			head := onTheWire(t, srv, wireRequest(t, srv, http.MethodPost, "/api/archive"))
			if !strings.HasPrefix(head, "HTTP/1.1 204 ") || wireFields(head, "Content-Length") != nil || !slices.Equal(wireFields(head, "Trailer"), []string{"X-Kept"}) {
				t.Errorf("%s answered\n%s\nwant no Content-Length and Trailer X-Kept", name, head)
			}
		})
	}
	for _, framing := range []string{"Transfer-Encoding", "Content-Length"} {
		t.Run(framing+" as a trailer", func(t *testing.T) {
			api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				h := w.Header()
				h.Set("Trailer", framing+", X-Kept")
				h.Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
				_ = http.NewResponseController(w).Flush()
				h.Set("X-Kept", "yes")
				h.Set(http.TrailerPrefix+framing, "9")
			})
			srv, cl := serveOver(t, api)
			resp, err := cl.Do(wireRequest(t, srv, http.MethodPost, "/api/archive"))
			if err != nil {
				t.Fatalf("the client refused the answer: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "PK" || resp.Trailer.Get("X-Kept") != "yes" || resp.Trailer.Values(framing) != nil {
				t.Errorf("the client read %q, %v with trailers %v, want PK and X-Kept alone", body, err, resp.Trailer)
			}
		})
	}
}
