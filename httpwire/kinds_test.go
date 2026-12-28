package httpwire_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// ownAnswerAPI binds the fixture's Raw, Stream and Redirect rows to h and
// logs to the returned sink.
func ownAnswerAPI(t *testing.T, edit func(*apiCase), h http.HandlerFunc) (*httpwire.API, *logSink) {
	t.Helper()
	c := newCase(t)
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds["archive.export"] = bindHandler("archive.export", h)
	c.binds["live.stream"] = httpwire.BindStream("live.stream", h)
	c.binds["auth.sso"] = bindHandler("auth.sso", h)
	if edit != nil {
		edit(c)
	}
	return c.mustBuild(t), sink
}

func writesStatus(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, "x")
	}
}

func TestOwnAnswerRowLogsAnUndeclaredSuccessStatus(t *testing.T) {
	declare204 := func(name string) func(*apiCase) {
		return func(c *apiCase) {
			ep := row(c.tb, name)
			ep.Successes = []httpwire.Success{{Status: http.StatusNoContent}}
			c.opts["schema"] = httpwire.WithSchema(editDoc(t, func(paths map[string]any) {
				op := paths["/api"+ep.Path].(map[string]any)[strings.ToLower(ep.Method)].(map[string]any)
				op["responses"].(map[string]any)["204"] = map[string]any{"description": "No Content"}
			}))
		}
	}
	for name, tc := range map[string]struct {
		edit         func(*apiCase)
		method, path string
		status       int
		logged       bool
	}{
		"a Raw row's primary":             {nil, http.MethodPost, "/api/archive/export", http.StatusOK, false},
		"a Raw row's undeclared 201":      {nil, http.MethodPost, "/api/archive/export", http.StatusCreated, true},
		"a Raw row's undeclared 204":      {nil, http.MethodPost, "/api/archive/export", http.StatusNoContent, true},
		"a Raw row's declared 204":        {declare204("archive.export"), http.MethodPost, "/api/archive/export", http.StatusNoContent, false},
		"a Raw row's refusal":             {nil, http.MethodPost, "/api/archive/export", http.StatusBadRequest, false},
		"a Stream row's primary":          {nil, http.MethodGet, "/api/stream", http.StatusOK, false},
		"a Stream row's undeclared 202":   {nil, http.MethodGet, "/api/stream", http.StatusAccepted, true},
		"a Stream row's declared 204":     {declare204("live.stream"), http.MethodGet, "/api/stream", http.StatusNoContent, false},
		"a Redirect row's primary":        {nil, http.MethodGet, "/api/sso", http.StatusFound, false},
		"a Redirect row's undeclared 303": {nil, http.MethodGet, "/api/sso", http.StatusSeeOther, true},
		"a Redirect row's 200":            {nil, http.MethodGet, "/api/sso", http.StatusOK, true},
		"a Redirect row's refusal":        {nil, http.MethodGet, "/api/sso", http.StatusForbidden, false},
	} {
		t.Run(name, func(t *testing.T) {
			api, sink := ownAnswerAPI(t, tc.edit, writesStatus(tc.status))
			rec := serveSession(api, tc.method, tc.path, "")
			if rec.Code != tc.status {
				t.Errorf("answer %d, want the handler's %d written as it is", rec.Code, tc.status)
			}
			logged := sink.has("ERROR", "row=", "status="+strconv.Itoa(tc.status))
			if logged != tc.logged {
				t.Errorf("logged %v, want %v: %v", logged, tc.logged, sink.all())
			}
		})
	}
	t.Run("a body written with no status is a 200", func(t *testing.T) {
		api, sink := ownAnswerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "x") })
		if rec := serveSession(api, http.MethodGet, "/api/sso", ""); rec.Code != http.StatusOK || !sink.has("ERROR", "row=auth.sso", "status=200") {
			t.Errorf("answer %d, log %v", rec.Code, sink.all())
		}
	})
	t.Run("a handler that writes nothing is a 200", func(t *testing.T) {
		api, sink := ownAnswerAPI(t, nil, func(http.ResponseWriter, *http.Request) {})
		if rec := serveSession(api, http.MethodGet, "/api/sso", ""); rec.Code != http.StatusOK || !sink.has("ERROR", "row=auth.sso", "status=200") {
			t.Errorf("answer %d, log %v", rec.Code, sink.all())
		}
		if rec := serveSession(api, http.MethodPost, "/api/archive/export", ""); rec.Code != http.StatusOK || sink.has("ERROR", "row=archive.export") {
			t.Errorf("answer %d, log %v", rec.Code, sink.all())
		}
	})
	t.Run("a second status is the handler's own bug", func(t *testing.T) {
		api, sink := ownAnswerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.WriteHeader(http.StatusCreated)
		})
		if rec := serveSession(api, http.MethodPost, "/api/archive/export", ""); rec.Code != http.StatusOK || len(sink.all()) != 0 {
			t.Errorf("answer %d, log %v", rec.Code, sink.all())
		}
	})
}

