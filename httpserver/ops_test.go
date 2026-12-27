package httpserver_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

func opsText(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	})
}

func opsConfig(addr string) httpserver.OpsConfig {
	return httpserver.OpsConfig{
		Setting: "OPS_LISTEN_ADDR",
		Addr:    addr,
		Metrics: opsText("metrics page"),
		Healthz: opsText("healthy"),
		Readyz:  opsText("ready"),
		Logger:  discardLogger(),
	}
}

// runOps starts RunWithOps and answers a stop that cancels it and returns its
// error, failing the test when it does not return within 10 s.
func runOps(t *testing.T, ops *httpserver.Ops, served ...httpserver.Served) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)
	go func() { done <- httpserver.RunWithOps(ctx, ops, served...) }()
	var (
		stopped atomic.Bool
		err     error
	)
	stop = func() error {
		if stopped.CompareAndSwap(false, true) {
			cancel()
			select {
			case err = <-done:
			case <-time.After(10 * time.Second):
				t.Error("RunWithOps did not return within 10s of its context ending")
			}
		}
		return err
	}
	t.Cleanup(func() { _ = stop() })
	return stop
}

// opsDo sends one request to addr with Host host ("" keeps the address) and
// answers the response as a recorder, body read.
func opsDo(t *testing.T, method, addr, path, host string) *httptest.ResponseRecorder {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://"+addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	rec := httptest.NewRecorder()
	maps.Copy(rec.Header(), resp.Header)
	rec.Code = resp.StatusCode
	_, _ = io.Copy(rec.Body, resp.Body)
	return rec
}

func listenOps(t *testing.T, c httpserver.OpsConfig) *httpserver.Ops {
	t.Helper()
	o, err := httpserver.ListenOps(t.Context(), c)
	if err != nil {
		t.Fatalf("ListenOps: %v", err)
	}
	if o.Addr() == nil {
		t.Fatal("ListenOps bound nothing")
	}
	return o
}

// refusesTheBoundAddress fails when text carries the listener's address, the
// host out of it or the port out of it. Setting is an operator's own name for
// that address, its value can hold a credential and the port can itself be that
// credential, so no message and no log line of the ops listener's names either.
func refusesTheBoundAddress(t *testing.T, what, text, addr string) {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", addr, err)
	}
	needles := []string{addr, port}
	if host != "" {
		needles = append(needles, host)
	}
	for _, v := range needles {
		if strings.Contains(text, v) {
			t.Errorf("%s %q carries %q", what, text, v)
		}
	}
}

// warnsWith fails when r carries an attribute key outside want, so no later
// attribute can put an operator value in a line this package warns.
func warnsWith(t *testing.T, what string, r slog.Record, want ...string) {
	t.Helper()
	for k := range attrsOf(r) {
		if !slices.Contains(want, k) {
			t.Errorf("%s carries attribute %q, want only %v", what, k, want)
		}
	}
}

// rendersWithout fails when either standard handler's output of r carries v.
// The handlers are what a consumer actually installs, and both render an
// attribute's error value through its own code: the text handler with %+v
// (log/slog/text_handler.go:126) and the JSON one with Error()
// (log/slog/json_handler.go:128-134), after resolving a LogValuer
// (log/slog/handler.go:475-476).
func rendersWithout(t *testing.T, r slog.Record, v string) {
	t.Helper()
	for name, newHandler := range map[string]func(io.Writer) slog.Handler{
		"text": func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) },
		"json": func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) },
	} {
		var buf bytes.Buffer
		if err := newHandler(&buf).Handle(context.Background(), r); err != nil {
			t.Fatalf("the %s handler: %v", name, err)
		}
		if strings.Contains(buf.String(), v) {
			t.Errorf("the %s handler wrote %q, which carries %q", name, buf.String(), v)
		}
	}
}

// recordText renders a record's message with every attribute, so one assertion
// reads the whole line a handler would write.
func recordText(r slog.Record) string {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		_, _ = fmt.Fprintf(&b, " %s=%v", a.Key, a.Value)
		return true
	})
	return b.String()
}

func product(t *testing.T, h http.Handler) (httpserver.Served, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return httpserver.Served{Server: httpserver.New(h), Listener: ln}, ln.Addr().String()
}

func TestListenOpsBlankAddrOpensNothing(t *testing.T) {
	for name, addr := range map[string]string{
		"empty":                     "",
		"spaces":                    " \t",
		"invisible runes and space": "\u200b \ufeff",
	} {
		t.Run(name, func(t *testing.T) {
			o, err := httpserver.ListenOps(t.Context(), opsConfig(addr))
			if err != nil {
				t.Fatalf("ListenOps(Addr %q): %v", addr, err)
			}
			if a := o.Addr(); a != nil {
				t.Fatalf("Addr = %v, want nil with the listener off", a)
			}
			done := make(chan error, 1)
			go func() { done <- httpserver.RunWithOps(t.Context(), o) }()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("RunWithOps = %v, want nil", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("RunWithOps with nothing to serve did not return at once")
			}
		})
	}
}

func TestRunWithOpsOffServesProductAlone(t *testing.T) {
	o, err := httpserver.ListenOps(t.Context(), opsConfig(""))
	if err != nil {
		t.Fatal(err)
	}
	s, addr := product(t, opsText("product"))
	stop := runOps(t, o, s)
	if rec := opsDo(t, http.MethodGet, addr, "/", ""); rec.Code != http.StatusOK || rec.Body.String() != "product" {
		t.Errorf("product answered %d %q, want 200 product", rec.Code, rec.Body.String())
	}
	if err := stop(); err != nil {
		t.Errorf("RunWithOps = %v, want nil", err)
	}
}

func TestListenOpsRefusesNilHandler(t *testing.T) {
	for name, mutate := range map[string]func(*httpserver.OpsConfig){
		"nil Metrics":               func(c *httpserver.OpsConfig) { c.Metrics = nil },
		"nil Healthz":               func(c *httpserver.OpsConfig) { c.Healthz = nil },
		"nil Metrics, listener off": func(c *httpserver.OpsConfig) { c.Metrics, c.Addr = nil, "" },
		"nil Healthz, listener off": func(c *httpserver.OpsConfig) { c.Healthz, c.Addr = nil, "" },
		"nil Readyz":                func(c *httpserver.OpsConfig) { c.Readyz = nil },
		"nil Readyz, listener off":  func(c *httpserver.OpsConfig) { c.Readyz, c.Addr = nil, "" },
	} {
		t.Run(name, func(t *testing.T) {
			c := opsConfig("127.0.0.1:0")
			mutate(&c)
			o, err := httpserver.ListenOps(t.Context(), c)
			if err == nil {
				t.Fatalf("ListenOps = %v, nil; want an error", o)
			}
			if o != nil {
				t.Errorf("ListenOps answered %v beside its error, want nil", o)
			}
		})
	}
}

