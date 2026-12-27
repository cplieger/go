package httpwire_test

import (
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

type twoParams struct {
	A userName `json:"a"`
	B userName `json:"b"`
}

var paramsType = reflect.TypeFor[twoParams]()

func wellKnownRow(name, method, path string) httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: name, Method: method, Path: path, Summary: "Read " + name, Description: "Answers " + name + ".",
		Kind: httpwire.Raw, ContentTypes: []string{"application/json"}, Access: public,
	}
}

// passkeyAdapter serves one row under /.well-known/, as access's adapter
// serves passkey-endpoints.
func passkeyAdapter() *httpwire.Adapter {
	ep := wellKnownRow("access.passkey_endpoints", http.MethodGet, "/.well-known/passkey-endpoints")
	ep.Adapter = "accesshttp"
	return &httpwire.Adapter{
		Name: "accesshttp", Endpoints: []httpwire.Endpoint{ep},
		Areas: []httpwire.Area{{Name: "access", Description: "Sign-in."}},
		Bindings: []httpwire.Binding{bindHandler("access.passkey_endpoints", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
		}))},
	}
}

// Table.Path is the path the router serves a row at: a /.well-known/ row's
// own Path, else the Prefix then the row's Path.
func TestTablePath(t *testing.T) {
	for _, c := range []struct{ prefix, path, want string }{
		{"/api", "/items/{id}", "/api/items/{id}"},
		{"/api", httpwire.APICatalogPath, httpwire.APICatalogPath},
		{"/api", "/.well-known/change-password", "/.well-known/change-password"},
		{"", "/items", "/items"},
		{"", "/.well-known/change-password", "/.well-known/change-password"},
	} {
		tb := &httpwire.Table{Prefix: c.prefix}
		if got := tb.Path(&httpwire.Endpoint{Path: c.path}); got != c.want {
			t.Errorf("Table{Prefix: %q}.Path(%q) = %q, want %q", c.prefix, c.path, got, c.want)
		}
	}
	// Each row of a built API answers at the path Table.Path names.
	tb := documentTable("/api")
	tb.Endpoints = append(tb.Endpoints, wellKnownRow("meta.change_password", http.MethodGet, "/.well-known/change-password"))
	bs := append(documentBindings(), bindHandler("meta.change_password", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	})))
	api, err := httpwire.New(described(tb), bs, httpwire.WithSchema(documentDoc("/api")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d := api.Table()
	for i := range d.Endpoints {
		ep := &d.Endpoints[i]
		if strings.Contains(ep.Path, "{") {
			continue
		}
		if rec := serve(api, ep.Method, d.Path(ep), ""); rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
			t.Errorf("%s %s (row %s) = %d, want the row's answer", ep.Method, d.Path(ep), ep.Name, rec.Code)
		}
	}
}

