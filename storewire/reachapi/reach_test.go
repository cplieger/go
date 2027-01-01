package reachapi_test

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/core/slogx/capture"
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

	proxy = "127.0.0.2" // the address the proxy comes from, another one than the browser's
)

// home is an app that runs, with its page of settings behind its own ports.
type home struct {
	t       *testing.T
	section *reachapi.Section
	ports   *httpserver.Ports
	config  *httpserver.PortsConfig
	set     *sqlitestore.Set
	client  *http.Client
	log     *capture.Recorder
	by      string   // the name a browser opens the app by, "" for localhost
	from    string   // the address it comes from, "" for whatever it is
	asked   sync.Map // what the guard was last asked for each row
	opened  func()   // called each time the file of the settings is asked for
	broken  error    // why the file of the settings is not open
	unnamed error    // why the app's names cannot be read
}

func (h *home) Admit(r *http.Request, row string, a httpwire.Access, _ bool) httpwire.Admission {
	h.asked.Store(row, a)
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", hint, nil), "session")
}

func (*home) Codes(httpwire.Access) []errcode.Code { return nil }

// The app's names, in a file of their own as beside the accounts.
type named struct {
	Aliases reachapi.Names `json:"aliases"`
}

var names = &settings.Section[named]{Name: "address", Default: func() named { return named{Aliases: reachapi.Names{}} }}

func (h *home) names(ctx context.Context) (public, aliases []string, err error) {
	db, err := h.set.DB("accounts")
	if err != nil || h.unnamed != nil {
		return nil, nil, cmp.Or(h.unnamed, err)
	}
	err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		v, err := names.Get(ctx, tx)
		for _, n := range v.Aliases {
			aliases = append(aliases, string(n))
		}
		return err
	})
	return nil, aliases, err
}

func (h *home) rename(name string) {
	h.t.Helper()
	db, err := h.set.DB("accounts")
	if err == nil {
		err = db.Save(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := names.Change(ctx, tx, "ada", func(v *named) error { v.Aliases = reachapi.Names{reachapi.Name("https://" + name)}; return nil })
			return err
		})
	}
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *home) file() (*sqlitestore.DB, error) {
	if h.opened != nil {
		h.opened()
	}
	if h.broken != nil {
		return nil, h.broken
	}
	return h.set.DB("app")
}

// ownerAlone is what accesswire/signin asks for a save.
var ownerAlone = httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "owner", PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn}