func TestListenOpsDropsABadHostsEntry(t *testing.T) {
	const bad = "http://user:pw@scraper.example/metrics"
	for name, tc := range map[string]struct {
		setting, label string
	}{
		"HostsSetting names it":            {setting: "ALLOWED_HOSTS", label: "ALLOWED_HOSTS"},
		"blank names OpsConfig.Hosts":      {label: "OpsConfig.Hosts"},
		"whitespace names OpsConfig.Hosts": {setting: " \t", label: "OpsConfig.Hosts"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := &captureHandler{}
			c := opsConfig("127.0.0.1:0")
			c.Logger = slog.New(logs)
			c.HostsSetting = tc.setting
			c.Hosts = []string{bad, "ops.example", "", "bad/entry"}
			o := listenOps(t, c)
			var warns []slog.Record
			for _, r := range logs.snapshot() {
				if r.Level == slog.LevelWarn {
					warns = append(warns, r)
				}
			}
			if len(warns) != 1 {
				t.Fatalf("ListenOps logged %d WARN lines at start, want one naming the dropped entries", len(warns))
			}
			a := attrsOf(warns[0])
			if a["setting"] != tc.label || fmt.Sprint(a["positions"]) != "[1 4]" {
				t.Errorf("WARN attrs = %v, want setting %q and positions [1 4], counting from 1", a, tc.label)
			}
			text := warns[0].Message + fmt.Sprint(a)
			for _, part := range []string{bad, "user:pw", "scraper.example", "bad/entry"} {
				if strings.Contains(text, part) {
					t.Errorf("WARN %q carries the dropped entry's text %q", text, part)
				}
			}
			runOps(t, o)
			if rec := opsDo(t, http.MethodGet, o.Addr().String(), "/metrics", "ops.example"); rec.Code != http.StatusOK {
				t.Errorf("listed Host: status = %d, want 200", rec.Code)
			}
			for _, host := range []string{"rebind.example", "scraper.example"} {
				if rec := opsDo(t, http.MethodGet, o.Addr().String(), "/metrics", host); rec.Code != http.StatusForbidden {
					t.Errorf("Host %q: status = %d, want 403 from the still-active check", host, rec.Code)
				}
			}
		})
	}
}

func TestListenOpsBindsBeforeReturn(t *testing.T) {
	o := listenOps(t, opsConfig("127.0.0.1:0"))
	tcp, ok := o.Addr().(*net.TCPAddr)
	if !ok || tcp.Port == 0 {
		t.Fatalf("Addr = %v, want the kernel's port", o.Addr())
	}
	conn, err := net.Dial("tcp", o.Addr().String())
	if err != nil {
		t.Fatalf("dial before RunWithOps: %v", err)
	}
	_ = conn.Close()
	runOps(t, o)
}

func TestListenOpsTimeouts(t *testing.T) {
	o := listenOps(t, opsConfig("127.0.0.1:0"))
	srv := httpserver.OpsServer(o)
	if srv.ReadTimeout != 10*time.Second || srv.WriteTimeout != 30*time.Second {
		t.Errorf("ReadTimeout, WriteTimeout = %v, %v; want 10s, 30s", srv.ReadTimeout, srv.WriteTimeout)
	}
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want New's 10s", srv.ReadHeaderTimeout)
	}
	runOps(t, o)
}

func TestListenOpsRoutesAndHostCheck(t *testing.T) {
	c := opsConfig("127.0.0.1:0")
	c.Hosts = []string{"ops.example"}
	o := listenOps(t, c)
	stop := runOps(t, o)
	addr := o.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	for name, tc := range map[string]struct {
		method, path, host string
		status             int
		body               string
		code               errcode.Code
		allow              string
	}{
		"healthz":                   {method: http.MethodGet, path: "/healthz", status: 200, body: "healthy"},
		"metrics":                   {method: http.MethodGet, path: "/metrics", status: 200, body: "metrics page"},
		"readyz":                    {method: http.MethodGet, path: "/readyz", status: 200, body: "ready"},
		"healthz by HEAD":           {method: http.MethodHead, path: "/healthz", status: 200},
		"readyz by HEAD":            {method: http.MethodHead, path: "/readyz", status: 200},
		"metrics by HEAD":           {method: http.MethodHead, path: "/metrics", status: 200},
		"a configured host":         {method: http.MethodGet, path: "/metrics", host: "ops.example:" + port, status: 200, body: "metrics page"},
		"an IP address":             {method: http.MethodGet, path: "/metrics", host: "198.51.100.7", status: 200, body: "metrics page"},
		"a name without a dot":      {method: http.MethodGet, path: "/metrics", host: "exporter:" + port, status: 200, body: "metrics page"},
		"localhost from loopback":   {method: http.MethodGet, path: "/healthz", host: "localhost:" + port, status: 200, body: "healthy"},
		"::1 from loopback":         {method: http.MethodGet, path: "/healthz", host: "[::1]:" + port, status: 200, body: "healthy"},
		"a foreign host":            {method: http.MethodGet, path: "/healthz", host: "rebind.example", status: 403, code: "host_not_allowed"},
		"a foreign host on metrics": {method: http.MethodGet, path: "/metrics", host: "rebind.example:" + port, status: 403, code: "host_not_allowed"},
		"root":                      {method: http.MethodGet, path: "/", status: 404, code: "not_found"},
		"another path":              {method: http.MethodGet, path: "/api/things", status: 404, code: "not_found"},
		"a trailing slash":          {method: http.MethodGet, path: "/healthz/", status: 404, code: "not_found"},
		"POST on metrics":           {method: http.MethodPost, path: "/metrics", status: 405, code: "method_not_allowed", allow: "GET, HEAD"},
		"DELETE on healthz":         {method: http.MethodDelete, path: "/healthz", status: 405, code: "method_not_allowed", allow: "GET, HEAD"},
		"PUT on readyz":             {method: http.MethodPut, path: "/readyz", status: 405, code: "method_not_allowed", allow: "GET, HEAD"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := opsDo(t, tc.method, addr, tc.path, tc.host)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.status, rec.Body.String())
			}
			if tc.code == "" {
				if rec.Body.String() != tc.body {
					t.Errorf("body = %q, want %q", rec.Body.String(), tc.body)
				}
				return
			}
			if env := strictEnvelope(t, rec); env.Code != tc.code {
				t.Errorf("code = %q, want %q", env.Code, tc.code)
			}
			if got := rec.Header().Get("Allow"); got != tc.allow {
				t.Errorf("Allow = %q, want %q", got, tc.allow)
			}
		})
	}
	if err := stop(); err != nil {
		t.Errorf("RunWithOps = %v, want nil", err)
	}
}

func TestListenOpsUsesErrors(t *testing.T) {
	c := opsConfig("127.0.0.1:0")
	c.Hosts = []string{"ops.example"}
	var codes []errcode.Code
	c.Errors = func(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
		codes = append(codes, code)
		httpserver.WriteError(w, r, status, code, msg)
	}
	o := listenOps(t, c)
	stop := runOps(t, o)
	addr := o.Addr().String()
	opsDo(t, http.MethodGet, addr, "/nope", "")
	opsDo(t, http.MethodPost, addr, "/healthz", "")
	opsDo(t, http.MethodGet, addr, "/healthz", "rebind.example")
	_ = stop()
	want := []errcode.Code{"not_found", "method_not_allowed", "host_not_allowed"}
	if strings.Join(asStrings(codes), ",") != strings.Join(asStrings(want), ",") {
		t.Errorf("Errors saw %v, want %v", codes, want)
	}
}

func asStrings(codes []errcode.Code) []string {
	out := make([]string, len(codes))
	for i, c := range codes {
		out[i] = string(c)
	}
	return out
}

