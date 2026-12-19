package httpwire_test

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// prefixTable holds a row whose Path is relative to Prefix and one whose
// Path repeats Prefix, which is not stripped.
func prefixTable() *httpwire.Table {
	raw := func(name, path, summary, description string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodGet, Path: path, Summary: summary, Description: description,
			Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: public,
		}
	}
	return &httpwire.Table{Prefix: "/api", Catalog: builtins, Endpoints: []httpwire.Endpoint{
		raw("notes.get", "/notes", "Read the notes", "Reads the notes."),
		raw("notes.again", "/api/notes/again", "Read the notes again", "Reads the notes again."),
	}}
}

func prefixBindings() []httpwire.Binding {
	answer := func(body string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(body))
		})
	}
	return []httpwire.Binding{
		bindHandler("notes.get", answer("read")),
		bindHandler("notes.again", answer("again")),
	}
}

func prefixDoc(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi/prefix.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRowPathIsUnderPrefix(t *testing.T) {
	api, err := httpwire.New(described(prefixTable()), prefixBindings(), httpwire.WithSchema(prefixDoc(t)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, tc := range []struct{ path, body string }{
		{"/api/notes", "read"},
		{"/api/api/notes/again", "again"},
	} {
		if rec := serve(api, http.MethodGet, tc.path, ""); rec.Code != http.StatusOK || rec.Body.String() != tc.body {
			t.Errorf("GET %s = %d %q, want 200 %q", tc.path, rec.Code, rec.Body.String(), tc.body)
		}
	}
	if rec := serve(api, http.MethodGet, "/notes", ""); rec.Code != http.StatusNotFound {
		t.Errorf("GET /notes, a row's Path without its Prefix = %d, want 404", rec.Code)
	}
}

func TestDeriveAcceptsAPathUnderPrefix(t *testing.T) {
	if _, err := httpwire.Derive(described(prefixTable()), nil); err != nil {
		t.Fatalf("Derive: %v", err)
	}
}

func TestDeriveRefusesARowPathOffThePattern(t *testing.T) {
	for name, tc := range map[string]struct{ path, reason string }{
		"no leading slash": {"notes", `does not start with "/"`},
		"empty":            {"", `does not start with "/"`},
		"only a slash":     {"/", "segment 1 is empty"},
		"trailing slash":   {"/notes/", "segment 2 is empty"},
		"empty segment":    {"//notes", "segment 1 is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			tb := prefixTable()
			tb.Endpoints[0].Path = tc.path
			_, err := httpwire.Derive(described(tb), nil)
			if want := `row "notes.get": Path ` + tc.reason; err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Derive with Path %q = %v, want %q", tc.path, err, want)
			}
		})
	}
}
