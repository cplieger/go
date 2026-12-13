package httpserver_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v3"
)

// libraryGoroutines counts the goroutines running this package's code.
func libraryGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	count := 0
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(g, "github.com/cplieger/go/httpserver/v3.") {
			count++
		}
	}
	return count
}

// wantNoLibraryGoroutine waits until no more of this package's goroutines run
// than before.
func wantNoLibraryGoroutine(t *testing.T, before int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for libraryGoroutines() > before {
		if time.Now().After(deadline) {
			t.Errorf("%d library goroutines still run, %d before the start", libraryGoroutines(), before)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// wantReleased waits until each address can be bound again.
func wantReleased(t *testing.T, addrs ...string) {
	t.Helper()
	for _, a := range addrs {
		deadline := time.Now().Add(5 * time.Second)
		for {
			ln, err := net.Listen("tcp", a)
			if err == nil {
				_ = ln.Close()
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("%s is still bound: %v", a, err)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// heldAddr is a loopback address a listener holds until the test ends.
func heldAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String()
}

// testSettings are an app's settings on three free loopback ports, its key
// files in a temporary directory.
func testSettings(t *testing.T) appSettings {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("OpenCerts needs a private directory, which filesafe refuses on Windows")
	}
	dir := t.TempDir()
	return appSettings{
		Routes: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, "hello")
		}),
		Logger:      discardLogger(),
		HTTPSAddr:   freeAddr(t),
		PlainAddr:   freeAddr(t),
		OpsAddr:     freeAddr(t),
		CertDir:     filepath.Join(dir, "keys"),
		TrustBundle: filepath.Join(dir, "bundle.pem"),
		FixedName:   "app.internal",
		HSTSMaxAge:  gateYear,
	}
}

func TestStartFailsAtEachStepAndLeavesNothing(t *testing.T) {
	for _, tc := range []struct {
		edit  func(*testing.T, *appSettings)
		name  string
		bound func(appSettings) []string
	}{
		{name: "step 2, two settings on one address", edit: func(_ *testing.T, s *appSettings) { s.PlainAddr = s.HTTPSAddr }},
		{name: "step 3, a fixed name OpenCerts refuses", edit: func(_ *testing.T, s *appSettings) { s.FixedName = "not a name" }},
		{
			name: "step 4, an ops address another socket holds", edit: func(t *testing.T, s *appSettings) { s.OpsAddr = heldAddr(t) },
			bound: func(s appSettings) []string { return []string{s.HTTPSAddr, s.PlainAddr} },
		},
		{
			name: "step 5, an HSTS policy the gates refuse", edit: func(_ *testing.T, s *appSettings) { s.HSTSMaxAge = time.Hour },
			bound: func(s appSettings) []string { return []string{s.HTTPSAddr, s.PlainAddr, s.OpsAddr} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testSettings(t)
			tc.edit(t, &s)
			before := libraryGoroutines()
			app, err := startApp(context.Background(), s)
			if err == nil {
				t.Fatalf("startApp started: %+v", app)
			}
			wantNoLibraryGoroutine(t, before)
			if tc.bound != nil {
				wantReleased(t, tc.bound(s)...)
			}
		})
	}
}

// running is a started app being served until the test's cleanup.
type running struct {
	*startedApp
	pool     *x509.CertPool
	settings appSettings
}

func runApp(t *testing.T, s appSettings) *running {
	t.Helper()
	before := libraryGoroutines()
	// The start's context never ends, so only the cleanup after RunWithOps
	// can stop the store's and the set's goroutines.
	app, err := startApp(context.Background(), s)
	if err != nil {
		t.Fatalf("startApp: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.serve(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
		wantNoLibraryGoroutine(t, before)
		wantReleased(t, s.HTTPSAddr, s.PlainAddr, s.OpsAddr)
	})
	b, err := os.ReadFile(s.TrustBundle)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		t.Fatal("the bundle holds no certificate")
	}
	return &running{startedApp: app, pool: pool, settings: s}
}

// send sends method to url with Host and the header fields, never following
// a redirect, trusting the app's root.
func (r *running) send(t *testing.T, method, url, host string, fields ...string) *gateAnswer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	for i := 0; i+1 < len(fields); i += 2 {
		req.Header.Add(fields[i], fields[i+1])
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: r.pool, ServerName: "localhost", MinVersion: tls.VersionTLS12}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return readAnswer(t, resp)
}

func (r *running) https(path string) string { return "https://" + r.settings.HTTPSAddr + path }
func (r *running) plain(path string) string { return "http://" + r.settings.PlainAddr + path }

// handshake reports whether a TLS client naming serverName verifies the
// serving certificate against the app's root.
func (r *running) handshake(t *testing.T, serverName string) error {
	t.Helper()
	conn, err := tls.Dial("tcp", r.settings.HTTPSAddr, &tls.Config{RootCAs: r.pool, ServerName: serverName, MinVersion: tls.VersionTLS12})
	if err == nil {
		_ = conn.Close()
	}
	return err
}