func TestListenOpsRecoversPanic(t *testing.T) {
	c := opsConfig("127.0.0.1:0")
	c.Healthz = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("probe exploded") })
	o := listenOps(t, c)
	runOps(t, o)
	rec := opsDo(t, http.MethodGet, o.Addr().String(), "/healthz", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if env := strictEnvelope(t, rec); env.Code != "internal_error" {
		t.Errorf("code = %q, want internal_error", env.Code)
	}
}

func TestListenOpsProbeLogLevel(t *testing.T) {
	h := &captureHandler{}
	c := opsConfig("127.0.0.1:0")
	c.Logger = slog.New(h)
	o := listenOps(t, c)
	stop := runOps(t, o)
	addr := o.Addr().String()
	for _, p := range []string{"/healthz", "/readyz", "/metrics", "/nope"} {
		opsDo(t, http.MethodGet, addr, p, "")
	}
	_ = stop()
	levels := map[string]slog.Level{}
	for _, r := range h.snapshot() {
		if r.Message != "http" {
			continue
		}
		if p, ok := attrsOf(r)["path"].(string); ok {
			levels[p] = r.Level
		}
	}
	for path, want := range map[string]slog.Level{"/healthz": slog.LevelDebug, "/readyz": slog.LevelDebug, "/metrics": slog.LevelDebug, "/nope": slog.LevelInfo} {
		got, ok := levels[path]
		if !ok {
			t.Errorf("no access line for %s on the ops logger", path)
			continue
		}
		if got != want {
			t.Errorf("%s logged at %v, want %v", path, got, want)
		}
	}
}

// With a nil Logger, the ops access lines go to slog.Default as it is when
// each request ends, not when ListenOps ran.
func TestListenOpsNilLoggerFollowsALaterDefault(t *testing.T) {
	c := opsConfig("127.0.0.1:0")
	c.Logger = nil
	o := listenOps(t, c)
	h := &captureHandler{}
	swapDefaultLogger(t, slog.New(h))
	stop := runOps(t, o)
	opsDo(t, http.MethodGet, o.Addr().String(), "/nope", "")
	_ = stop()
	var lines int
	for _, r := range h.snapshot() {
		if r.Message == "http" && r.Level == slog.LevelInfo && attrsOf(r)["path"] == "/nope" {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("Info access lines for /nope on the later slog.Default = %d, want 1", lines)
	}
}

func TestListenOpsRetriesAddrInUse(t *testing.T) {
	addr, release := holdPort(t)
	start := time.Now()
	time.AfterFunc(600*time.Millisecond, release)
	o, err := httpserver.ListenOps(t.Context(), opsConfig(addr))
	if err != nil {
		t.Fatalf("ListenOps = %v, want a bind once the port is free", err)
	}
	if took := time.Since(start); took < 600*time.Millisecond {
		t.Errorf("bound after %v, before the port was free", took)
	}
	if o.Addr().String() != addr {
		t.Errorf("Addr = %v, want %s", o.Addr(), addr)
	}
	runOps(t, o)
}

func TestListenOpsErrorNamesSetting(t *testing.T) {
	httpserver.SetListenRetry(t, 10*time.Millisecond, 200*time.Millisecond)
	addr, _ := holdPort(t)
	_, err := httpserver.ListenOps(t.Context(), opsConfig(addr))
	if err == nil {
		t.Fatal("ListenOps bound a port another socket holds")
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("error %v does not wrap EADDRINUSE", err)
	}
	if want := "httpserver: cannot listen on OPS_LISTEN_ADDR: port already in use"; err.Error() != want {
		t.Errorf("error %q, want %q", err, want)
	}
	if strings.Contains(err.Error(), addr) {
		t.Errorf("error %q carries the address", err)
	}
}

func TestListenOpsCancelledDuringRetry(t *testing.T) {
	addr, _ := holdPort(t)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err := httpserver.ListenOps(ctx, opsConfig(addr))
	if err == nil {
		t.Fatal("ListenOps bound a port another socket holds")
	}
	if !httpserver.CausedByCancellation(ctx, err) {
		t.Errorf("error %v does not read as the context's cancellation", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("returned %v after the cancel, want at the next retry", took)
	}
}

func TestListenOpsReleasedWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	o, err := httpserver.ListenOps(ctx, opsConfig("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	s, productAddr := product(t, opsText("product"))
	opsAddr := o.Addr().String()
	cancel()
	err = httpserver.RunWithOps(t.Context(), o, s)
	if err == nil || !httpserver.CausedByCancellation(ctx, err) {
		t.Fatalf("RunWithOps = %v, want the ListenOps context's cancellation", err)
	}
	if !strings.Contains(err.Error(), "OPS_LISTEN_ADDR closed before serving") {
		t.Errorf("error %q does not name the setting whose listener closed before serving", err)
	}
	refusesTheBoundAddress(t, "the closed-before-serving error", err.Error(), opsAddr)
	for _, a := range []string{o.Addr().String(), productAddr} {
		if conn, err := net.DialTimeout("tcp", a, time.Second); err == nil {
			_ = conn.Close()
			t.Errorf("%s still accepts connections", a)
		}
	}
}

// TestRunWithOpsOneSignalContextStopsCleanly pins the window every app that
// passes one signal context to both calls has: the stop lands after ListenOps
// returned and before RunWithOps claims the listener. A requested stop is a
// clean stop, so RunWithOps answers nil and the listener's own reason is warned
// rather than lost.
func TestRunWithOpsOneSignalContextStopsCleanly(t *testing.T) {
	h := &captureHandler{}
	c := opsConfig("127.0.0.1:0")
	c.Logger = slog.New(h)
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	o, err := httpserver.ListenOps(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	s, productAddr := product(t, opsText("product"))
	opsAddr := o.Addr().String()
	cancel()
	if err := httpserver.RunWithOps(ctx, o, s); err != nil {
		t.Errorf("RunWithOps = %v, want nil for the stop that ended its own context too", err)
	}
	var warned bool
	for _, r := range h.snapshot() {
		if r.Level == slog.LevelWarn && attrsOf(r)["setting"] == "OPS_LISTEN_ADDR" && attrsOf(r)["reason"] == "its context was cancelled" {
			warned = true
			refusesTheBoundAddress(t, "the clean-stop WARN", recordText(r), opsAddr)
			warnsWith(t, "the clean-stop WARN", r, "setting", "reason")
		}
	}
	if !warned {
		t.Error("no WARN naming OPS_LISTEN_ADDR and the reason its listener closed before serving")
	}
	for _, a := range []string{opsAddr, productAddr} {
		if conn, err := net.DialTimeout("tcp", a, time.Second); err == nil {
			_ = conn.Close()
			t.Errorf("%s still accepts connections", a)
		}
	}
}

// TestRunWithOpsPreServeStopReadsWithTheListenContext pins which context
// CausedByCancellation must be given for a stop between ListenOps and serving:
// only the ListenOps context, and only while the run context is live.
func TestRunWithOpsPreServeStopReadsWithTheListenContext(t *testing.T) {
	cause := errors.New("operator stop")
	for _, tc := range []struct {
		name                          string
		sharedCtx                     bool
		wantErr                       bool
		wantByRunCtx, wantByListenCtx bool
	}{
		{name: "one context for both calls", sharedCtx: true},
		{name: "only the ListenOps context ended", wantErr: true, wantByListenCtx: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listenCtx, cancel := context.WithCancelCause(context.WithoutCancel(t.Context()))
			t.Cleanup(func() { cancel(nil) })
			runCtx := context.WithoutCancel(t.Context())
			if tc.sharedCtx {
				runCtx = listenCtx
			}
			o, err := httpserver.ListenOps(listenCtx, opsConfig("127.0.0.1:0"))
			if err != nil {
				t.Fatal(err)
			}
			cancel(cause)
			err = httpserver.RunWithOps(runCtx, o)
			if (err != nil) != tc.wantErr {
				t.Errorf("RunWithOps = %v, want an error: %v", err, tc.wantErr)
			}
			if got := httpserver.CausedByCancellation(runCtx, err); got != tc.wantByRunCtx {
				t.Errorf("CausedByCancellation(the RunWithOps context, %v) = %v, want %v", err, got, tc.wantByRunCtx)
			}
			if got := httpserver.CausedByCancellation(listenCtx, err); got != tc.wantByListenCtx {
				t.Errorf("CausedByCancellation(the ListenOps context, %v) = %v, want %v", err, got, tc.wantByListenCtx)
			}
			if errors.Is(err, context.Canceled) {
				t.Errorf("errors.Is(%v, context.Canceled) = true, want false under a cause of the caller's own", err)
			}
		})
	}
}

func TestRunWithOpsServesHealthzThroughDrain(t *testing.T) {
	o := listenOps(t, opsConfig("127.0.0.1:0"))
	opsAddr := o.Addr().String()
	var during, after atomic.Int32
	s, _ := product(t, opsText("product"))
	probe := func(into *atomic.Int32) func(context.Context) {
		return func(context.Context) {
			if rec := opsDo(t, http.MethodGet, opsAddr, "/healthz", ""); rec.Body.String() == "healthy" {
				into.Store(int32(rec.Code))
			}
		}
	}
	s.Options = []httpserver.RunOption{httpserver.WithPreDrain(probe(&during)), httpserver.WithTeardown(probe(&after))}
	stop := runOps(t, o, s)
	if err := stop(); err != nil {
		t.Fatalf("RunWithOps = %v, want nil", err)
	}
	if during.Load() != http.StatusOK {
		t.Error("/healthz did not answer 200 during the product listener's pre-drain")
	}
	if after.Load() != http.StatusOK {
		t.Error("/healthz did not answer 200 after the product listener's drain")
	}
	if conn, err := net.DialTimeout("tcp", opsAddr, time.Second); err == nil {
		_ = conn.Close()
		t.Error("the ops listener still accepts connections after RunWithOps returned")
	}
}

func TestRunWithOpsPassesRunOptions(t *testing.T) {
	o := listenOps(t, opsConfig("127.0.0.1:0"))
	s, _ := product(t, opsText("product"))
	var exited atomic.Bool
	s.Options = []httpserver.RunOption{httpserver.WithServeExit(func(context.Context) { exited.Store(true) })}
	done := make(chan error, 1)
	go func() { done <- httpserver.RunWithOps(context.WithoutCancel(t.Context()), o, s) }()
	if rec := opsDo(t, http.MethodGet, o.Addr().String(), "/healthz", ""); rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d before the failure", rec.Code)
	}
	_ = s.Listener.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RunWithOps did not return after the product listener failed")
	}
	if !exited.Load() {
		t.Error("the product's WithServeExit did not run when its listener failed")
	}
}

func TestRunWithOpsProductFailureReturns(t *testing.T) {
	o := listenOps(t, opsConfig("127.0.0.1:0"))
	s, _ := product(t, opsText("product"))
	done := make(chan error, 1)
	go func() { done <- httpserver.RunWithOps(context.WithoutCancel(t.Context()), o, s) }()
	if rec := opsDo(t, http.MethodGet, o.Addr().String(), "/healthz", ""); rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d before the failure", rec.Code)
	}
	_ = s.Listener.Close()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("RunWithOps = %v, want the product's serve error", err)
		}
		if want := "httpserver: the listener of Served 0 could not accept a connection: its listener was closed"; err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("RunWithOps = %v, want it to start with %q", err, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunWithOps did not return after the product listener failed")
	}
	if conn, err := net.DialTimeout("tcp", o.Addr().String(), time.Second); err == nil {
		_ = conn.Close()
		t.Error("the ops listener outlived RunWithOps")
	}
}

