package httpwire_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// conditionalTable holds a Conditional Raw GET row of two media types and
// a plain Raw GET row.
func conditionalTable() *httpwire.Table {
	raw := func(name, path, summary string, types ...string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodGet, Path: path, Summary: summary, Description: summary + ".",
			Kind: httpwire.Raw, ContentTypes: types, Access: public,
		}
	}
	poster := raw("poster.get", "/poster", "Read the poster", "image/jpeg", "image/webp")
	poster.Conditional = true
	return &httpwire.Table{Prefix: "/api", Catalog: builtins, Endpoints: []httpwire.Endpoint{
		poster, raw("poster.plain", "/plain", "Read the plain poster", "image/png"),
	}}
}

func conditionalDoc(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi/conditional.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// conditionalAPI binds both rows to h, logging to the returned sink.
func conditionalAPI(t *testing.T, h http.HandlerFunc) (*httpwire.API, *logSink) {
	t.Helper()
	sink := &logSink{}
	api, err := httpwire.New(described(conditionalTable()), []httpwire.Binding{
		bindHandler("poster.get", h), bindHandler("poster.plain", h),
	}, httpwire.WithSchema(conditionalDoc(t)), httpwire.WithLogger(slog.New(sink)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api, sink
}

func TestDeriveAcceptsContentTypesAndConditional(t *testing.T) {
	if _, err := httpwire.Derive(described(conditionalTable()), nil); err != nil {
		t.Fatalf("Derive: %v", err)
	}
}

func TestDeriveRefusesContentTypesAndConditional(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"raw with an empty type":    {edit("archive.export", func(e *httpwire.Endpoint) { e.ContentTypes = []string{""} }), []string{`row "archive.export"`, "ContentTypes"}},
		"raw with a malformed type": {edit("archive.export", func(e *httpwire.Endpoint) { e.ContentTypes = []string{"zip"} }), []string{`row "archive.export"`, `"zip"`}},
		"raw with a type twice": {edit("archive.export", func(e *httpwire.Endpoint) {
			e.ContentTypes = []string{"application/zip", "image/png", "Application/ZIP"}
		}), []string{`row "archive.export"`, "twice"}},
		"raw with an empty set":       {edit("archive.export", func(e *httpwire.Endpoint) { e.ContentTypes = []string{} }), []string{`row "archive.export"`, "ContentTypes"}},
		"conditional on a JSON row":   {edit("jobs.list", func(e *httpwire.Endpoint) { e.Conditional = true }), []string{`row "jobs.list"`, "Conditional"}},
		"conditional on a Raw POST":   {edit("archive.export", func(e *httpwire.Endpoint) { e.Conditional = true }), []string{`row "archive.export"`, "Conditional"}},
		"conditional on a Stream row": {edit("live.stream", func(e *httpwire.Endpoint) { e.Conditional = true }), []string{`row "live.stream"`, "Conditional"}},
		"conditional on a Redirect":   {edit("auth.sso", func(e *httpwire.Endpoint) { e.Conditional = true }), []string{`row "auth.sso"`, "Conditional"}},
	})
}

// answers writes the status and ETag named by the request's Want header,
// with a body on a 200.
func answers(w http.ResponseWriter, r *http.Request) {
	status, etag, _ := strings.Cut(r.Header.Get("Want"), " ")
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	if status == "304" {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	_, _ = w.Write([]byte("RIFF"))
}

func TestConditionalRowLogsAnAnswerOffItsRule(t *testing.T) {
	for name, tc := range map[string]struct {
		path, want  string
		ifNoneMatch []string // the request's If-None-Match lines
		status      int
		logged      string
	}{
		"a 200 with an ETag":                          {"/api/poster", `200 "v1"`, nil, http.StatusOK, ""},
		"a 304 to a matching If-None-Match":           {"/api/poster", `304 "v1"`, []string{`"v1"`}, http.StatusNotModified, ""},
		"a 304 to a matching line after an empty one": {"/api/poster", `304 "v1"`, []string{"", `"v1"`}, http.StatusNotModified, ""},
		"a 200 with no ETag":                          {"/api/poster", "200", nil, http.StatusOK, "no ETag"},
		"a 304 to a request with none":                {"/api/poster", `304 "v1"`, nil, http.StatusNotModified, "no If-None-Match"},
		"a 304 to an empty If-None-Match":             {"/api/poster", `304 "v1"`, []string{""}, http.StatusNotModified, "no If-None-Match"},
		"a 304 on a row that is not Conditional":      {"/api/plain", `304 "v1"`, []string{`"v1"`}, http.StatusNotModified, "not Conditional"},
		"a plain 200 with no ETag":                    {"/api/plain", "200", nil, http.StatusOK, ""},
	} {
		t.Run(name, func(t *testing.T) {
			api, sink := conditionalAPI(t, answers)
			r := gatedRequest(http.MethodGet, tc.path, nil)
			r.Header.Set("Want", tc.want)
			if tc.ifNoneMatch != nil {
				r.Header["If-None-Match"] = tc.ifNoneMatch
			}
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, r)
			if rec.Code != tc.status {
				t.Errorf("answer %d, want the handler's %d written as it is", rec.Code, tc.status)
			}
			switch logged := sink.has("ERROR", "row="); {
			case tc.logged == "" && logged:
				t.Errorf("logged %v, want nothing", sink.all())
			case tc.logged != "" && !sink.has("ERROR", tc.logged, "row="):
				t.Errorf("logged %v, want an ERROR naming the row and %q", sink.all(), tc.logged)
			}
		})
	}
}