func newHome(t *testing.T, save ...httpwire.Access) *home {
	t.Helper()
	h := &home{t: t}
	save = append(save, ownerAlone)
	quiet := slog.New(slog.DiscardHandler)
	log, rec := capture.New()
	h.log = rec
	var err error
	h.section, err = reachapi.New(&reachapi.Config{File: h.file, Names: h.names, Save: save[0], Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	seal := sealed.New([32]byte{1})
	all, err := settings.New("test", seal, httpwire.FieldsRefused, h.section.Definition())
	if err != nil {
		t.Fatal(err)
	}
	beside, err := settings.New("accounts", seal, httpwire.FieldsRefused, names)
	if err != nil {
		t.Fatal(err)
	}
	h.set, err = sqlitestore.Create(t.Context(), sqlitestore.Config{
		Dir: filepath.Join(t.TempDir(), "live"), Version: "test",
		Files: []sqlitestore.File{{Name: "accounts", Parts: []sqlitestore.Part{beside.Part()}}, {Name: "app", Parts: []sqlitestore.Part{all.Part()}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.set.Close(context.Background()) })
	data, ok := t.TempDir(), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	h.config = &httpserver.PortsConfig{
		Name: "app", DataDir: data, Addrs: httpserver.PortAddrs{HTTPS: "127.0.0.1:0", Plain: "127.0.0.1:0", Ops: "127.0.0.1:0"},
		Metrics: ok, Healthz: ok, Readyz: ok, Logger: quiet,
	}
	h.ports, err = h.section.OpenPorts(t.Context(), h.config)
	if err != nil {
		t.Fatal(err)
	}
	session := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session"}, Scope: "owner"} // which a key may have
	adapter, err := settingsapi.Adapter(settingsapi.Set{
		Name: "settings", Settings: all, File: h.file, Read: session, Save: session,
		Who: func(context.Context) string { return "ada" }, Rows: []settingsapi.Row{h.section.Row()},
		May:    func(context.Context, string) bool { return true },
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
	schemes := []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}}
	if slices.Contains(save[0].Schemes, "key") {
		schemes = append(schemes, httpwire.Scheme{Name: "key", Kind: httpwire.SchemeBearer})
	}
	api, err := httpwire.New(&httpwire.Table{
		Prefix: "/api", Catalog: catalog, Schemes: schemes,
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
	if !through && h.by != "" {
		req.Host = h.by
		req.Header.Set("Origin", "https://"+h.by)
	}
	resp, err := h.browser(through).Do(req)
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

// browser is what sends a call, from the proxy's address where through is set.
func (h *home) browser(through bool) *http.Client {
	h.t.Helper()
	base, ok := h.client.Transport.(*http.Transport)
	if !ok {
		h.t.Fatal("the client has another transport")
	}
	tr, from := base.Clone(), h.from
	tr.DisableKeepAlives = true
	if through {
		from = proxy
	}
	if from != "" {
		tr.DialContext = (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}).DialContext
	}
	if h.by != "" {
		tr.TLSClientConfig.ServerName = h.by
	}
	return &http.Client{Transport: tr}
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

// check is the look at v while somebody types, with what it refuses and what it warns of.
func (h *home) check(v map[string]any) (refused map[string]string, warned map[string]int) {
	h.t.Helper()
	whole := map[string]any{"trusted_proxies": []string{}, "monitoring_names": []string{}, "certificate_path": "", "key_path": ""}
	maps.Copy(whole, v)
	status, out := h.call(false, http.MethodPost, "/check", "", map[string]any{"value": whole})
	if status != http.StatusOK {
		h.t.Fatalf("the check answers %d %v", status, out)
	}
	warned = map[string]int{}
	warnings, _ := out["warnings"].([]any)
	for _, w := range warnings {
		x, _ := w.(map[string]any)
		code, _ := x["code"].(string)
		n, _ := x["count"].(float64)
		warned[code] = int(n)
	}
	refused = map[string]string{}
	fields, _ := out["fields"].(map[string]any)
	for path, f := range fields {
		x, _ := f.(map[string]any)
		if code, _ := x["code"].(string); code != "" {
			refused[path] = code
		}
	}
	return refused, warned
}

// write puts value into what is stored of the section, as a later version or a hand would.
func (h *home) write(at, value string) {
	h.t.Helper()
	db, err := h.set.DB("app")
	if err == nil {
		err = db.Save(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update settings_sections set body = json_set(body, ?, ?) where name = 'reach'", at, value)
			return err
		})
	}
	if err != nil {
		h.t.Fatal(err)
	}
}

// stored is the section as it stands in the file.
func (h *home) stored() (body string) {
	h.t.Helper()
	db, err := h.set.DB("app")
	if err == nil {
		err = db.Read(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			return tx.QueryRowContext(ctx, "select body from settings_sections where name = 'reach'").Scan(&body)
		})
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return body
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
	h.rename(name)
	if _, err := h.section.AddProxy(t.Context(), proxy); err != nil {
		t.Fatal(err)
	}
	if got, want := h.save(true, nil), map[string]string{"value.trusted_proxies": "reach_shuts_this_page"}; !maps.Equal(got, want) {
		t.Errorf("refused at %v, want %v", got, want)
	}
	if bad := h.save(true, map[string]any{"trusted_proxies": []string{proxy, "192.0.2.9"}}); bad != nil {
		t.Errorf("a save that keeps the proxy is refused at %v", bad)
	}
	if bad := h.save(false, nil); bad != nil || len(trusted(h)) != 0 {
		t.Errorf("at the app's own address the proxy cannot be taken away: refused at %v, trusted %v", bad, trusted(h))
	}
}

// nginx without a proxy_set_header line, added on a page that came through it.
func TestSection_aProxyThatDoesNotSayHowItWasReached(t *testing.T) {
	h := newHome(t)
	h.from = proxy
	if got, want := h.save(false, map[string]any{"trusted_proxies": []string{proxy}}), map[string]string{"value.trusted_proxies": "reach_shuts_this_page"}; !maps.Equal(got, want) {
		t.Errorf("refused at %v, want %v", got, want)
	}
}

// A browser that knows a name by a certificate it trusts takes no other one there.
func TestSection_theCertificateOfTheNameThatThePageWasOpenedBy(t *testing.T) {
	h := newHome(t)
	h.rename(name)
	cert, key := outside(t, h, name)
	files := map[string]any{"certificate_path": cert, "key_path": key}
	if bad := h.save(false, files); bad != nil {
		t.Fatalf("good files are refused at %v", bad)
	}
	h.by = name
	gone := map[string]string{"value.certificate_path": "reach_certificate_needs_number"}
	if got := h.save(false, nil); !maps.Equal(got, gone) {
		t.Errorf("without the certificate: refused at %v, want %v", got, gone)
	}
	if got, _ := h.check(nil); !maps.Equal(got, gone) {
		t.Errorf("the check without the certificate = %v, want %v", got, gone)
	}
	want := map[string]string{"value.certificate_path": "certificate_missing"}
	if got := h.save(false, map[string]any{"certificate_path": cert + "x", "key_path": key}); !maps.Equal(got, want) {
		t.Errorf("a mistyped path: refused at %v, want %v alone", got, want)
	}
	h.by = ""
	if bad := h.save(false, nil); bad != nil {
		t.Errorf("at the app's own address the certificate cannot be taken away: %v", bad)
	}
}

// outside is a certificate for host in two files, which h's browser trusts.
func outside(t *testing.T, h *home, host string) (cert, key string) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, private.Public(), private)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, key = filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	text := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	for file, b := range map[string][]byte{cert: text, key: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret})} {
		if err := os.WriteFile(file, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tr, ok := h.client.Transport.(*http.Transport)
	if !ok || !tr.TLSClientConfig.RootCAs.AppendCertsFromPEM(text) {
		t.Fatal("the browser does not take the certificate")
	}
	return cert, key
}

func TestNew_whoMaySaveTheSection(t *testing.T) {
	h := newHome(t)
	if bad := h.save(false, nil); bad != nil {
		t.Fatalf("refused at %v", bad)
	}
	got, _ := h.asked.Load("settings.reach.save")
	if a, _ := got.(httpwire.Access); !a.PersonOnly || a.RecentAuth != httpwire.RecentFullSignIn || a.Scope != "owner" {
		t.Errorf("the guard is asked for %+v, want an owner after a recent full sign-in, whatever the set asks for", got)
	}
	for about, less := range map[string]func(*httpwire.Access){
		"a key alone":              func(a *httpwire.Access) { a.Class, a.PersonOnly, a.RecentAuth = httpwire.Key, false, 0 },
		"a key and an old sign-in": func(a *httpwire.Access) { a.Class, a.PersonOnly, a.RecentAuth = httpwire.Scoped, false, 0 },
		"a key without a right":    func(a *httpwire.Access) { a.Class, a.PersonOnly, a.Scope = httpwire.Scoped, false, "" },
		"a session of whom":        func(a *httpwire.Access) { a.PersonOnly = false },
		"an old sign-in":           func(a *httpwire.Access) { a.RecentAuth = 0 },
		"a code alone":             func(a *httpwire.Access) { a.RecentAuth = httpwire.RecentStepUp },
		"whoever is signed in":     func(a *httpwire.Access) { a.Scope = "" },
	} {
		save := ownerAlone
		less(&save)
		if _, err := reachapi.New(&reachapi.Config{File: h.file, Save: save}); err == nil {
			t.Errorf("New takes a section that %s may save", about)
		}
	}
	// An app whose keys can have the right asks for it, and a person for the sign-in as well.
	withKeys := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "sign_in", RecentAuth: httpwire.RecentFullSignIn}
	h = newHome(t, withKeys)
	if bad := h.save(false, nil); bad != nil {
		t.Errorf("refused at %v", bad)
	}
	got, _ = h.asked.Load("settings.reach.save")
	if a, _ := got.(httpwire.Access); a.Class != httpwire.Scoped || a.PersonOnly || a.RecentAuth != httpwire.RecentFullSignIn || a.Scope != "sign_in" || !slices.Equal(a.Schemes, withKeys.Schemes) {
		t.Errorf("the guard is asked for %+v, want %+v", got, withKeys)
	}
	if _, err := reachapi.New(&reachapi.Config{Save: ownerAlone}); err == nil {
		t.Error("New takes a section without a file")
	}
}

// A check asks for no recent sign-in, so it must not tell which files the machine has.
func TestSection_aCheckReadsNoFiles(t *testing.T) {
	h := newHome(t)
	if refused, _ := h.check(map[string]any{"certificate_path": "/nowhere/a.pem", "key_path": "/nowhere/b.pem"}); len(refused) != 0 {
		t.Errorf("a check tells of files: %v", refused)
	}
	want := map[string]string{"value.key_path": "certificate_half"}
	if refused, _ := h.check(map[string]any{"certificate_path": "/nowhere/a.pem"}); !maps.Equal(refused, want) {
		t.Errorf("a check of one path = %v, want %v", refused, want)
	}
}

func TestSection_whatItWarnsOf(t *testing.T) {
	h := newHome(t)
	own := ""
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			own = n.IP.String()
		}
	}
	type warned = map[string]int
	check := func(want warned, proxies ...string) {
		t.Helper()
		if refused, got := h.check(map[string]any{"trusted_proxies": proxies}); len(refused) != 0 || !maps.Equal(got, want) {
			t.Errorf("a check of %v refuses %v and warns of %v, want %v", proxies, refused, got, want)
		}
	}
	check(warned{}, "192.0.2.9", "2001:db8::9/128")
	check(warned{"reach_network_trusted": 2}, "192.0.2.0/24", "2001:db8::/64", "192.0.2.9")
	if own != "" {
		check(warned{"reach_gateway_trusted": 1}, own)
	}
	if bad := h.save(false, map[string]any{"trusted_proxies": []string{"192.0.2.0/24"}}); bad != nil {
		t.Fatalf("a warning stops the save: %v", bad)
	}
	check(warned{}, "192.0.2.0/24", "198.51.100.7")
	want := map[string]string{"value.trusted_proxies[0]": "pattern"}
	if refused, got := h.check(map[string]any{"trusted_proxies": []string{"0.0.0.0/0"}}); !maps.Equal(refused, want) || len(got) != 0 {
		t.Errorf("a check of everybody refuses %v and warns of %v, want %v and no warning", refused, got, want)
	}
}

// A code without a spec would fail the save it belongs to, also for a reason that a later
// version of the ports gives.
func TestCertificateCode_everyReasonHasASentence(t *testing.T) {
	specs, seen := reachapi.Specs(), map[errcode.Code]bool{}
	for _, r := range []httpserver.CertFilesReason{
		httpserver.CertFilesHalf, httpserver.CertFilesBadPath, httpserver.CertFilesMissing, httpserver.CertFilesLinkBroken, httpserver.CertFilesUnreadable,
		httpserver.CertFilesMalformed, httpserver.CertFilesMismatch, httpserver.CertFilesExpired, httpserver.CertFilesNotYetValid, httpserver.CertFilesNoHostName,
	} {
		code := reachapi.CertificateCode(r)
		if specs[code].Remediation == "" || seen[code] {
			t.Errorf("the reason %s has no sentence of its own", r)
		}
		seen[code] = true
	}
	if code := reachapi.CertificateCode("of_later"); specs[code].Remediation == "" {
		t.Errorf("an unknown reason is the code %s, which the catalog does not have", code)
	}
}

func TestSection_AddProxy(t *testing.T) {
	h := newHome(t)
	for range 2 {
		if warns, err := h.section.AddProxy(t.Context(), "172.20.0.5"); err != nil || len(warns) != 0 {
			t.Fatalf("AddProxy = %v, %v", warns, err)
		}
	}
	if got := trusted(h); !slices.Equal(got, []string{"172.20.0.5/32"}) {
		t.Errorf("trusted after the command: %v", got)
	}
	_, err := h.section.AddProxy(t.Context(), "proxy")
	var bad errcode.FieldErrors
	if !asFields(err, &bad) || len(bad) != 1 || bad[0].Path != "trusted_proxies[1]" || bad[0].Code != errcode.FieldPattern {
		t.Errorf("AddProxy of no address = %v", err)
	}
	if warns, err := h.section.AddProxy(t.Context(), "192.0.2.0/24"); err != nil || !slices.Equal(warns, []errcode.Code{reachapi.CodeNetwork}) {
		t.Errorf("AddProxy of a network = %v, %v, want the warning of the page", warns, err)
	}
	if err := h.section.Reset(t.Context()); err != nil || len(trusted(h)) != 0 {
		t.Errorf("Reset = %v, trusted %v", err, trusted(h))
	}
}

// A later version of the app takes less than the one that saved it.
func TestSection_AddProxy_besideAnEntryThatIsNoLongerTaken(t *testing.T) {
	h := newHome(t)
	if _, err := h.section.AddProxy(t.Context(), "172.20.0.5"); err != nil {
		t.Fatal(err)
	}
	h.write("$.trusted_proxies[0]", "::/64")
	h.write("$.monitoring_names[0]", "a b")
	if _, err := h.section.AddProxy(t.Context(), "172.20.0.6"); err != nil {
		t.Errorf("AddProxy beside an old entry = %v", err)
	}
	if got := trusted(h); !slices.Equal(got, []string{"172.20.0.6/32"}) {
		t.Errorf("trusted: %v", got)
	}
}

// A command that ends as soon as its change is saved leaves no ports behind that do not know it.
func TestSection_AddProxy_ofACommandThatIsOver(t *testing.T) {
	h := newHome(t)
	ctx, end := context.WithCancel(t.Context())
	asked := 0
	h.opened = func() {
		if asked++; asked == 2 { // the first is for the save
			end()
		}
	}
	if _, err := h.section.AddProxy(ctx, "172.20.0.5"); err != nil || ctx.Err() == nil {
		t.Errorf("AddProxy = %v, the command is over: %v", err, ctx.Err())
	}
	if got := trusted(h); !slices.Equal(got, []string{"172.20.0.5/32"}) {
		t.Errorf("trusted: %v", got)
	}
}

// The change is on the disk, so nobody may be told that it was not saved.
func TestSection_aChangeThatThePortsCannotTakeOver(t *testing.T) {
	h := newHome(t)
	h.unnamed = errors.New("the accounts are not open")
	if _, err := h.section.AddProxy(t.Context(), "172.20.0.5"); !errors.Is(err, reachapi.ErrNotInForce) || !errors.Is(err, h.unnamed) {
		t.Errorf("AddProxy = %v, want ErrNotInForce with the cause", err)
	} else if s, is := errors.AsType[interface {
		error
		Saved() bool
	}](err); !is || !s.Saved() {
		t.Error("a command cannot tell that it is saved")
	}
	if got := trusted(h); len(got) != 0 {
		t.Errorf("trusted: %v", got)
	}
	h.unnamed = nil
	if err := h.section.Apply(t.Context()); err != nil || !slices.Equal(trusted(h), []string{"172.20.0.5/32"}) {
		t.Errorf("Apply = %v, trusted %v, want what was saved", err, trusted(h))
	}
}

// The page that says what is wrong needs a port, on the very day the settings cannot be read.
func TestSection_OpenPorts_withoutItsSettings(t *testing.T) {
	h := newHome(t)
	h.rename(name)
	if _, err := h.section.AddProxy(t.Context(), "172.20.0.5"); err != nil {
		t.Fatal(err)
	}
	again := *h.config
	again.DataDir = t.TempDir()
	open := func() *httpserver.Ports {
		t.Helper()
		ports, err := h.section.OpenPorts(t.Context(), &again)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ports.Close() })
		return ports
	}
	h.broken = errors.New("the file is damaged")
	first := open()
	if live := first.TrustedProxies().Live(); len(live) != 0 || !h.log.HasAttr("reach.settings.unreadable", "error", "the file is damaged") {
		t.Errorf("open without the settings: trusted %v, log %q", live, h.log.Messages())
	}
	h.broken = nil
	if err := h.section.Apply(t.Context()); err != nil || len(first.TrustedProxies().Live()) != 1 {
		t.Errorf("Apply once they can be read = %v, trusted %v", err, first.TrustedProxies().Live())
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	h.unnamed = errors.New("the accounts are damaged")
	if live := open().TrustedProxies().Live(); len(live) != 1 {
		t.Errorf("open without the names: trusted %v, want what can be read", live)
	}
	h.unnamed = nil
	over, end := context.WithCancel(t.Context())
	end()
	lines := len(h.log.Messages())
	if _, err := h.section.OpenPorts(over, &again); !errors.Is(err, context.Canceled) || len(h.log.Messages()) != lines {
		t.Errorf("OpenPorts of a start that is over = %v, log %q", err, h.log.Messages()[lines:])
	}
}