func TestRunWithOpsOpsFailureStopsProduct(t *testing.T) {
	o := listenOps(t, opsConfig("127.0.0.1:0"))
	s, productAddr := product(t, opsText("product"))
	var drained atomic.Bool
	s.Options = []httpserver.RunOption{httpserver.WithPreDrain(func(context.Context) { drained.Store(true) })}
	done := make(chan error, 1)
	go func() { done <- httpserver.RunWithOps(context.WithoutCancel(t.Context()), o, s) }()
	opsAddr := o.Addr().String()
	if rec := opsDo(t, http.MethodGet, productAddr, "/", ""); rec.Code != http.StatusOK {
		t.Fatalf("product = %d before the failure", rec.Code)
	}
	_ = httpserver.OpsListener(o).Close()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("RunWithOps = %v, want the ops serve error wrapping net.ErrClosed", err)
		}
		if want := "httpserver: OPS_LISTEN_ADDR stopped: its listener was closed"; !strings.Contains(err.Error(), want) {
			t.Errorf("RunWithOps = %q, want it to carry %q", err, want)
		}
		refusesTheBoundAddress(t, "the ops serve-stop error", err.Error(), opsAddr)
		refusesTheBoundAddress(t, "the ops serve-stop error under %+v", fmt.Sprintf("%+v", err), opsAddr)
	case <-time.After(10 * time.Second):
		t.Fatal("RunWithOps did not return after the ops listener failed")
	}
	if !drained.Load() {
		t.Error("the product listener was not drained after the ops failure")
	}
}