// A row under /.well-known/ (RFC 8615) is served at its own path, outside
// the Prefix, is Public, and is declared once per suffix in a table.
func TestWellKnownRows(t *testing.T) {
	tb := documentTable("/api")
	tb.Endpoints = append(tb.Endpoints,
		wellKnownRow("meta.change_password", http.MethodGet, "/.well-known/change-password"),
		wellKnownRow("meta.get", http.MethodGet, "/{a}/{b}"))
	tb.Endpoints[len(tb.Endpoints)-1].Params = paramsType
	bs := append(documentBindings(),
		bindHandler("meta.change_password", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
		})),
		bindPartsHandler[twoParams, noQ, noB, noH]("meta.get", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
	api, err := httpwire.New(described(tb), bs, httpwire.WithSchema(documentDoc("/api")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if rec := serve(api, http.MethodGet, "/.well-known/change-password", ""); rec.Code != http.StatusOK || rec.Body.String() != "{}" {
		t.Errorf("GET /.well-known/change-password = %d %q, want 200 {}", rec.Code, rec.Body)
	}
	if rec := serve(api, http.MethodGet, "/api/.well-known/change-password", ""); rec.Code == http.StatusOK && rec.Body.String() == "{}" {
		t.Errorf("GET /api/.well-known/change-password reached the row, which sits outside the Prefix")
	}

	const suffixRule = "Path is under /.well-known/, so it is /.well-known/ then one literal suffix segment (RFC 8615)"
	for name, tc := range map[string]struct {
		edit func(*httpwire.Table)
		want []string
	}{
		"a Session row": {
			edit: func(tb *httpwire.Table) { row(tb, "meta.change_password").Access = session },
			want: []string{`row "meta.change_password": Path is under /.well-known/, outside the Prefix, so the row is Public`},
		},
		"no suffix": {
			edit: func(tb *httpwire.Table) { row(tb, "meta.change_password").Path = "/.well-known/" },
			want: []string{`row "meta.change_password": Path segment 2 is empty`},
		},
		"two segments": {
			edit: func(tb *httpwire.Table) { row(tb, "meta.change_password").Path = "/.well-known/a/b" },
			want: []string{`row "meta.change_password": ` + suffixRule},
		},
		"a wildcard suffix": {
			edit: func(tb *httpwire.Table) {
				row(tb, "meta.change_password").Path, row(tb, "meta.change_password").Params = "/.well-known/{a}", paramsType
			},
			want: []string{`row "meta.change_password": ` + suffixRule},
		},
		"one suffix twice": {
			edit: func(tb *httpwire.Table) {
				tb.Endpoints = append(tb.Endpoints, wellKnownRow("account.change_password", http.MethodPost, "/.well-known/change-password"))
			},
			want: []string{`row "meta.change_password" and row "account.change_password" declare one /.well-known/ suffix: a table declares each once`},
		},
		"one suffix in two spellings": {
			edit: func(tb *httpwire.Table) {
				tb.Endpoints = append(tb.Endpoints, wellKnownRow("account.change_password", http.MethodPost, "/.well-known/change%2Dpassword"))
			},
			want: []string{`row "meta.change_password" and row "account.change_password" declare one /.well-known/ suffix`},
		},
		"one suffix through an encoded root": {
			edit: func(tb *httpwire.Table) {
				tb.Prefix = ""
				tb.Endpoints = append(tb.Endpoints, wellKnownRow("account.change_password", http.MethodPost, "/%2Ewell-known/change-password"))
			},
			want: []string{`row "account.change_password": Path segment 1 decodes to ".well-known"`},
		},
		"one suffix through the Prefix": {
			edit: func(tb *httpwire.Table) {
				tb.Prefix = "/.well-known"
				tb.Endpoints = append(tb.Endpoints, wellKnownRow("account.change_password", http.MethodPost, "/change-password"))
			},
			want: []string{`Prefix segment 1 is ".well-known" once decoded`},
		},
		"an app row and an adapter's": {
			edit: func(tb *httpwire.Table) {
				tb.Endpoints = append(tb.Endpoints, wellKnownRow("meta.passkey_endpoints", http.MethodPost, "/.well-known/passkey-endpoints"))
				tb.Adapters = []httpwire.AdapterUse{{Adapter: passkeyAdapter(), Mount: []string{"access.passkey_endpoints"}}}
			},
			want: []string{`row "meta.passkey_endpoints"`, `row "access.passkey_endpoints" (adapter "accesshttp")`, "declare one /.well-known/ suffix"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := documentTable("/api")
			tb.Endpoints = append(tb.Endpoints, wellKnownRow("meta.change_password", http.MethodGet, "/.well-known/change-password"))
			tc.edit(tb)
			_, err := httpwire.Derive(described(tb), nil)
			for _, w := range tc.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("Derive = %v, want it to name %q", err, w)
				}
			}
		})
	}
}

// A wildcard suffix is refused as one, and a literal suffix spelling the
// same text percent-encoded is not its duplicate: only valid literal
// suffixes are keyed.
func TestWellKnownKeysOnlyLiteralSuffixes(t *testing.T) {
	tb := documentTable("/api")
	wild := wellKnownRow("meta.get", http.MethodGet, "/.well-known/{a}")
	wild.Params = paramsType
	tb.Endpoints = append(tb.Endpoints, wild, wellKnownRow("meta.cancel", http.MethodPost, "/.well-known/%7Ba%7D"))
	_, err := httpwire.Derive(described(tb), nil)
	if err == nil || !strings.Contains(err.Error(), `row "meta.get": Path is under /.well-known/, so it is /.well-known/ then one literal suffix segment`) {
		t.Fatalf("Derive = %v, want the wildcard suffix refused", err)
	}
	if strings.Contains(err.Error(), "meta.cancel") || strings.Contains(err.Error(), "declare one") {
		t.Errorf("Derive = %v, want no refusal of the literal row and no duplicate", err)
	}
}

// Under no Prefix, a one-segment wildcard row (a POST, beside the table's
// GET rows) serves no path under
// /.well-known/ and is accepted beside a /.well-known/ row.
func TestWellKnownBesideARootWildcard(t *testing.T) {
	tb := documentTable("")
	any := wellKnownRow("meta.cancel", http.MethodPost, "/{a}")
	any.Params = reflect.TypeFor[struct {
		A userName `json:"a"`
	}]()
	tb.Endpoints = append(tb.Endpoints, any, wellKnownRow("meta.change_password", http.MethodPost, "/.well-known/change-password"))
	if _, err := httpwire.Derive(described(tb), nil); err != nil {
		t.Errorf("Derive = %v, want /{a} accepted beside a /.well-known/ row", err)
	}
}