func TestInformationalStatusPassesThrough(t *testing.T) {
	api, sink := ownAnswerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</app.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
	})
	srv := httptest.NewServer(gateHandler(api))
	defer srv.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive/export", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "text/plain")
	expectSession(req)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusCreated || !sink.has("ERROR", "row=archive.export", "status=201") {
		t.Errorf("answer %d, log %v: want the final 201 written and logged as undeclared", res.StatusCode, sink.all())
	}
}

func TestStreamRowStillFlushes(t *testing.T) {
	var direct, controlled bool
	var flushErr error
	api, _ := ownAnswerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, direct = w.(http.Flusher)
		flushErr = http.NewResponseController(w).Flush()
		controlled = true
	})
	rec := serveSession(api, http.MethodGet, "/api/stream", "")
	if !direct || !controlled || flushErr != nil || !rec.Flushed {
		t.Errorf("http.Flusher %v, Flush error %v, recorder flushed %v", direct, flushErr, rec.Flushed)
	}
	if rec.Code != http.StatusOK || rec.Header().Get("Wire-Version") == "" {
		t.Errorf("answer %d with Wire-Version %q", rec.Code, rec.Header().Get("Wire-Version"))
	}
}

// bytesExport makes the fixture's Raw write row take an
// application/octet-stream body, in the table and the document.
func bytesExport(t *testing.T, c *apiCase) {
	t.Helper()
	row(c.tb, "archive.export").RequestTypes = []string{"application/octet-stream"}
	c.opts["schema"] = httpwire.WithSchema(editDoc(t, func(paths map[string]any) {
		opOf(paths, "/api/archive/export", "post")["requestBody"] = map[string]any{
			"required": true, "content": map[string]any{"application/octet-stream": map[string]any{"schema": map[string]any{}}},
		}
	}))
}

// rawWriteAPI caps the fixture's Raw write row, taking bytes, at 8 bytes
// and binds it to h, counting its runs.
func rawWriteAPI(t *testing.T, h http.HandlerFunc) (*httpwire.API, *int) {
	t.Helper()
	runs := 0
	api, _ := ownAnswerAPI(t, func(c *apiCase) {
		bytesExport(t, c)
		row(c.tb, "archive.export").MaxBody = 8
	}, func(w http.ResponseWriter, r *http.Request) {
		runs++
		h(w, r)
	})
	return api, &runs
}

// exportUpload is a bytes request to the Raw write row.
func exportUpload(body string) *http.Request {
	r := gatedRequest(http.MethodPost, "/api/archive/export", strings.NewReader(body))
	expectSession(r)
	r.Header.Set("Content-Type", "application/octet-stream")
	return r
}

// chunked is a bytes request whose body length the server is not told.
func chunked(body string) *http.Request {
	r := exportUpload(body)
	r.Body, r.ContentLength = io.NopCloser(io.MultiReader(strings.NewReader(body))), -1
	return r
}