func TestRunWithOpsOpsGraceIsShortAndNotAnError(t *testing.T) {
	h := &captureHandler{}
	c := opsConfig("127.0.0.1:0")
	c.Logger = slog.New(h)
	started, unblock := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	c.Healthz = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-unblock
	})
	o := listenOps(t, c)
	stop := runOps(t, o)
	opsAddr := o.Addr().String()
	go func() {
		req, _ := http.NewRequestWithContext(context.WithoutCancel(t.Context()), http.MethodGet, "http://"+o.Addr().String()+"/healthz", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	start := time.Now()
	if err := stop(); err != nil {
		t.Errorf("RunWithOps = %v, want nil when the ops grace cuts a probe", err)
	}
	if took := time.Since(start); took < 900*time.Millisecond || took > 3*time.Second {
		t.Errorf("stopped after %v, want the ops listener's 1s grace", took)
	}
	var warned bool
	for _, r := range h.snapshot() {
		if r.Level == slog.LevelWarn && attrsOf(r)["setting"] == "OPS_LISTEN_ADDR" {
			warned = true
			refusesTheBoundAddress(t, "the grace-expiry WARN", recordText(r), opsAddr)
			warnsWith(t, "the grace-expiry WARN", r, "setting", "grace")
		}
	}
	if !warned {
		t.Error("no WARN naming OPS_LISTEN_ADDR for the request cut at the grace's end")
	}
}

// An ops accept failure whose drain outlives the ops grace keeps the failure's
// own reason, and warns about the probe the grace cut off.
func TestRunWithOpsOpsFailureWithExpiredDrainKeepsItsReason(t *testing.T) {
	h := &captureHandler{}
	c := opsConfig("127.0.0.1:0")
	c.Logger = slog.New(h)
	started, unblock := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	c.Healthz = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-unblock
	})
	o := listenOps(t, c)
	done := make(chan error, 1)
	go func() { done <- httpserver.RunWithOps(context.WithoutCancel(t.Context()), o) }()
	opsAddr := o.Addr().String()
	go func() {
		req, _ := http.NewRequestWithContext(context.WithoutCancel(t.Context()), http.MethodGet, "http://"+opsAddr+"/healthz", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	_ = httpserver.OpsListener(o).Close()
	select {
	case err := <-done:
		if want := "httpserver: OPS_LISTEN_ADDR stopped: its listener was closed"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("RunWithOps = %v, want it to carry %q", err, want)
		}
		if !errors.Is(err, net.ErrClosed) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("RunWithOps = %v, want the serve error and the expired drain reachable", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunWithOps did not return after the ops listener failed")
	}
	var warned bool
	for _, r := range h.snapshot() {
		if r.Level == slog.LevelWarn && attrsOf(r)["setting"] == "OPS_LISTEN_ADDR" {
			warned = true
			refusesTheBoundAddress(t, "the grace-expiry WARN", recordText(r), opsAddr)
			warnsWith(t, "the grace-expiry WARN", r, "setting", "grace")
		}
	}
	if !warned {
		t.Error("no WARN naming OPS_LISTEN_ADDR for the probe cut at the grace's end")
	}
}

// A probe still running when an ops failure's drain expires holds whatever the
// product's teardown is about to close, so its connection must be cut first.
func TestRunWithOpsOpsFailureCutsAStuckProbeBeforeProductTeardown(t *testing.T) {
	c := opsConfig("127.0.0.1:0")
	started, cut, unblock := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	c.Healthz = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
			close(cut)
		case <-unblock:
		}
	})
	o := listenOps(t, c)
	s, _ := product(t, opsText("product"))
	var cutFirst atomic.Bool
	s.Options = []httpserver.RunOption{httpserver.WithTeardown(func(ctx context.Context) {
		select {
		case <-cut:
			cutFirst.Store(true)
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	})}
	done := make(chan error, 1)
	go func() { done <- httpserver.RunWithOps(context.WithoutCancel(t.Context()), o, s) }()
	go func() {
		req, _ := http.NewRequestWithContext(context.WithoutCancel(t.Context()), http.MethodGet, "http://"+o.Addr().String()+"/healthz", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	_ = httpserver.OpsListener(o).Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RunWithOps did not return after the ops listener failed")
	}
	if !cutFirst.Load() {
		t.Error("the product's WithTeardown ran while a probe past the ops grace still held its connection")
	}
}

// countCloseListener counts the closes performed on it and releases the real
// socket on the first.
type countCloseListener struct {
	net.Listener
	closes atomic.Int32
}

func (l *countCloseListener) Close() error {
	l.closes.Add(1)
	return l.Listener.Close()
}

// TestRunWithOpsRefusesSecondRun pins what the duplicate call does with the
// listeners it was handed: it closes them, so passing the same Served twice
// closes what the first call is serving.
func TestRunWithOpsRefusesSecondRun(t *testing.T) {
	o := listenOps(t, opsConfig("127.0.0.1:0"))
	runOps(t, o)
	opsDo(t, http.MethodGet, o.Addr().String(), "/healthz", "")
	s, _ := product(t, opsText("product"))
	counted := &countCloseListener{Listener: s.Listener}
	s.Listener = counted
	err := httpserver.RunWithOps(t.Context(), o, s)
	if err == nil {
		t.Fatal("a second RunWithOps over one Ops answered nil")
	}
	if want := "httpserver: RunWithOps already served this Ops"; !strings.Contains(err.Error(), want) {
		t.Errorf("RunWithOps = %q, want it to carry %q", err, want)
	}
	if got := counted.closes.Load(); got != 1 {
		t.Errorf("Close calls on the Served listener = %d, want the duplicate call to close what it was given once", got)
	}
}

func TestRemovedMetricsListener(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	removed := map[string]bool{"ListenMetrics": true, "MetricsHandlers": true, "MetricsServer": true}
	fset := token.NewFileSet()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			for _, name := range declNames(d) {
				if removed[name] {
					t.Errorf("%s still declares %s", e.Name(), name)
				}
			}
		}
	}
}

// declNames answers the top-level names d declares.
func declNames(d ast.Decl) []string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return []string{d.Name.Name}
		}
	case *ast.GenDecl:
		var names []string
		for _, spec := range d.Specs {
			switch spec := spec.(type) {
			case *ast.TypeSpec:
				names = append(names, spec.Name.Name)
			case *ast.ValueSpec:
				for _, n := range spec.Names {
					names = append(names, n.Name)
				}
			}
		}
		return names
	}
	return nil
}

// An ops listener with no Hosts, nil or empty, answers what reaches it on a
// machine or a container network, an IP address or a name without a dot, and
// refuses every name with one, which is all a rebinding page can stand under.
func TestListenOpsEmptyHostsStillChecks(t *testing.T) {
	for name, hosts := range map[string][]string{"nil": nil, "empty": {}, "blank": {" "}} {
		t.Run(name, func(t *testing.T) {
			c := opsConfig("127.0.0.1:0")
			c.Hosts = hosts
			o := listenOps(t, c)
			stop := runOps(t, o)
			addr := o.Addr().String()
			_, port, _ := net.SplitHostPort(addr)
			for _, host := range []string{
				"localhost:" + port, "127.0.0.1", "192.0.2.10", "192.0.2.10:" + port, "[2001:db8::1]", "[2001:db8::1]:" + port,
				"[fe80::1%25eth0]:" + port, "exporter", "exporter:" + port, "my_app-1:" + port, "EXPORTER",
			} {
				wantOpsAnswer(t, addr, host, http.StatusOK)
			}
			for _, host := range []string{
				"rebind.example", "rebind.example:" + port, "rebind.example.", "exporter.monitoring.svc:" + port, "exporter.", "exporter.:" + port,
				"192.0.2.10.rebind.example", "0300.0.2.10", "3221225994", "exporter:99999", "2001:db8::1",
			} {
				wantOpsAnswer(t, addr, host, http.StatusForbidden)
			}
			_ = stop()
		})
	}
}

// The host's own probe of an ops listener bound to one non-loopback address
// passes with no Hosts listed: its peer is that address and its Host names it.
func TestListenOpsEmptyHostsAnswersTheOwnAddressProbe(t *testing.T) {
	ip := ownIPv4(t)
	o := listenOps(t, opsConfig(net.JoinHostPort(ip, "0")))
	runOps(t, o)
	addr := o.Addr().String()
	wantOpsAnswer(t, addr, "", http.StatusOK)
	wantOpsAnswer(t, addr, "rebind.example", http.StatusForbidden)
}

