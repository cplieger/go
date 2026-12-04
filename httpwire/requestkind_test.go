package httpwire_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

const importMax = 32

type runnerParams struct {
	ID jobID `json:"id"`
}

type renderBody struct {
	Name string `json:"name"`
}

type importResult struct {
	Sum   string `json:"sum"`
	Type  string `json:"type"`
	Bytes int    `json:"bytes"`
}

// requestKindTable holds one row per request kind: runners.delete takes
// none, files.render typed JSON, and snapshot.import and snapshot.check
// bytes.
func requestKindTable(t testing.TB) *httpwire.Table {
	t.Helper()
	return &httpwire.Table{
		Schemes: fixtureSchemes(),
		Prefix:  "/api", Catalog: fixtureCatalog(t),
		Endpoints: []httpwire.Endpoint{
			{
				Name: "runners.delete", Method: http.MethodDelete, Path: "/runners/{id}", Summary: "Delete a runner", Description: "Deletes a runner, answering its workspace.",
				Params: reflect.TypeFor[runnerParams](), Kind: httpwire.Raw, ContentTypes: []string{"application/x-tar"},
				Successes: []httpwire.Success{{Status: http.StatusNoContent}}, Access: session,
			},
			{
				Name: "files.render", Method: http.MethodPost, Path: "/files/render", Summary: "Render a file", Description: "Renders a file as WebVTT.",
				Request: reflect.TypeFor[renderBody](), Kind: httpwire.Raw, ContentTypes: []string{"text/vtt"}, Access: session,
			},
			{
				Name: "snapshot.import", Method: http.MethodPost, Path: "/snapshot", Summary: "Import a snapshot", Description: "Imports a snapshot.",
				RequestTypes: []string{"application/octet-stream", "application/zip"}, Response: reflect.TypeFor[importResult](),
				Access: session, MaxBody: importMax,
			},
			{
				Name: "snapshot.check", Method: http.MethodPost, Path: "/snapshot/check", Summary: "Check a snapshot", Description: "Checks a snapshot.",
				RequestTypes: []string{"application/octet-stream"}, Response: reflect.TypeFor[importResult](),
				Access: session, MaxBody: importMax,
			},
		},
	}
}

type requestKindFixture struct {
	api     *httpwire.API
	log     *logSink
	version string   // the document's Wire-Version
	deleted []string // the body each runners.delete run read
	imports int
	mu      sync.Mutex
}

func (f *requestKindFixture) runs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.imports
}

func readUpload(c httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (importResult, error) {
	b, err := io.ReadAll(c.Upload)
	if err != nil {
		return importResult{}, err
	}
	sum := sha256.Sum256(b)
	return importResult{Sum: hex.EncodeToString(sum[:]), Type: c.UploadType, Bytes: len(b)}, nil
}

func newRequestKinds(t *testing.T) *requestKindFixture {
	t.Helper()
	doc, err := os.ReadFile("testdata/openapi/requestkind.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &requestKindFixture{log: &logSink{}, version: httpwire.WireVersion(doc)}
	bindings := []httpwire.Binding{
		httpwire.BindRaw("runners.delete", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.deleted = append(f.deleted, string(b))
			f.mu.Unlock()
			if r.PathValue("id") == "empty" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/x-tar")
			_, _ = w.Write([]byte("tar of " + r.PathValue("id")))
		})),
		httpwire.BindRaw("files.render", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b renderBody
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				http.Error(w, err.Error(), http.StatusTeapot)
				return
			}
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = io.WriteString(w, "WEBVTT "+b.Name)
		})),
		httpwire.Bind("snapshot.import", func(_ context.Context, c httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (importResult, error) {
			f.mu.Lock()
			f.imports++
			f.mu.Unlock()
			return readUpload(c)
		}),
		httpwire.Bind("snapshot.check", func(_ context.Context, c httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (importResult, error) {
			f.mu.Lock()
			f.imports++
			f.mu.Unlock()
			return readUpload(c)
		}),
	}
	api, err := httpwire.New(requestKindTable(t), bindings,
		httpwire.WithSchema(doc),
		httpwire.WithGuard(fixtureGuard{}),
		httpwire.WithCredential(func(*http.Request) string { return "s:a" }),
		httpwire.WithCursorOwner(func(*http.Request) string { return "u:a" }),
		httpwire.WithLogger(slog.New(f.log)),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.api = api
	return f
}

// upload sends body as media, with no Content-Length when unannounced.
func (f *requestKindFixture) upload(target, body, media string, unannounced bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	if unannounced {
		r.Body, r.ContentLength = io.NopCloser(io.MultiReader(strings.NewReader(body))), -1
	}
	if media != "" {
		r.Header.Set("Content-Type", media)
	}
	r.Header.Set("Wire-Version", f.version)
	rec := httptest.NewRecorder()
	f.api.ServeHTTP(rec, r)
	return rec
}

func resultOf(t *testing.T, rec *httptest.ResponseRecorder) importResult {
	t.Helper()
	var got importResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("answer %d %q is no importResult: %v", rec.Code, rec.Body, err)
	}
	return got
}

func hexSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Each request kind is apart from the answer kind: none answering Raw or
// 204, JSON answering Raw, bytes answering JSON.
func TestRequestKinds(t *testing.T) {
	t.Run("a bodiless DELETE answers a tar", func(t *testing.T) {
		f := newRequestKinds(t)
		rec := serve(f.api, http.MethodDelete, "/api/runners/r1", "")
		if rec.Code != http.StatusOK || rec.Body.String() != "tar of r1" || rec.Header().Get("Content-Type") != "application/x-tar" {
			t.Errorf("answer %d %q %q, want 200 and the tar", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	})
	t.Run("a bodiless DELETE answers 204", func(t *testing.T) {
		f := newRequestKinds(t)
		if rec := serve(f.api, http.MethodDelete, "/api/runners/empty", ""); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Errorf("answer %d %q, want 204 with no body", rec.Code, rec.Body)
		}
	})
	t.Run("a row taking no body hands its handler none", func(t *testing.T) {
		f := newRequestKinds(t)
		serve(f.api, http.MethodDelete, "/api/runners/r1", "sent anyway")
		if len(f.deleted) != 1 || f.deleted[0] != "" {
			t.Errorf("the handler read %q, want an empty body", f.deleted)
		}
	})
	t.Run("a JSON request answers WebVTT", func(t *testing.T) {
		f := newRequestKinds(t)
		rec := serve(f.api, http.MethodPost, "/api/files/render", `{"name":"intro"}`)
		if rec.Code != http.StatusOK || rec.Body.String() != "WEBVTT intro" || rec.Header().Get("Content-Type") != "text/vtt" {
			t.Errorf("answer %d %q %q, want 200 and the WebVTT", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	})
	for _, row := range []struct{ name, target string }{
		{"a bytes upload", "/api/snapshot"},
		{"a second bytes row's upload", "/api/snapshot/check"},
	} {
		t.Run(row.name+" reaches the typed handler exactly", func(t *testing.T) {
			f := newRequestKinds(t)
			body := "\x00\xffsnapshot\r\n"
			for _, unannounced := range []bool{false, true} {
				rec := f.upload(row.target, body, "application/octet-stream", unannounced)
				got := resultOf(t, rec)
				if rec.Code != http.StatusOK || got.Bytes != len(body) || got.Sum != hexSum(body) || got.Type != "application/octet-stream" {
					t.Errorf("unannounced %v: answer %d %+v, want 200 with the body's %d bytes and digest", unannounced, rec.Code, got, len(body))
				}
			}
		})
		t.Run(row.name+" at the cap is read whole", func(t *testing.T) {
			f := newRequestKinds(t)
			body := strings.Repeat("x", importMax)
			rec := f.upload(row.target, body, "application/octet-stream", true)
			if got := resultOf(t, rec); rec.Code != http.StatusOK || got.Bytes != importMax {
				t.Errorf("answer %d %+v, want 200 with %d bytes", rec.Code, got, importMax)
			}
		})
		for name, unannounced := range map[string]bool{"announced": false, "unannounced": true} {
			t.Run(row.name+" over the cap is refused, "+name, func(t *testing.T) {
				f := newRequestKinds(t)
				rec := f.upload(row.target, strings.Repeat("x", importMax+1), "application/octet-stream", unannounced)
				want := map[bool]string{false: "body_too_large", true: "upload_over_cap"}[unannounced]
				if rec.Code != http.StatusRequestEntityTooLarge || codeOf(t, rec) != httpserver.ErrorCode(want) {
					t.Errorf("answer %d %s, want 413 %s", rec.Code, rec.Body, want)
				}
				if lines := f.log.all(); len(lines) != 0 {
					t.Errorf("log %v, want no line: the client sent too much, no bug ran", lines)
				}
			})
		}
		for name, media := range map[string]string{"another media type": "text/plain", "no media type": "", "a JSON body": "application/json"} {
			t.Run(row.name+" with "+name+" is refused", func(t *testing.T) {
				f := newRequestKinds(t)
				rec := f.upload(row.target, "data", media, false)
				if rec.Code != http.StatusUnsupportedMediaType || codeOf(t, rec) != "unsupported_media_type" || f.runs() != 0 {
					t.Errorf("answer %d %s after %d runs, want 415 unsupported_media_type and no run", rec.Code, rec.Body, f.runs())
				}
				if env := envelopeOf(t, rec); strings.Contains(env.Remediation, "JSON") || !strings.Contains(env.Remediation, "application/octet-stream") {
					t.Errorf("remediation %q, want the row's media types, not JSON", env.Remediation)
				}
			})
		}
	}
	t.Run("a media type's parameters and case do not matter", func(t *testing.T) {
		f := newRequestKinds(t)
		if rec := f.upload("/api/snapshot/check", "data", "Application/Octet-Stream; x=1", false); rec.Code != http.StatusOK {
			t.Errorf("answer %d %s, want 200", rec.Code, rec.Body)
		}
	})
}

func TestNewChecksRequestTypes(t *testing.T) {
	committed, err := os.ReadFile("testdata/openapi/requestkind.json")
	if err != nil {
		t.Fatal(err)
	}
	newWith := func(t *testing.T, doc []byte, edit func(*httpwire.Table)) error {
		t.Helper()
		tb := requestKindTable(t)
		if edit != nil {
			edit(tb)
		}
		noneCall := func(context.Context, httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (importResult, error) {
			return importResult{}, nil
		}
		_, err := httpwire.New(tb, []httpwire.Binding{
			httpwire.BindRaw("runners.delete", http.NotFoundHandler()),
			httpwire.BindRaw("files.render", http.NotFoundHandler()),
			httpwire.Bind("snapshot.import", noneCall),
			httpwire.Bind("snapshot.check", noneCall),
		}, httpwire.WithSchema(doc), httpwire.WithGuard(fixtureGuard{}),
			httpwire.WithCredential(func(*http.Request) string { return "s:a" }),
			httpwire.WithCursorOwner(func(*http.Request) string { return "u:a" }),
		)
		return err
	}
	edit := func(t *testing.T, path, method string, f func(op map[string]any)) []byte {
		t.Helper()
		var d map[string]any
		if err := json.Unmarshal(committed, &d); err != nil {
			t.Fatal(err)
		}
		f(d["paths"].(map[string]any)[path].(map[string]any)[method].(map[string]any))
		b, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	bytesBody := func(media ...string) map[string]any {
		content := map[string]any{}
		for _, m := range media {
			content[m] = map[string]any{"schema": map[string]any{}}
		}
		return map[string]any{"required": true, "content": content}
	}
	if err := newWith(t, committed, nil); err != nil {
		t.Fatalf("New refused the committed document: %v", err)
	}
	for name, doc := range map[string][]byte{
		"a bytes row's document missing a media type": edit(t, "/api/snapshot", "post", func(op map[string]any) { op["requestBody"] = bytesBody("application/zip") }),
		"a bytes row's document with another media type": edit(t, "/api/snapshot", "post", func(op map[string]any) {
			op["requestBody"] = bytesBody("application/octet-stream", "application/zip", "text/plain")
		}),
		"a bytes row's document with no request body": edit(t, "/api/snapshot", "post", func(op map[string]any) { delete(op, "requestBody") }),
		"a bytes row's request body not required": edit(t, "/api/snapshot/check", "post", func(op map[string]any) {
			op["requestBody"].(map[string]any)["required"] = false
		}),
		"a bodiless row's document with a bytes body": edit(t, "/api/runners/{id}", "delete", func(op map[string]any) {
			op["requestBody"] = bytesBody("application/octet-stream")
		}),
		"a JSON row's document with a bytes media type": edit(t, "/api/files/render", "post", func(op map[string]any) {
			op["requestBody"].(map[string]any)["content"].(map[string]any)["text/plain"] = map[string]any{"schema": map[string]any{}}
		}),
	} {
		t.Run(name, func(t *testing.T) {
			if err := newWith(t, doc, nil); err == nil {
				t.Error("New accepted the document")
			}
		})
	}
}

func containsCode[C ~string](codes []C, code string) bool {
	for _, c := range codes {
		if string(c) == code {
			return true
		}
	}
	return false
}
