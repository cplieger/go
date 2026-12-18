package httpwire_test

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// exportWrite is a POST to the fixture's archive.export row, which answers
// 200 when its handler runs.
func exportWrite(header ...string) *http.Request {
	return request(http.MethodPost, "/api/archive/export", "", header...)
}

// The schemes each case's table holds in place of the fixture's session
// cookie: the gate checks a write for cross-origin when a browser may
// attach a credential by itself, a cookie or a client certificate, or when
// an ambient admission needs none.
//
// A mutual-TLS or ambient table keeps a bearer session for its Keyed row,
// and archive.export accepts both.
var gateTables = map[string]struct {
	schemes []httpwire.Scheme
	names   httpserver.CredentialNames
	gated   bool
}{
	"a cookie table": {
		schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}},
		names:   httpserver.CredentialNames{Cookies: []string{"sid"}},
		gated:   true,
	},
	"a mutual-TLS table": {
		schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeBearer}, {Name: "cert", Kind: httpwire.SchemeMutualTLS}},
		names:   httpserver.CredentialNames{EveryWrite: true},
		gated:   true,
	},
	"an ambient table": {
		schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeBearer}, {Name: "bypass", Kind: httpwire.SchemeAmbient}},
		names:   httpserver.CredentialNames{EveryWrite: true},
		gated:   true,
	},
	"a bearer table": {
		schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeBearer}},
	},
}

// CredentialNames names every cookie scheme's cookie and asks the gate to
// check every write of a table with a mutual-TLS or ambient scheme, the
// same on the table an app writes and on the one New serves.
func TestCredentialNames(t *testing.T) {
	for name, c := range gateTables {
		t.Run(name, func(t *testing.T) {
			tc := gateCase(t, c.schemes)
			if got := tc.tb.CredentialNames(); !reflect.DeepEqual(got, c.names) {
				t.Errorf("before New: CredentialNames %+v, want %+v", got, c.names)
			}
			if got := tc.mustBuild(t).Table().CredentialNames(); !reflect.DeepEqual(got, c.names) {
				t.Errorf("after New: CredentialNames %+v, want %+v", got, c.names)
			}
		})
	}
	t.Run("each scheme kind alone", func(t *testing.T) {
		for kind, want := range map[httpwire.SchemeKind]httpserver.CredentialNames{
			httpwire.SchemeAPIKeyCookie: {Cookies: []string{"p"}},
			httpwire.SchemeAPIKeyHeader: {},
			httpwire.SchemeBearer:       {},
			httpwire.SchemeMutualTLS:    {EveryWrite: true},
			httpwire.SchemeNone:         {},
			httpwire.SchemeAmbient:      {EveryWrite: true},
		} {
			param := ""
			if kind == httpwire.SchemeAPIKeyCookie || kind == httpwire.SchemeAPIKeyHeader {
				param = "p"
			}
			tb := &httpwire.Table{Schemes: []httpwire.Scheme{{Name: "s", Kind: kind, Param: param}}}
			if got := tb.CredentialNames(); !reflect.DeepEqual(got, want) {
				t.Errorf("kind %d: CredentialNames %+v, want %+v", kind, got, want)
			}
		}
	})
	t.Run("two cookie schemes", func(t *testing.T) {
		tc := newCase(t)
		acceptKey(t, tc)
		tc.tb.Schemes = append(tc.tb.Schemes, httpwire.Scheme{Name: "device", Kind: httpwire.SchemeAPIKeyCookie, Param: "dev"})
		row(tc.tb, "job.get").Access.Schemes = []string{"session", "key", "device"}
		want := httpserver.CredentialNames{Cookies: []string{"sid", "dev"}}
		if got := tc.tb.CredentialNames(); !reflect.DeepEqual(got, want) {
			t.Errorf("CredentialNames %+v, want %+v", got, want)
		}
	})
}