// ownIPv4 is one of this host's non-loopback IPv4 addresses, skipping the
// test when it has none.
func ownIPv4(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("no interface addresses: %v", err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	t.Skip("this host has no non-loopback IPv4 address")
	return ""
}

// opsMarker is a credential a miswired setting left in a cancellation cause,
// the shape no message and no log line may carry.
const opsMarker = "hunter2-cred-7f3a91"

// opsPort is the port such a setting binds. An unrecognised syscall.Errno
// renders as "errno " and its number, so a listener whose Close answers
// syscall.Errno(opsPort) puts this number in its own text.
const opsPort = 54321

// opsPortText is that number as it would be printed.
const opsPortText = "54321"

// markerAddr prints a credential-shaped address where *net.OpError reads its
// Addr field.
type markerAddr string

func (markerAddr) Network() string  { return "tcp" }
func (a markerAddr) String() string { return string(a) }

// logValuerCause is a cancellation cause whose log form is the caller's own
// code, the shape slog resolves before any handler writes it.
type logValuerCause struct{}

func (logValuerCause) Error() string        { return "upstream credential " + opsMarker }
func (logValuerCause) LogValue() slog.Value { return slog.StringValue(opsMarker) }

// slog reaches LogValue only through this interface.
var _ slog.LogValuer = logValuerCause{}

// listenStop is a listen context that is live while ListenOps binds and ends
// with cause before RunWithOps claims the listener.
type listenStop struct {
	ctx     context.Context
	end     func()
	cause   error
	reason  string
	dropped bool
}

func cancelCause(cause error) func(*testing.T) listenStop {
	return func(t *testing.T) listenStop {
		ctx, cancel := context.WithCancelCause(context.WithoutCancel(t.Context()))
		t.Cleanup(func() { cancel(nil) })
		return listenStop{ctx: ctx, end: func() { cancel(cause) }, cause: cause, reason: "its context was cancelled"}
	}
}

func deadlineCause(cause error) func(*testing.T) listenStop {
	return func(t *testing.T) listenStop {
		// The deadline must outlast ListenOps's bind, which a loaded host can
		// delay past 50 ms; end waits it out, so it costs each row its length.
		ctx, cancel := context.WithDeadlineCause(context.WithoutCancel(t.Context()), time.Now().Add(500*time.Millisecond), cause)
		t.Cleanup(cancel)
		return listenStop{ctx: ctx, end: func() { <-ctx.Done() }, cause: cause, reason: "its context's deadline passed"}
	}
}

// droppedCause cancels with an error value holding a nil pointer, the one cause
// the library drops instead of storing: errors.Is calls Unwrap on every node
// (errors/wrap.go:62-64) and a typed nil's Unwrap dereferences its receiver
// (net/net.go:499), so a stored one would panic the traversal the docs promise.
func droppedCause(cause error) func(*testing.T) listenStop {
	return func(t *testing.T) listenStop {
		stop := cancelCause(cause)(t)
		stop.dropped = true
		return stop
	}
}

// isWithoutPanicking reports errors.Is(err, target) and reports a panic as this
// test's own failure. A typed nil in the public chain panics the walk, because
// errors.Is calls Unwrap on every node and *net.OpError's reads its receiver
// (net/net.go:495-499).
func isWithoutPanicking(t *testing.T, err, target error) (match bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("errors.Is(%q, %v) panicked with %v, want the walk answering over a cause this package drops", err, target, r)
		}
	}()
	return errors.Is(err, target)
}

// TestRunWithOpsClosedBeforeServingLeaksNoCause pins both pre-serve paths
// against the cancellation cause: it is an arbitrary caller error, so neither
// the WARN's attributes nor the returned message may be derived from it, while
// errors.Is and errors.As still reach every cause the library stores.
func TestRunWithOpsClosedBeforeServingLeaksNoCause(t *testing.T) {
	stops := map[string]func(*testing.T) listenStop{
		"a cancellation cause":     cancelCause(errors.New("upstream credential " + opsMarker)),
		"an address-bearing cause": cancelCause(&net.OpError{Op: "listen", Net: "tcp", Addr: markerAddr(opsMarker), Err: errors.New(opsMarker)}),
		"a LogValuer cause":        cancelCause(logValuerCause{}),
		"a deadline cause":         deadlineCause(errors.New("startup budget " + opsMarker)),
		"a typed-nil cause":        droppedCause((*net.OpError)(nil)),
	}
	for name, newStop := range stops {
		for runName, liveRun := range map[string]bool{"the run context ended": false, "the run context is live": true} {
			t.Run(name+", "+runName, func(t *testing.T) {
				h := &captureHandler{}
				c := opsConfig("127.0.0.1:0")
				c.Logger = slog.New(h)
				stop := newStop(t)
				o, err := httpserver.ListenOps(stop.ctx, c)
				if err != nil {
					t.Fatal(err)
				}
				opsAddr := o.Addr().String()
				runCtx := stop.ctx
				if liveRun {
					runCtx = context.WithoutCancel(t.Context())
				}
				stop.end()
				err = httpserver.RunWithOps(runCtx, o)
				if liveRun {
					if err == nil {
						t.Fatal("RunWithOps = nil, want the closed-before-serving error while its own context is live")
					}
					if want := "httpserver: OPS_LISTEN_ADDR closed before serving: " + stop.reason; err.Error() != want {
						t.Errorf("RunWithOps = %q, want %q", err, want)
					}
					for _, verb := range []string{"%v", "%s", "%q", "%+v", "%#v"} {
						if got := fmt.Sprintf(verb, err); strings.Contains(got, opsMarker) {
							t.Errorf("fmt.Sprintf(%q, err) = %s, carries the planted cause", verb, got)
						}
					}
					refusesTheBoundAddress(t, "the closed-before-serving error", err.Error(), opsAddr)
					join, isJoin := err.(interface{ Unwrap() []error })
					if !isJoin {
						t.Fatalf("RunWithOps = %T, want the join the pre-serve arm returns", err)
					}
					if children := join.Unwrap(); len(children) != 1 {
						t.Errorf("the returned join holds %d children, want the one closed-before-serving error", len(children))
					}
					if inner := errors.Unwrap(err); inner != nil {
						t.Errorf("errors.Unwrap(the returned join) = %v, want nil", inner)
					}
					rec := slog.NewRecord(time.Now(), slog.LevelError, "run", 0)
					rec.Add("err", err)
					rendersWithout(t, rec, opsMarker)
					switch {
					case stop.dropped:
						if isWithoutPanicking(t, err, net.ErrClosed) {
							t.Errorf("errors.Is(%q, net.ErrClosed) = true, want the documented traversal answering over a dropped cause", err)
						}
						if !httpserver.CausedByCancellation(stop.ctx, err) {
							t.Errorf("CausedByCancellation(the listen context, %q) = false, want the recorded interruption read over a dropped cause", err)
						}
					case !isWithoutPanicking(t, err, stop.cause):
						t.Errorf("errors.Is(%q, the planted cause) = false, want the cause reachable through Unwrap", err)
					}
				} else if err != nil {
					t.Errorf("RunWithOps = %v, want nil for the stop that ended its own context too", err)
				}
				warns := 0
				for _, r := range h.snapshot() {
					if strings.Contains(recordText(r), opsMarker) {
						t.Errorf("a log record carries the planted cause: %q", recordText(r))
					}
					rendersWithout(t, r, opsMarker)
					if r.Level != slog.LevelWarn {
						continue
					}
					warns++
					warnsWith(t, "the clean-stop WARN", r, "setting", "reason")
					if got := attrsOf(r)["reason"]; got != stop.reason {
						t.Errorf("the clean-stop WARN reason = %v, want %q", got, stop.reason)
					}
					refusesTheBoundAddress(t, "the clean-stop WARN", recordText(r), opsAddr)
				}
				if want := map[bool]int{true: 0, false: 1}[liveRun]; warns != want {
					t.Errorf("%d WARN records, want %d", warns, want)
				}
			})
		}
	}
}