func asFields(err error, to *errcode.FieldErrors) (ok bool) {
	*to, ok = err.(errcode.FieldErrors) //nolint:errorlint // the section returns it itself
	return ok
}

// The app's names lie in another file, whose save calls Apply.
func TestSection_theNamesOfTheApp(t *testing.T) {
	h := newHome(t)
	h.rename(name)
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
	s, err := reachapi.New(&reachapi.Config{File: func() (*sqlitestore.DB, error) { return nil, errors.New("not open") }, Save: ownerAlone})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddProxy(t.Context(), "192.0.2.9"); err == nil || s.Apply(t.Context()) == nil || s.Reset(t.Context()) == nil {
		t.Error("a section without ports answers that it did something")
	}
}

// A hand in the file has left nothing that anybody can read. That is the day somebody needs the
// way back from the server.
func TestSection_theWayBackOverSettingsThatNobodyCanRead(t *testing.T) {
	for _, body := range []string{"[]", "null", "{"} {
		h := newHome(t)
		if _, err := h.section.AddProxy(t.Context(), "172.20.0.5"); err != nil {
			t.Fatal(err)
		}
		spoil := func() {
			t.Helper()
			db, err := h.set.DB("app")
			if err == nil {
				err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
					_, err := tx.ExecContext(ctx, "update settings_sections set body = ? where name = 'reach'", body)
					return err
				})
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		spoil()
		if _, err := h.section.AddProxy(t.Context(), "172.20.0.6"); err != nil || !slices.Equal(trusted(h), []string{"172.20.0.6/32"}) {
			t.Errorf("AddProxy over %s = %v, trusted %v", body, err, trusted(h))
		}
		spoil()
		if err := h.section.Reset(t.Context()); err != nil || len(trusted(h)) != 0 {
			t.Errorf("Reset over %s = %v, trusted %v", body, err, trusted(h))
		}
		if now := h.stored(); !strings.HasPrefix(now, `{"`) {
			t.Errorf("after Reset over %s the file has %s", body, now)
		}
	}
}

// A later version of the app, or a hand in the file, has left what nobody can read. The app
// opens all the same, and the command on the server sets it right.
func TestSection_whatNobodyCanReadShutsNobodyOut(t *testing.T) {
	h := newHome(t)
	if _, err := h.section.AddProxy(t.Context(), "172.20.0.5"); err != nil {
		t.Fatal(err)
	}
	h.write("$.trusted_proxies", "many")
	if err := h.section.Apply(t.Context()); err != nil {
		t.Errorf("the ports say %v, want that they go on", err)
	}
	if err := h.section.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if body := h.stored(); strings.Contains(body, "many") {
		t.Errorf("after the command the file has %s", body)
	}
}
