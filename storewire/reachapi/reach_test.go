package reachapi_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/reachapi"
	"github.com/cplieger/go/storewire/settingsapi"
)

const (
	hint = "AAAAAAAAAAAAAAAAAAAAAA"
	name = "notes.example" // the app's name at its proxy
)

// home is an app that runs, with its page of settings behind its own ports.
type home struct {
	t       *testing.T
	section *reachapi.Section
	ports   *httpserver.Ports
	set     *sqlitestore.Set
	client  *http.Client
	aliases []string // the app's names, which another section holds
}

func (*home) Admit(r *http.Request, _ string, _ httpwire.Access, _ bool) httpwire.Admission {
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", hint, nil), "session")
}

func (*home) Codes(httpwire.Access) []errcode.Code { return nil }

func newHome(t *testing.T) *home {
	t.Helper()
	h := &home{t: t}
	quiet := slog.New(slog.DiscardHandler)
	h.section = reachapi.New(reachapi.Config{
		Logger: quiet,
		Names: func(context.Context, sqlitestore.Queryer) (public, aliases []string, err error) {
			return nil, h.aliases, nil
		},
	})
	seal := sealed.New([32]byte{1})
	all, err := settings.New("test", seal, httpwire.FieldsRefused, h.section.Definition())
	if err != nil {
		t.Fatal(err)
	}
	h.set, err = sqlitestore.Create(t.Context(), sqlitestore.Config{
		Dir: filepath.Join(t.TempDir(), "live"), Version: "test", Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part()}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.set.Close(context.Background()) })
	file := func() (*sqlitestore.DB, error) { return h.set.DB("app") }
	db, err := file()
	if err != nil {
		t.Fatal(err)
	}

	data, ok := t.TempDir(), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	h.ports, err = h.section.OpenPorts(t.Context(), db, &httpserver.PortsConfig{
		Name: "app", DataDir: data, Addrs: httpserver.PortAddrs{HTTPS: "127.0.0.1:0", Plain: "127.0.0.1:0", Ops: "127.0.0.1:0"},
		Metrics: ok, Healthz: ok, Readyz: ok, Logger: quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	session := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session"}, Scope: "owner"}
	adapter, err := settingsapi.Adapter(settingsapi.Set{
		Name: "settings", Settings: all, File: file, Read: session, Save: session,
		Who: func(context.Context) string { return "ada" }, Rows: []settingsapi.Row{h.section.Row()},
		Landed: h.section.Apply,
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := httpwire.NewCatalog(reachapi.Specs())
	if err != nil {
		t.Fatal(err)
	}
	keys, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]string, len(adapter.Endpoints))
	for i := range adapter.Endpoints {
		rows[i] = adapter.Endpoints[i].Name
	}
	api, err := httpwire.New(&httpwire.Table{
		Prefix: "/api", Catalog: catalog, Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}},
		Adapters: []httpwire.AdapterUse{{Adapter: adapter, Mount: rows}},
	}, nil, httpwire.WithKeyRate(keys), httpwire.WithLogger(quiet), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(h),
		httpwire.WithSealer(seal), httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:1" }))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- h.ports.Run(ctx, &httpserver.Site{
			Handler: api, CredentialNames: func() httpserver.CredentialNames { return httpserver.CredentialNames{Cookies: []string{"sid"}} },
		})
	}()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Errorf("Run = %v", err)
		}
	})
	bundle, err := os.ReadFile(filepath.Join(data, "tls-public", "bundle.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(bundle)
	h.client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost"}}}
	return h
}

// call sends one call to the page's API, plain and as a proxy would where through is set.
func (h *home) call(through bool, method, path, tag string, body any) (status int, out map[string]any) {
	h.t.Helper()
	base := "https://" + h.ports.Addrs().HTTPS
	if through {
		base = "http://" + h.ports.Addrs().Plain
	}
	sent, err := json.Marshal(body)
	if err != nil {
		h.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(h.t.Context(), method, base+"/api/settings/reach"+path, strings.NewReader(string(sent)))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Host = "localhost"
	req.Header.Set("Cookie", "sid=1")
	req.Header.Set("Origin", "https://localhost")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Account-Expect", `"`+hint+`"`)
	req.Header.Set("Wire-Version", "1.0")
	if tag != "" {
		req.Header.Set("If-Match", `"`+tag+`"`)
	}
	if through {
		req.Host = name
		req.Header.Set("Origin", "https://"+name)
		req.Header.Set("X-Forwarded-For", "192.0.2.7")
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := json.Unmarshal(text, &out); err != nil {
		h.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, text)
	}
	return resp.StatusCode, out
}

// save saves v and answers the fields it is refused at with their codes, nil when it is
// saved.
func (h *home) save(through bool, v map[string]any) map[string]string {
	h.t.Helper()
	_, now := h.call(through, http.MethodGet, "", "", nil)
	tag, ok := now["tag"].(string)
	if !ok {
		h.t.Fatalf("the section reads %v", now)
	}
	whole := map[string]any{"trusted_proxies": []string{}, "monitoring_names": []string{}, "certificate_path": "", "key_path": ""}
	maps.Copy(whole, v)
	status, out := h.call(through, http.MethodPut, "", tag, map[string]any{"value": whole})
	if status == http.StatusOK {
		return nil
	}
	got := map[string]string{}
	fields, _ := out["fields"].([]any)
	for _, f := range fields {
		x, _ := f.(map[string]any)
		path, _ := x["path"].(string)
		code, _ := x["code"].(string)
		got[path] = code
	}
	if len(got) == 0 {
		h.t.Fatalf("the save answers %d %v", status, out)
	}
	return got
}

func (h *home) monitoring(host string) int {
	h.t.Helper()
	req, err := http.NewRequestWithContext(h.t.Context(), http.MethodGet, "http://"+h.ports.Addrs().Ops+"/healthz", http.NoBody)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Host = host
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func trusted(h *home) []string {
	var out []string
	for _, p := range h.ports.TrustedProxies().Live() {
		out = append(out, p.String())
	}
	return out
}

func TestSection_aSaveIsInForceWhenItIsAnswered(t *testing.T) {
	h := newHome(t)
	if h.monitoring("prometheus.example") != http.StatusForbidden {
		t.Fatal("the name is answered before the save")
	}
	if bad := h.save(false, map[string]any{"trusted_proxies": []string{"192.0.2.9"}, "monitoring_names": []string{"prometheus.example"}}); bad != nil {
		t.Fatalf("refused at %v", bad)
	}
	if got := h.monitoring("prometheus.example"); got != http.StatusOK {
		t.Errorf("the monitoring port answers %d after the save", got)
	}
	if got := trusted(h); !slices.Equal(got, []string{"192.0.2.9/32"}) {
		t.Errorf("trusted now: %v", got)
	}
}

func TestSection_whatASaveIsRefusedAt(t *testing.T) {
	h := newHome(t)
	for about, c := range map[string]struct {
		save map[string]any
		want map[string]string
	}{
		"no address and one twice": {
			map[string]any{"trusted_proxies": []string{"proxy", "192.0.2.9", "192.0.2.9"}},
			map[string]string{"value.trusted_proxies[0]": "pattern", "value.trusted_proxies[2]": "duplicate"},
		},
		"everybody":     {map[string]any{"trusted_proxies": []string{"0.0.0.0/0"}}, map[string]string{"value.trusted_proxies[0]": "pattern"}},
		"no host":       {map[string]any{"monitoring_names": []string{"a b"}}, map[string]string{"value.monitoring_names[0]": "pattern"}},
		"half":          {map[string]any{"certificate_path": "/certs/fullchain.pem"}, map[string]string{"value.key_path": "certificate_half"}},
		"nothing there": {map[string]any{"certificate_path": "/nowhere/a.pem", "key_path": "/nowhere/b.pem"}, map[string]string{"value.certificate_path": "certificate_missing"}},
	} {
		t.Run(about, func(t *testing.T) {
			if got := h.save(false, c.save); !maps.Equal(got, c.want) {
				t.Errorf("refused at %v, want %v", got, c.want)
			}
		})
	}
	if got := trusted(h); len(got) != 0 {
		t.Errorf("a refused save trusts %v", got)
	}
}

// Somebody who came through the proxy cannot take it away, and at the app's own address can.
func TestSection_nobodyShutsThemselvesOut(t *testing.T) {
	h := newHome(t)
	h.aliases = []string{"https://" + name}
	if err := h.section.AddProxy(t.Context(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if got, want := h.save(true, nil), map[string]string{"value.trusted_proxies": "reach_shuts_this_page"}; !maps.Equal(got, want) {
		t.Errorf("refused at %v, want %v", got, want)
	}
	if bad := h.save(true, map[string]any{"trusted_proxies": []string{"127.0.0.1", "192.0.2.9"}}); bad != nil {
		t.Errorf("a save that keeps the proxy is refused at %v", bad)
	}
}

func TestSection_AddProxy(t *testing.T) {
	h := newHome(t)
	for range 2 {
		if err := h.section.AddProxy(t.Context(), "172.20.0.5"); err != nil {
			t.Fatal(err)
		}
	}
	if got := trusted(h); !slices.Equal(got, []string{"172.20.0.5/32"}) {
		t.Errorf("trusted after the command: %v", got)
	}
	err := h.section.AddProxy(t.Context(), "proxy")
	var bad errcode.FieldErrors
	if !asFields(err, &bad) || len(bad) != 1 || bad[0].Path != "trusted_proxies[1]" || bad[0].Code != errcode.FieldPattern {
		t.Errorf("AddProxy of no address = %v", err)
	}
	if err := h.section.Reset(t.Context()); err != nil || len(trusted(h)) != 0 {
		t.Errorf("Reset = %v, trusted %v", err, trusted(h))
	}
}

func asFields(err error, to *errcode.FieldErrors) (ok bool) {
	*to, ok = err.(errcode.FieldErrors) //nolint:errorlint // the section returns it itself
	return ok
}

// The app's names lie in another section, whose save calls Apply.
func TestSection_theNamesOfTheApp(t *testing.T) {
	h := newHome(t)
	h.aliases = []string{"https://" + name}
	if err := h.section.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+h.ports.Addrs().HTTPS+"/api/settings/reach", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = name
	req.Header.Set("Cookie", "sid=1")
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the app answers its new name with %d", resp.StatusCode)
	}
}

func TestSection_beforeThePortsAreOpen(t *testing.T) {
	s := reachapi.New(reachapi.Config{})
	if s.Apply(t.Context()) == nil || s.AddProxy(t.Context(), "192.0.2.9") == nil || s.Reset(t.Context()) == nil {
		t.Error("a section without ports answers that it did something")
	}
}

// A later version of the app, or a hand in the file, has left what nobody can read. The app
// opens all the same, and the command on the server sets it right.
func TestSection_whatNobodyCanReadShutsNobodyOut(t *testing.T) {
	h := newHome(t)
	if err := h.section.AddProxy(t.Context(), "172.20.0.5"); err != nil {
		t.Fatal(err)
	}
	db, err := h.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update settings_sections set body = json_set(body, '$.trusted_proxies', 'many') where name = 'reach'")
			return err
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := h.section.Apply(t.Context()); err != nil {
		t.Errorf("the ports say %v, want that they go on", err)
	}
	if err := h.section.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	var body string
	err = db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return tx.QueryRowContext(ctx, "select body from settings_sections where name = 'reach'").Scan(&body)
	})
	if err != nil || strings.Contains(body, "many") {
		t.Errorf("after the command the file has %s, %v", body, err)
	}
}