// raceCtx is a listen context whose Err() is read after it has ended, the
// window the ownership handoff has to catch: a parent closes its Done channel
// before it cancels its children, so the release function can report that it
// disarmed the callback while the context behind it has already ended.
type raceCtx struct {
	done chan struct{}
	err  atomic.Value
}

func (*raceCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *raceCtx) Done() <-chan struct{}     { return c.done }
func (*raceCtx) Value(any) any               { return nil }

func (c *raceCtx) Err() error {
	err, _ := c.err.Load().(error)
	return err
}

func (c *raceCtx) end(err error) {
	c.err.Store(err)
	close(c.done)
}

// raceStop ends a listen context whose Err() is neither sentinel and carries
// the planted value itself, which is also what context.Cause answers for a
// context that holds no cancelCtx (context/context.go:289-306).
func raceStop(cause error) func(*testing.T) listenStop {
	return func(*testing.T) listenStop {
		ctx := &raceCtx{done: make(chan struct{})}
		return listenStop{ctx: ctx, end: func() { ctx.end(cause) }, cause: cause, reason: "its context ended"}
	}
}

// TestRunWithOpsRefusesAnEndedListenContextThatWonTheRace pins the ownership
// handoff: the release function reporting that it disarmed the close callback
// is not proof that the listen context is still live, so that context's own
// Err() is read once more and the listener must not reach either server.
func TestRunWithOpsRefusesAnEndedListenContextThatWonTheRace(t *testing.T) {
	for name, liveRun := range map[string]bool{"the run context ended": false, "the run context is live": true} {
		t.Run(name, func(t *testing.T) {
			h := &captureHandler{}
			c := opsConfig("127.0.0.1:0")
			c.Logger = slog.New(h)
			var served atomic.Bool
			c.Healthz = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				served.Store(true)
				_, _ = io.WriteString(w, "healthy")
			})
			listenCtx := &raceCtx{done: make(chan struct{})}
			o, err := httpserver.ListenOps(listenCtx, c)
			if err != nil {
				t.Fatal(err)
			}
			opsAddr := o.Addr().String()
			listenCtx.end(context.Canceled)
			runCtx := context.Context(listenCtx)
			if liveRun {
				runCtx = context.WithoutCancel(t.Context())
			}
			done := make(chan error, 1)
			go func() { done <- httpserver.RunWithOps(runCtx, o) }()
			select {
			case err := <-done:
				switch {
				case liveRun && err == nil:
					t.Error("RunWithOps = nil, want the closed-before-serving error for a listen context that had ended")
				case liveRun && !strings.Contains(err.Error(), "OPS_LISTEN_ADDR closed before serving"):
					t.Errorf("RunWithOps = %q, want the closed-before-serving error", err)
				case !liveRun && err != nil:
					t.Errorf("RunWithOps = %v, want nil for a stop that ended the run context too", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("RunWithOps served a listener whose context had already ended")
			}
			if conn, err := net.DialTimeout("tcp", opsAddr, time.Second); err == nil {
				_ = conn.Close()
				t.Error("the ops listener still accepts connections")
			}
			if served.Load() {
				t.Error("the ops listener answered a request after its context had ended")
			}
			warns := 0
			for _, r := range h.snapshot() {
				refusesTheBoundAddress(t, "a log record", recordText(r), opsAddr)
				if r.Level != slog.LevelWarn {
					continue
				}
				warns++
				warnsWith(t, "the clean-stop WARN", r, "setting", "reason")
				if got := attrsOf(r)["reason"]; got != "its context was cancelled" {
					t.Errorf("the clean-stop WARN reason = %v, want %q, what the listen context itself observed", got, "its context was cancelled")
				}
			}
			if want := map[bool]int{true: 0, false: 1}[liveRun]; warns != want {
				t.Errorf("%d WARN records, want %d: a stop that ends the run context too is reported at WARN and nowhere else", warns, want)
			}
		})
	}
}

// closeFailsListener is a product listener whose Close fails the way net
// reports one, an *net.OpError quoting the address, while the real listener
// underneath is released.
type closeFailsListener struct {
	net.Listener
	err error
}

func (l *closeFailsListener) Close() error {
	_ = l.Listener.Close()
	return l.err
}

// TestRunWithOpsReportsAProductCloseFailure pins the cleanup RunWithOps owns: a
// listener it could not close is reported, in words neither host nor port can
// reach, with the cause still reachable.
func TestRunWithOpsReportsAProductCloseFailure(t *testing.T) {
	const peer = "127.0.0.1:65000"
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	o, err := httpserver.ListenOps(ctx, opsConfig("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := product(t, opsText("product"))
	s.Listener = &closeFailsListener{
		Listener: s.Listener,
		err:      &net.OpError{Op: "close", Net: "tcp", Addr: markerAddr(peer), Err: syscall.EIO},
	}
	cancel()
	err = httpserver.RunWithOps(context.WithoutCancel(t.Context()), o, s)
	if err == nil {
		t.Fatal("RunWithOps = nil, want the product listener's close failure reported")
	}
	if want := "httpserver: the listener of Served 0 could not be closed: an input or output error"; !strings.Contains(err.Error(), want) {
		t.Errorf("RunWithOps = %q, want it to carry %q", err, want)
	}
	for _, verb := range []string{"%v", "%s", "%+v", "%#v"} {
		refusesTheBoundAddress(t, "the close-failure error under "+verb, fmt.Sprintf(verb, err), peer)
	}
	errno, ok := errors.AsType[syscall.Errno](err)
	if !ok {
		t.Fatalf("errors.AsType[syscall.Errno](%q) = false, want the close failure's errno reachable", err)
	}
	if errno != syscall.EIO {
		t.Errorf("Errno = %v, want %v", errno, syscall.EIO)
	}
}

// panicCloseListener panics inside Close with the planted value, which a
// caller's own listener is free to do, and releases the real socket first.
type panicCloseListener struct {
	net.Listener
	value any
}

func (l *panicCloseListener) Close() error {
	_ = l.Listener.Close()
	panic(l.value)
}

// goexitCloseListener abandons its Close with runtime.Goexit, which no recover
// catches (runtime/panic.go:672-674), and releases the real socket first.
type goexitCloseListener struct {
	net.Listener
}

func (l *goexitCloseListener) Close() error {
	_ = l.Listener.Close()
	runtime.Goexit()
	return nil
}

// runWithOpsWithoutPanicking runs the call and reports a panic as this test's
// own failure, so a listener's hostile Close that escaped the cleanup is named
// by an assertion rather than by the crash of the run.
func runWithOpsWithoutPanicking(t *testing.T, ctx context.Context, o *httpserver.Ops, served ...httpserver.Served) (err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("RunWithOps panicked with %v, want the close failure reported and the listeners after it closed", r)
		}
	}()
	return httpserver.RunWithOps(ctx, o, served...)
}