func TestTwoProductPortsAndOpsUnderOneRun(t *testing.T) {
	s := testSettings(t)
	s.PublicURLs = []string{"https://app.example"}
	app := runApp(t, s)
	if resp := app.send(t, http.MethodGet, app.https("/hello"), "app.example"); resp.StatusCode != http.StatusOK || string(resp.Body) != "hello" {
		t.Errorf("HTTPS port: status %d body %q, want 200 hello", resp.StatusCode, resp.Body)
	}
	want := "https://app.example:" + strconv.Itoa(app.HTTPSPort) + "/hello?a=1"
	if resp := app.send(t, http.MethodGet, app.plain("/hello?a=1"), "app.example"); resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != want {
		t.Errorf("HTTP port: status %d Location %q, want 308 to %q", resp.StatusCode, resp.Header.Get("Location"), want)
	}
	if resp := app.send(t, http.MethodGet, "http://"+s.OpsAddr+"/healthz", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("ops: status %d, want 200", resp.StatusCode)
	}
}

// One Save moves every reader of the authority list at once: the serving
// certificate's names, the Host check, the redirect target, the cross-origin
// origins and the serving fingerprint.
func TestOneSaveMovesEveryReader(t *testing.T) {
	s := testSettings(t)
	s.PublicURLs = []string{"https://app.example"}
	app := runApp(t, s)
	write := func() int {
		return app.send(t, http.MethodPost, app.https("/hello"), "app.example", "Cookie", "sid=1", "Origin", "https://alias.example").StatusCode
	}
	if app.handshake(t, "alias.example") == nil {
		t.Error("the serving certificate names the alias before the Save")
	}
	if got := app.send(t, http.MethodGet, app.https("/"), "alias.example").StatusCode; got != http.StatusForbidden {
		t.Errorf("HTTPS Host alias.example before the Save: %d, want 403", got)
	}
	if got := write(); got != http.StatusForbidden {
		t.Errorf("a write from the alias's origin before the Save: %d, want 403", got)
	}
	served := app.Certs.ServingFingerprint()

	a, _ := httpserver.NewAuthorities(s.PublicURLs, []string{"https://alias.example"})
	if err := app.Certs.Save(a, func() error { return nil }); err != nil {
		t.Fatalf("Save: %v", err)
	}

	if err := app.handshake(t, "alias.example"); err != nil {
		t.Errorf("a fresh handshake naming the alias: %v", err)
	}
	if got := app.send(t, http.MethodGet, app.https("/"), "alias.example").StatusCode; got != http.StatusOK {
		t.Errorf("HTTPS Host alias.example: %d, want 200", got)
	}
	want := "https://alias.example:" + strconv.Itoa(app.HTTPSPort) + "/"
	if resp := app.send(t, http.MethodGet, app.plain("/"), "alias.example"); resp.Header.Get("Location") != want {
		t.Errorf("HTTP Host alias.example: status %d Location %q, want 308 to %q", resp.StatusCode, resp.Header.Get("Location"), want)
	}
	if got := write(); got != http.StatusOK {
		t.Errorf("a write from the alias's origin: %d, want 200", got)
	}
	if app.Certs.ServingFingerprint() == served || app.Certs.ServingFingerprint() == [sha256.Size]byte{} {
		t.Error("ServingFingerprint did not change with the Save")
	}
}

// A trusted entry naming a range, one naming the default gateway and a host
// list with nothing valid in it never stop a start: both ports serve, and
// the refusals are there for the app's conditions.
func TestStartServesWithEveryRefusedSetting(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the default gateway is read only on Linux")
	}
	gws, err := httpserver.ReadDefaultGateways()
	if err != nil || len(gws) == 0 {
		t.Skipf("no default gateway to name: %v %v", gws, err)
	}
	s := testSettings(t)
	s.TrustedProxies = []string{"10.0.0.0/8", gws[0].String()}
	s.PublicURLs = []string{"http://app.example", "not a url"}
	app := runApp(t, s)
	if !slices.Equal(app.ProxyRefused, []int{0, 1}) || !slices.Equal(app.Trusted.Refused().Positions, []int{0, 1}) {
		t.Errorf("trusted refusals %v, live %v; want [0 1]", app.ProxyRefused, app.Trusted.Refused().Positions)
	}
	if !slices.Equal(app.HostsRefused.PublicURLs, []int{0, 1}) || app.HostsRefused.Since.IsZero() {
		t.Errorf("host refusals %+v, want public URLs [0 1] with an instant", app.HostsRefused)
	}
	if len(app.Trusted.Live()) != 0 {
		t.Errorf("Live() = %v, want no proxy trusted", app.Trusted.Live())
	}
	if got := app.send(t, http.MethodGet, app.https("/"), "").StatusCode; got != http.StatusOK {
		t.Errorf("HTTPS port: %d, want 200", got)
	}
	if got := app.send(t, http.MethodGet, app.plain("/"), "").StatusCode; got != http.StatusPermanentRedirect {
		t.Errorf("HTTP port: %d, want 308", got)
	}
}

// With no proxy and no host list, the HTTPS port answers its own address from
// the first start, under a root the start created and published.
func TestTheHTTPSPortAnswersFromTheFirstStart(t *testing.T) {
	s := testSettings(t)
	if _, err := os.Stat(s.CertDir); err == nil {
		t.Fatal("the key directory exists before the first start")
	}
	app := runApp(t, s)
	for _, host := range []string{"", "localhost"} {
		if resp := app.send(t, http.MethodGet, app.https("/setup"), host); resp.StatusCode != http.StatusOK || resp.Header.Get("Strict-Transport-Security") == "" {
			t.Errorf("Host %q: status %d HSTS %q, want 200 with HSTS", host, resp.StatusCode, resp.Header.Get("Strict-Transport-Security"))
		}
	}
	if err := app.handshake(t, "app.internal"); err != nil {
		t.Errorf("a handshake naming the fixed name: %v", err)
	}
}