func TestRawWriteBodyIsCapped(t *testing.T) {
	readsAll := func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Disposition", "attachment")
		_, _ = w.Write(b)
	}
	t.Run("a declared length over the cap runs no handler", func(t *testing.T) {
		api, runs := rawWriteAPI(t, readsAll)
		rec := answer(api, exportUpload("123456789"))
		if env := envelopeOf(t, rec); rec.Code != http.StatusRequestEntityTooLarge || env.Code != "body_too_large" || *runs != 0 {
			t.Errorf("answer %d %s, handler ran %d times", rec.Code, env.Code, *runs)
		}
	})
	for name, h := range map[string]http.HandlerFunc{
		"a handler answering its own refusal": readsAll,
		"a handler answering a success": func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, "ok")
		},
		"a handler writing nothing": func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) },
	} {
		t.Run("an unannounced body over the cap, "+name, func(t *testing.T) {
			api, runs := rawWriteAPI(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Handler", "set before the read")
				w.Header().Set("Cache-Control", "max-age=60")
				h(w, r)
			})
			rec := answer(outerHeaders(api), chunked("123456789"))
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusRequestEntityTooLarge || env.Code != "upload_over_cap" || *runs != 1 {
				t.Errorf("answer %d %s, handler ran %d times", rec.Code, env.Code, *runs)
			}
			if rec.Header().Get("X-Handler") != "" || rec.Header().Get("Content-Disposition") != "" || rec.Header().Get("Wire-Version") == "" {
				t.Errorf("headers %v: want the handler's dropped and the binder's kept", rec.Header())
			}
			checkOuterHeaders(t, rec.Header())
		})
	}
	t.Run("a read error is the handler's to see", func(t *testing.T) {
		var readErr error
		api, _ := rawWriteAPI(t, func(_ http.ResponseWriter, r *http.Request) { _, readErr = io.ReadAll(r.Body) })
		answer(api, chunked("123456789"))
		if _, ok := errors.AsType[*http.MaxBytesError](readErr); !ok {
			t.Errorf("read error %v, want *http.MaxBytesError", readErr)
		}
	})
	for name, r := range map[string]*http.Request{
		"a body at the cap":              exportUpload("12345678"),
		"an unannounced body at the cap": chunked("12345678"),
	} {
		t.Run(name, func(t *testing.T) {
			api, _ := rawWriteAPI(t, readsAll)
			if rec := answer(api, r); rec.Code != http.StatusOK || rec.Body.String() != "12345678" {
				t.Errorf("answer %d %q", rec.Code, rec.Body.String())
			}
		})
	}
	t.Run("the table's cap when the row has none", func(t *testing.T) {
		c := newCase(t)
		c.tb.MaxBody = 4
		bytesExport(t, c)
		c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(readsAll))
		rec := answer(c.mustBuild(t), exportUpload("12345"))
		if env := envelopeOf(t, rec); env.Code != "body_too_large" {
			t.Errorf("answer %d %s", rec.Code, env.Code)
		}
	})
}

// A Stream row declaring events is served on a table with no Sources and no
// WithFeed: the change feed is not part of a stream.
func TestStreamWithoutFeed(t *testing.T) {
	const doc = `{"openapi": "3.1.0", "info": {"title": "stream fixture", "version": "1"}, "paths": {
  "/api/watch": {"get": {"operationId": "agents.watch", "summary": "Watch the agent", "description": "Streams the agent's events.",
    "responses": {"200": {"description": "OK", "content": {"text/event-stream": {"schema": {}}}}}}}}}`
	tb := &httpwire.Table{Prefix: "/api", Catalog: newCatalog(t), Endpoints: []httpwire.Endpoint{{
		Name: "agents.watch", Method: http.MethodGet, Path: "/watch", Summary: "Watch the agent", Description: "Streams the agent's events.",
		Kind: httpwire.Stream, Access: public, Events: []httpwire.Event{{Name: "seen", Data: reflect.TypeFor[seenEvent]()}},
	}}}
	const stream = "event: seen\ndata: {\"at\":1}\n\n"
	api, err := httpwire.New(described(tb), []httpwire.Binding{httpwire.BindStream("agents.watch", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))}, httpwire.WithSchema([]byte(doc)), httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }))
	if err != nil {
		t.Fatalf("New of a Stream row with events and no Sources: %v", err)
	}
	if rec := serveSession(api, http.MethodGet, "/api/watch", ""); rec.Code != http.StatusOK || rec.Body.String() != stream {
		t.Errorf("GET /api/watch = %d %q, want 200 and the handler's stream", rec.Code, rec.Body)
	}
}