// Every row lists cross_origin_refused, which the gates answer in front of
// every route. A write row of a table the gate checks, reached with no gate
// in front, answers internal_not_run (nothing ran), logged once per row;
// under a gate covering every write it runs. A read, and any row of a table
// the gate does not check, runs either way.
func TestWriteNeedsTheGate(t *testing.T) {
	for name, c := range gateTables {
		t.Run(name, func(t *testing.T) {
			tc := gateCase(t, c.schemes)
			sink := &logSink{}
			tc.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			api := tc.mustBuild(t)
			for _, ep := range api.Table().Endpoints {
				if !slices.Contains(ep.Errors, "cross_origin_refused") {
					t.Errorf("row %s does not list cross_origin_refused", ep.Name)
				}
			}
			want := http.StatusOK
			if c.gated {
				want = http.StatusInternalServerError
			}
			for range 2 {
				rec := answer(api, exportWrite("Ungated", "1"))
				if rec.Code != want || (c.gated && envelopeOf(t, rec).Code != "internal_not_run") {
					t.Fatalf("an ungated write answered %d %q, want %d", rec.Code, rec.Body.String(), want)
				}
			}
			if rec := answer(api, exportWrite()); rec.Code != http.StatusOK {
				t.Errorf("a gated write answered %d %q, want 200", rec.Code, rec.Body.String())
			}
			if rec := answer(api, request(http.MethodGet, "/api/jobs", "", "Ungated", "1")); rec.Code != http.StatusOK {
				t.Errorf("an ungated read answered %d %q, want 200", rec.Code, rec.Body.String())
			}
			logged := 0
			for _, line := range sink.all() {
				if strings.HasPrefix(line, "ERROR") && strings.Contains(line, "archive.export") {
					logged++
				}
			}
			if want := map[bool]int{true: 1, false: 0}[c.gated]; logged != want {
				t.Errorf("logged %d errors for archive.export, want %d: %q", logged, want, sink.all())
			}
		})
	}
}

// A write whose gate matched but whose cross-origin check leaves out a
// credential the table names answers internal_not_run, logged once per row
// with the uncovered credential, beside the once-per-row line of a write no
// gate passed, and runs under a gate covering the table's own names.
func TestWriteNeedsAGateCoveringTheTable(t *testing.T) {
	for name, c := range map[string]struct {
		schemes []httpwire.Scheme
		short   httpserver.CredentialNames
		want    string
	}{
		"a cookie table":     {gateTables["a cookie table"].schemes, httpserver.CredentialNames{Cookies: []string{"other"}}, "credential=cookie sid"},
		"a mutual-TLS table": {gateTables["a mutual-TLS table"].schemes, httpserver.CredentialNames{Cookies: []string{"sid"}}, "credential=every write"},
		"an ambient table":   {gateTables["an ambient table"].schemes, httpserver.CredentialNames{Cookies: []string{"sid"}}, "credential=every write"},
		"a two-cookie table": {twoCookies, httpserver.CredentialNames{Cookies: []string{"sid"}}, "credential=cookie dev"},
	} {
		t.Run(name, func(t *testing.T) {
			tc := gateCase(t, c.schemes)
			sink := &logSink{}
			tc.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			api := tc.mustBuild(t)
			under := func(names httpserver.CredentialNames) *http.Request {
				r := exportWrite("Ungated", "1")
				return r.WithContext(httpserver.WithTestAuthorityCovering(r.Context(), "example.com", names))
			}
			for range 2 {
				if rec := answer(api, under(c.short)); rec.Code != http.StatusInternalServerError || envelopeOf(t, rec).Code != "internal_not_run" {
					t.Fatalf("a write under a gate short of the table's names answered %d %q, want 500 internal_not_run", rec.Code, rec.Body.String())
				}
				if rec := answer(api, exportWrite("Ungated", "1")); rec.Code != http.StatusInternalServerError || envelopeOf(t, rec).Code != "internal_not_run" {
					t.Fatalf("a write no gate passed answered %d %q, want 500 internal_not_run", rec.Code, rec.Body.String())
				}
			}
			if rec := answer(api, under(tc.tb.CredentialNames())); rec.Code != http.StatusOK {
				t.Errorf("a write under a gate covering the table's names answered %d %q, want 200", rec.Code, rec.Body.String())
			}
			var logged []string
			for _, line := range sink.all() {
				if strings.HasPrefix(line, "ERROR") && strings.Contains(line, "archive.export") {
					logged = append(logged, line)
				}
			}
			short := slices.IndexFunc(logged, func(l string) bool { return strings.Contains(l, c.want) })
			ungated := slices.IndexFunc(logged, func(l string) bool { return strings.Contains(l, "no HTTPSGate or HTTPGate") })
			if len(logged) != 2 || short < 0 || ungated < 0 {
				t.Errorf("logged %q for archive.export, want one line holding %s and one for the write no gate passed", logged, c.want)
			}
		})
	}
}