// TestRunWithOpsKeepsAProductCloseErrorOpaque pins the cleanup against the
// listeners' own error values. A Close that panics, and one that ends in
// runtime.Goexit, must neither escape RunWithOps nor skip the listeners after
// it, and an unrecognised syscall.Errno must not render its number, which for a
// listener answering syscall.Errno(port) is the caller's own port. The verb loop
// checks %v, %s, %q, %+v and %#v, the five a consumer's own logging reaches for.
func TestRunWithOpsKeepsAProductCloseErrorOpaque(t *testing.T) {
	for name, tc := range map[string]struct {
		wrap func(net.Listener) net.Listener
		want string
	}{
		"a Close that panics": {
			wrap: func(ln net.Listener) net.Listener {
				return &panicCloseListener{Listener: ln, value: errors.New("close panicked on " + opsMarker)}
			},
			want: "httpserver: the listener of Served 0 could not be closed: closing it panicked",
		},
		"a Close that ends in Goexit": {
			wrap: func(ln net.Listener) net.Listener { return &goexitCloseListener{Listener: ln} },
			want: "httpserver: the listener of Served 0 could not be closed: closing it did not finish",
		},
		"an errno carrying the port": {
			wrap: func(ln net.Listener) net.Listener {
				return &closeFailsListener{Listener: ln, err: syscall.Errno(opsPort)}
			},
			want: "httpserver: the listener of Served 0 could not be closed: the close failed",
		},
		"that errno inside the OpError net builds": {
			wrap: func(ln net.Listener) net.Listener {
				return &closeFailsListener{
					Listener: ln,
					err:      &net.OpError{Op: "close", Net: "tcp", Addr: markerAddr(opsMarker), Err: syscall.Errno(opsPort)},
				}
			},
			want: "httpserver: the listener of Served 0 could not be closed: the close failed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := &captureHandler{}
			c := opsConfig("127.0.0.1:0")
			c.Logger = slog.New(h)
			ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
			o, err := httpserver.ListenOps(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			first, _ := product(t, opsText("product"))
			first.Listener = tc.wrap(first.Listener)
			second, _ := product(t, opsText("product"))
			counted := &countCloseListener{Listener: second.Listener}
			second.Listener = counted
			cancel()
			err = runWithOpsWithoutPanicking(t, context.WithoutCancel(t.Context()), o, first, second)
			if err == nil {
				t.Fatal("RunWithOps = nil, want the first listener's close failure reported")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("RunWithOps = %q, want it to carry %q", err, tc.want)
			}
			if got := counted.closes.Load(); got != 1 {
				t.Errorf("Close calls on Served 1 = %d, want the listener after the failing one closed once", got)
			}
			for _, verb := range []string{"%v", "%s", "%q", "%+v", "%#v"} {
				got := fmt.Sprintf(verb, err)
				for _, planted := range []string{opsMarker, opsPortText} {
					if strings.Contains(got, planted) {
						t.Errorf("fmt.Sprintf(%q, err) = %s, carries %q", verb, got, planted)
					}
				}
			}
			rec := slog.NewRecord(time.Now(), slog.LevelError, "run", 0)
			rec.Add("err", err)
			rendersWithout(t, rec, opsMarker)
			rendersWithout(t, rec, opsPortText)
			for _, r := range h.snapshot() {
				rendersWithout(t, r, opsMarker)
				rendersWithout(t, r, opsPortText)
				if strings.Contains(recordText(r), opsMarker) || strings.Contains(recordText(r), opsPortText) {
					t.Errorf("a log record carries a planted value: %q", recordText(r))
				}
			}
		})
	}
}

// TestRunWithOpsCleanStopWarnsWithoutClaimingACommonCause pins the WARN against
// a claim the two observations do not support: two contexts can end from
// unrelated events, so the line reports what each one observed and nothing
// about a shared cause.
func TestRunWithOpsCleanStopWarnsWithoutClaimingACommonCause(t *testing.T) {
	for name, tc := range map[string]struct {
		newStop func(*testing.T) listenStop
		runCtx  func(*testing.T) (context.Context, func())
	}{
		"the listen deadline passes while the run context is cancelled": {
			newStop: deadlineCause(errors.New("startup budget " + opsMarker)),
			runCtx: func(t *testing.T) (context.Context, func()) {
				ctx, cancel := context.WithCancelCause(context.WithoutCancel(t.Context()))
				t.Cleanup(func() { cancel(nil) })
				return ctx, func() { cancel(errors.New("parent failed " + opsMarker)) }
			},
		},
		"the listen context is cancelled while the run deadline passes": {
			newStop: cancelCause(errors.New("upstream credential " + opsMarker)),
			runCtx: func(t *testing.T) (context.Context, func()) {
				ctx, cancel := context.WithDeadlineCause(context.WithoutCancel(t.Context()), time.Now().Add(50*time.Millisecond), errors.New("run budget "+opsMarker))
				t.Cleanup(cancel)
				return ctx, func() { <-ctx.Done() }
			},
		},
		"the listen context ends with an error of its own while the run context is cancelled": {
			newStop: raceStop(errors.New("custom stop " + opsMarker)),
			runCtx: func(t *testing.T) (context.Context, func()) {
				ctx, cancel := context.WithCancelCause(context.WithoutCancel(t.Context()))
				t.Cleanup(func() { cancel(nil) })
				return ctx, func() { cancel(errors.New("parent failed " + opsMarker)) }
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := &captureHandler{}
			c := opsConfig("127.0.0.1:0")
			c.Logger = slog.New(h)
			stop := tc.newStop(t)
			o, err := httpserver.ListenOps(stop.ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			opsAddr := o.Addr().String()
			runCtx, endRun := tc.runCtx(t)
			stop.end()
			endRun()
			if err := httpserver.RunWithOps(runCtx, o); err != nil {
				t.Errorf("RunWithOps = %v, want nil once the run context has ended", err)
			}
			warns := 0
			for _, r := range h.snapshot() {
				if strings.Contains(recordText(r), opsMarker) {
					t.Errorf("a log record carries a planted cause: %q", recordText(r))
				}
				rendersWithout(t, r, opsMarker)
				if r.Level != slog.LevelWarn {
					continue
				}
				warns++
				warnsWith(t, "the clean-stop WARN", r, "setting", "reason")
				if got := attrsOf(r)["setting"]; got != "OPS_LISTEN_ADDR" {
					t.Errorf("the clean-stop WARN setting = %v, want the operator's own name for the address", got)
				}
				if got := attrsOf(r)["reason"]; got != stop.reason {
					t.Errorf("the clean-stop WARN reason = %v, want %q, what the listen context itself observed", got, stop.reason)
				}
				if strings.Contains(r.Message, "stopped by") {
					t.Errorf("the clean-stop WARN %q claims a common cause", r.Message)
				}
				refusesTheBoundAddress(t, "the clean-stop WARN", recordText(r), opsAddr)
			}
			if warns != 1 {
				t.Errorf("%d WARN records, want exactly one clean-stop WARN", warns)
			}
		})
	}
}