// twoCookies are the schemes of a table whose writes accept either of two
// cookies.
var twoCookies = []httpwire.Scheme{
	{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"},
	{Name: "device", Kind: httpwire.SchemeAPIKeyCookie, Param: "dev"},
}

// Below httpserver's own HTTPSGate, a write to a table with two cookie
// schemes runs only when the gate's CredentialNames name both: a gate naming
// one answers internal_not_run before the handler runs.
func TestWriteUnderTheHTTPSGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("OpenCerts needs a private directory, which filesafe refuses on Windows")
	}
	quiet := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	authorities, _ := httpserver.NewAuthorities([]string{"https://example.com"}, nil)
	// The renewal loop must outlive t.Context, which ends before cleanup.
	certs, err := httpserver.OpenCerts(context.Background(), httpserver.CertConfig{
		Dir: filepath.Join(dir, "keys"), TrustBundleFile: filepath.Join(dir, "bundle.pem"), FixedName: "app.test", Logger: quiet,
	}, authorities)
	if err != nil {
		t.Fatalf("OpenCerts: %v", err)
	}
	t.Cleanup(func() {
		if err := certs.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	trusted, _ := httpserver.NewTrustedProxies(t.Context(), nil, quiet)
	tc := gateCase(t, twoCookies)
	tc.opts["logger"] = httpwire.WithLogger(quiet)
	api := tc.mustBuild(t)
	for name, c := range map[string]struct {
		names httpserver.CredentialNames
		want  int
	}{
		"a gate naming one of the cookies": {httpserver.CredentialNames{Cookies: []string{"sid"}}, http.StatusInternalServerError},
		"a gate naming the table's names":  {tc.tb.CredentialNames(), http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			gate, err := httpserver.HTTPSGate(httpserver.GateConfig{
				Certs: certs, Trusted: trusted, Logger: quiet,
				CredentialNames: func() httpserver.CredentialNames { return c.names },
				HSTS:            httpserver.HSTS{MaxAge: 365 * 24 * time.Hour},
			})
			if err != nil {
				t.Fatalf("HTTPSGate: %v", err)
			}
			r := exportWrite("Ungated", "1", "Sec-Fetch-Site", "same-origin", "Cookie", "sid=s1")
			r.TLS = &tls.ConnectionState{HandshakeComplete: true}
			rec := answer(gate(api), r)
			if rec.Code != c.want || (c.want != http.StatusOK && envelopeOf(t, rec).Code != "internal_not_run") {
				t.Errorf("the write answered %d %q, want %d", rec.Code, rec.Body.String(), c.want)
			}
		})
	}
}

// gateCase is the fixture with schemes in place of its session cookie.
func gateCase(t *testing.T, schemes []httpwire.Scheme) *apiCase {
	t.Helper()
	tc := newCase(t)
	tc.tb.Schemes = schemes
	if len(schemes) > 1 {
		ep := row(tc.tb, "archive.export")
		ep.Access.Schemes = append(ep.Access.Schemes, schemes[1].Name)
	}
	return tc
}
