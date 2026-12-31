package httpserver_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// guardedRequest builds a request to https://example.com carrying header, a
// list of name and value pairs, each added as its own header line.
func guardedRequest(method string, header ...string) *http.Request {
	return requestTo(method, "https://example.com/api/thing", header...)
}

// requestTo builds a request to target, which sets its Host and, for https,
// its TLS state, carrying header as guardedRequest does.
func requestTo(method, target string, header ...string) *http.Request {
	r := httptest.NewRequest(method, target, http.NoBody)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	return r
}

// sessionConfig names the credential cookie "session" and answers origins.
func sessionConfig(origins ...string) httpserver.CrossOriginConfig {
	return httpserver.CrossOriginConfig{
		Origins:           func() []string { return origins },
		CredentialCookies: []string{"session"},
	}
}

// serveGuarded serves r through CrossOrigin with cfg and reports whether the
// wrapped handler ran. A refusal must be the cross_origin_refused envelope.
func serveGuarded(t *testing.T, cfg httpserver.CrossOriginConfig, r *http.Request) bool {
	t.Helper()
	ran := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ran = true
		w.WriteHeader(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	httpserver.CrossOrigin(next, nil, cfg).ServeHTTP(rec, r)
	if ran {
		if rec.Code != http.StatusNoContent {
			t.Errorf("status = %d, want the wrapped handler's 204", rec.Code)
		}
		return true
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	env := strictEnvelope(t, rec)
	if env.Code != "cross_origin_refused" {
		t.Errorf("code = %q, want cross_origin_refused", env.Code)
	}
	if want := httpserver.CodeSpecs()["cross_origin_refused"].Remediation; env.Remediation != want {
		t.Errorf("remediation = %q, want %q", env.Remediation, want)
	}
	return false
}

func TestCrossOriginRefusesUnprovenCookieWrite(t *testing.T) {
	cases := []struct {
		name, method string
		header       []string
	}{
		{"neither header", http.MethodPost, nil},
		{"Origin with the http scheme", http.MethodPost, []string{"Origin", "http://example.com"}},
		{"Origin on another port", http.MethodPost, []string{"Origin", "https://example.com:8443"}},
		{"Origin of another host", http.MethodPost, []string{"Origin", "https://evil.example"}},
		{"Origin with a path", http.MethodPost, []string{"Origin", "https://example.com/x"}},
		{"Origin with userinfo", http.MethodPost, []string{"Origin", "https://user@example.com"}},
		{"Origin with a percent-escape", http.MethodPost, []string{"Origin", "https://exa%6dple.com"}},
		{"Origin with a non-ASCII rune lowercasing to ASCII", http.MethodPost, []string{"Origin", "https://ban\u212A.example"}},
		{"Origin null", http.MethodPost, []string{"Origin", "null"}},
		{"two Origin lines", http.MethodPost, []string{"Origin", "https://example.com", "Origin", "https://example.com"}},
		{"same-site", http.MethodPost, []string{"Sec-Fetch-Site", "same-site", "Origin", "https://example.com"}},
		{"cross-site", http.MethodPost, []string{"Sec-Fetch-Site", "cross-site", "Origin", "https://example.com"}},
		{"none", http.MethodPost, []string{"Sec-Fetch-Site", "none"}},
		{"empty Sec-Fetch-Site beside an exact Origin", http.MethodPost, []string{"Sec-Fetch-Site", "", "Origin", "https://example.com"}},
		{"two Sec-Fetch-Site lines, the first same-origin", http.MethodPost, []string{"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Site", "cross-site"}},
		{"PUT cross-site", http.MethodPut, []string{"Sec-Fetch-Site", "cross-site"}},
		{"PATCH cross-site", http.MethodPatch, []string{"Sec-Fetch-Site", "cross-site"}},
		{"DELETE cross-site", http.MethodDelete, []string{"Sec-Fetch-Site", "cross-site"}},
		{"lowercase get is not GET", "get", []string{"Sec-Fetch-Site", "cross-site"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := guardedRequest(tc.method, append([]string{"Cookie", "session=abc"}, tc.header...)...)
			if serveGuarded(t, sessionConfig("https://example.com", "https://bank.example"), r) {
				t.Error("the wrapped handler ran for a write that did not prove its origin")
			}
		})
	}
}

func TestCrossOriginAdmitsProvenCookieWrite(t *testing.T) {
	cases := []struct {
		name    string
		origins []string
		header  []string
	}{
		{"same-origin", nil, []string{"Sec-Fetch-Site", "same-origin"}},
		{"same-origin beside a foreign Origin", nil, []string{"Sec-Fetch-Site", "same-origin", "Origin", "https://evil.example"}},
		{"exact Origin", []string{"https://example.com"}, []string{"Origin", "https://example.com"}},
		{"Origin with the default port", []string{"https://example.com"}, []string{"Origin", "https://example.com:443"}},
		{"configured default port", []string{"https://example.com:443"}, []string{"Origin", "https://example.com"}},
		{"http default port", []string{"http://example.com:80"}, []string{"Origin", "http://example.com"}},
		{"host in another case", []string{"https://example.com"}, []string{"Origin", "HTTPS://Example.COM"}},
		{"second configured origin", []string{"https://example.com", "https://app.example.net:8443"}, []string{"Origin", "https://app.example.net:8443"}},
		{"IPv6 origin", []string{"https://[2001:db8::1]:8443"}, []string{"Origin", "https://[2001:db8::1]:8443"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := guardedRequest(http.MethodPost, append([]string{"Cookie", "session=abc"}, tc.header...)...)
			if !serveGuarded(t, sessionConfig(tc.origins...), r) {
				t.Error("refused a write that proved its origin")
			}
		})
	}
}

// A program with a key sends neither of a browser's two marks. A page cannot attach
// such a key to a request to another site, and a browser that lets one do it says
// where it comes from.
func TestCrossOriginAdmitsAProgramWithABearerKey(t *testing.T) {
	for name, c := range map[string]struct {
		header []string
		want   bool
	}{
		"a key":                             {[]string{"Authorization", "Bearer abc123"}, true},
		"a key, the scheme in another case": {[]string{"Authorization", "bearer abc123"}, true},
		"a key from a page of another site": {[]string{"Authorization", "Bearer abc123", "Origin", "https://evil.example"}, false},
		"a key from a page of no origin":    {[]string{"Authorization", "Bearer abc123", "Origin", "null"}, false},
		"a key and a cross-site mark":       {[]string{"Authorization", "Bearer abc123", "Sec-Fetch-Site", "cross-site"}, false},
		"a key and an empty mark":           {[]string{"Authorization", "Bearer abc123", "Sec-Fetch-Site", ""}, false},
		"Basic, which a browser repeats":    {[]string{"Authorization", "Basic Ym9iOnB3"}, false},
		"a scheme without a key":            {[]string{"Authorization", "Bearer"}, false},
		"two keys":                          {[]string{"Authorization", "Bearer abc123", "Authorization", "Bearer abc123"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, everyWrite := range []bool{false, true} {
				cfg := sessionConfig("https://example.com")
				cfg.EveryWrite = everyWrite
				r := guardedRequest(http.MethodPost, append([]string{"Cookie", "session=abc"}, c.header...)...)
				if got := serveGuarded(t, cfg, r); got != c.want {
					t.Errorf("with EveryWrite %v the write passes: %v, want %v", everyWrite, got, c.want)
				}
			}
		})
	}
}

func TestCrossOriginAdmitsWriteWithoutCredentialCookie(t *testing.T) {
	cases := []struct {
		name   string
		header []string
	}{
		{"key header with neither fetch header", []string{"X-API-Key", "k"}},
		{"neither header and no cookie", nil},
		{"Authorization key cross-site", []string{"Authorization", "Bearer k", "Sec-Fetch-Site", "cross-site"}},
		{"another app's cookie cross-site", []string{"Cookie", "other_session=x", "Sec-Fetch-Site", "cross-site"}},
		{"cookie named with the name as a prefix", []string{"Cookie", "session_old=x"}},
		{"cookie whose value is the name", []string{"Cookie", "theme=session"}},
		{"cookie whose name folds onto the name only under Unicode", []string{"Cookie", "\u017fession=x"}},
		{"cookie whose name is the name followed by U+00A0", []string{"Cookie", "session\u00a0=x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !serveGuarded(t, sessionConfig("https://example.com"), guardedRequest(http.MethodPost, tc.header...)) {
				t.Error("refused a write that carries no credential cookie")
			}
		})
	}
}

func TestCrossOriginFindsEveryCredentialCookieSpelling(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
	}{
		{"mixed case on a second Cookie line", []string{"theme=dark", "SeSsIoN=abc"}},
		{"later pair of a line", []string{"theme=dark; session=abc"}},
		{"comma-joined pairs", []string{"theme=dark, session=abc"}},
		{"padded pair", []string{"theme=dark;  session =abc"}},
		{"pair with no value", []string{"session"}},
		{"malformed value", []string{`session=a"b\c`}},
		{"malformed line", []string{`theme=dark; session=abc; bad name="x`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var header []string
			for _, l := range tc.lines {
				header = append(header, "Cookie", l)
			}
			if serveGuarded(t, sessionConfig("https://example.com"), guardedRequest(http.MethodPost, header...)) {
				t.Error("a write carrying the credential cookie with neither fetch header was admitted")
			}
		})
	}
}

// TestCrossOriginChecksCookieNetHTTPDrops pins the fixture the malformed-value
// case above rests on: net/http's own parser finds no session cookie in it.
func TestCrossOriginChecksCookieNetHTTPDrops(t *testing.T) {
	r := guardedRequest(http.MethodPost, "Cookie", `session=a"b\c`)
	if c, err := r.Cookie("session"); err == nil {
		t.Fatalf("net/http parsed %v from the malformed line, so the case proves nothing", c)
	}
	if serveGuarded(t, sessionConfig(), r) {
		t.Error("the malformed line's credential cookie skipped the check")
	}
}

func TestCrossOriginSafeMethodsPassUnchecked(t *testing.T) {
	configs := map[string]httpserver.CrossOriginConfig{
		"cookie":      sessionConfig("https://example.com"),
		"every write": everyWriteConfig("https://example.com"),
	}
	for cfgName, cfg := range configs {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace} {
			t.Run(cfgName+" "+method, func(t *testing.T) {
				r := guardedRequest(method, "Cookie", "session=abc", "Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example")
				if !serveGuarded(t, cfg, r) {
					t.Error("refused a safe method")
				}
			})
		}
	}
}

// A browser opens a WebSocket from any page and sends the cookie along. Chromium says
// where from in Origin alone, the others in Sec-Fetch-Site too (tried in all three on
// 28 December 2026).
func TestCrossOriginChecksAWebSocket(t *testing.T) {
	socket := []string{"Connection", "Upgrade", "Upgrade", "websocket", "Sec-WebSocket-Version", "13"}
	for name, c := range map[string]struct {
		cfg    httpserver.CrossOriginConfig
		header []string
		want   bool
	}{
		"Chromium, the app's page":           {sessionConfig("https://example.com"), []string{"Cookie", "session=s", "Origin", "https://example.com"}, true},
		"Chromium, another port":             {sessionConfig("https://example.com"), []string{"Cookie", "session=s", "Origin", "https://example.com:8443"}, false},
		"Chromium, another site":             {sessionConfig("https://example.com"), []string{"Cookie", "session=s", "Origin", "https://evil.example"}, false},
		"Firefox, the app's page":            {sessionConfig("https://example.com"), []string{"Cookie", "session=s", "Origin", "https://example.com", "Sec-Fetch-Site", "same-origin"}, true},
		"Firefox, another port":              {sessionConfig("https://example.com"), []string{"Cookie", "session=s", "Origin", "https://example.com:8443", "Sec-Fetch-Site", "same-site"}, false},
		"a program with the cookie":          {sessionConfig("https://example.com"), []string{"Cookie", "session=s"}, false},
		"a program with a key":               {sessionConfig("https://example.com"), []string{"Cookie", "session=s", "Authorization", "Bearer k"}, true},
		"another site, no cookie":            {sessionConfig("https://example.com"), []string{"Origin", "https://evil.example"}, false},
		"the app's page, no cookie":          {sessionConfig("https://example.com"), []string{"Origin", "https://example.com"}, true},
		"a program, no cookie":               {sessionConfig("https://example.com"), nil, true},
		"a listed page, of another site":     {sessionConfig("https://example.com"), []string{"Cookie", "session=s", "Origin", "https://example.com", "Sec-Fetch-Site", "cross-site"}, false},
		"no cookie, and every write counts":  {everyWriteConfig("https://example.com"), []string{"Origin", "https://evil.example"}, false},
		"a program, every write counts":      {everyWriteConfig("https://example.com"), nil, false},
		"the app's page, every write counts": {everyWriteConfig("https://example.com"), []string{"Origin", "https://example.com"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := serveGuarded(t, c.cfg, guardedRequest(http.MethodGet, append(socket, c.header...)...)); got != c.want {
				t.Errorf("served = %v, want %v", got, c.want)
			}
		})
	}
}

// Without any setting a WebSocket passes from the address it is sent to, over whatever
// the app is reached, and from no other.
func TestCrossOriginWebSocketNeedsNoSetting(t *testing.T) {
	for name, c := range map[string]struct {
		target, page string
		want         bool
	}{
		"direct over TLS":                     {"https://app.example/ws", "https://app.example", true},
		"a proxy ends TLS":                    {"http://app.example/ws", "https://app.example", true},
		"a proxy ends TLS on another port":    {"http://app.example:8443/ws", "https://app.example:8443", true},
		"plain, by address":                   {"http://192.0.2.10:9848/ws", "http://192.0.2.10:9848", true},
		"plain, by IPv6 address":              {"http://[2001:db8::1]:9848/ws", "http://[2001:DB8::1]:9848", true},
		"localhost":                           {"http://localhost:9848/ws", "http://localhost:9848", true},
		"another port of the same host":       {"http://192.0.2.10:9848/ws", "http://192.0.2.10:8080", false},
		"another host":                        {"http://app.example/ws", "https://evil.example", false},
		"a host above":                        {"http://a.app.example/ws", "https://app.example", false},
		"no page at all":                      {"http://app.example/ws", "null", false},
		"a page without encryption, over TLS": {"https://app.example/ws", "http://app.example", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := requestTo(http.MethodGet, c.target, "Connection", "Upgrade", "Upgrade", "websocket", "Cookie", "session=s", "Origin", c.page)
			cfg := httpserver.CrossOriginConfig{CredentialCookies: []string{"session"}}
			if got := serveGuarded(t, cfg, r); got != c.want {
				t.Errorf("served = %v, want %v", got, c.want)
			}
		})
	}
	write := requestTo(http.MethodPost, "http://app.example/save", "Cookie", "session=s", "Origin", "https://app.example")
	if serveGuarded(t, httpserver.CrossOriginConfig{CredentialCookies: []string{"session"}}, write) {
		t.Error("a write passes by its host alone")
	}
}

// Behind a proxy that leaves the port out of Host, another service at the same name has
// the address the app thinks it has. The list tells them apart, with a host policy too.
func TestCrossOriginWebSocketBehindAProxyThatDropsThePort(t *testing.T) {
	hosts, _ := httpserver.ParseHostSetting("ALLOWED_HOSTS", []string{"nas.example"})
	for name, c := range map[string]struct {
		target, page string
		want         bool
	}{
		"the listed address":                     {"http://nas.example/ws", "https://nas.example:8443", true},
		"another service at the name":            {"http://nas.example/ws", "https://nas.example", false},
		"another service, the proxy encrypts":    {"https://nas.example/ws", "https://nas.example", false},
		"another service without encryption":     {"http://nas.example/ws", "http://nas.example", false},
		"the app at a second port, in Host":      {"http://nas.example:9443/ws", "https://nas.example:9443", true},
		"another service at a second port":       {"http://nas.example:9443/ws", "https://nas.example:8444", false},
		"the app at an address the list has not": {"http://192.0.2.10:9848/ws", "http://192.0.2.10:9848", true},
	} {
		t.Run(name, func(t *testing.T) {
			r := requestTo(http.MethodGet, c.target, "Upgrade", "websocket", "Cookie", "session=s", "Origin", c.page)
			cfg := httpserver.CrossOriginConfig{Origins: func() []string { return []string{"https://nas.example:8443"} }, Hosts: hosts, CredentialCookies: []string{"session"}}
			if got := serveGuarded(t, cfg, r); got != c.want {
				t.Errorf("served = %v, want %v", got, c.want)
			}
		})
	}
}

// A page learns nothing of a WebSocket that was refused, so the log says what did not fit,
// and what to change where a setting can help. A refused write is in the answer.
func TestCrossOriginLogsARefusedWebSocket(t *testing.T) {
	line := func(t *testing.T, r *http.Request, origins ...string) map[string]string {
		t.Helper()
		logs := &captureHandler{}
		hosts, _ := httpserver.ParseHostSetting("ALLOWED_HOSTS", []string{"app.example"}, httpserver.WithHostAllowlistLogger(slog.New(logs)))
		cfg := httpserver.CrossOriginConfig{Hosts: hosts, CredentialCookies: []string{"session"}}
		if len(origins) > 0 {
			cfg.Origins = func() []string { return origins }
		}
		serveGuarded(t, cfg, r)
		seen := map[string]string{}
		for _, rec := range logs.snapshot() {
			if rec.Level != slog.LevelWarn || rec.Message != "httpserver.websocket.refused" || len(seen) > 0 {
				t.Errorf("a line %v %q, want one warning at most", rec.Level, rec.Message)
			}
			rec.Attrs(func(a slog.Attr) bool { seen[a.Key] = a.Value.String(); return true })
		}
		return seen
	}
	socket := func(header ...string) *http.Request {
		return requestTo(http.MethodGet, "http://app.example/ws?k=KEY", append([]string{"Upgrade", "websocket", "Cookie", "session=s"}, header...)...)
	}
	const proxy, list = "let the proxy pass Host on", "list the page's address"
	unreadable := socket("Origin", "https://app.example:8443")
	unreadable.Host = "KEY=made up"
	if seen := line(t, unreadable); seen["reason"] != "the Host cannot be read" || seen["host"] != "" {
		t.Errorf("a Host that is none: the line is %v, want one that says so and does not show it", seen)
	}
	if seen := line(t, socket("Origin", "https://app.example:8443")); seen["host"] != "app.example" {
		t.Errorf("host = %q, want app.example", seen["host"])
	}
	for name, c := range map[string]struct {
		header, origins []string
		reason          string
		proxy, list     bool
	}{
		"another port":                      {header: []string{"Origin", "https://app.example:8443"}, reason: "the page has another port", proxy: true},
		"another port, and there is a list": {header: []string{"Origin", "https://app.example:8443"}, origins: []string{"https://b.example"}, reason: "the page has another port", proxy: true, list: true},
		"another host":                      {header: []string{"Origin", "https://KEY.example"}, reason: "the page has another host name", proxy: true},
		"the list has another port":         {header: []string{"Origin", "https://app.example"}, origins: []string{"https://app.example:8443"}, reason: "the page's scheme or port is not the one expected", proxy: true, list: true},
		"the browser says another site":     {header: []string{"Origin", "https://app.example", "Sec-Fetch-Site", "KEY"}, reason: "the browser says that the page is not the app's"},
		"a program with the cookie":         {reason: "no Origin and no key"},
		"an address with a password":        {header: []string{"Origin", "https://me:KEY@app.example"}, reason: "the Origin cannot be read"},
		"two origins":                       {header: []string{"Origin", "https://app.example", "Origin", "https://KEY.example"}, reason: "the Origin cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			got := line(t, socket(c.header...), c.origins...)
			if got["reason"] != c.reason || got["host"] != "app.example" || strings.Contains(got["detail"], proxy) != c.proxy ||
				strings.Contains(got["detail"], list) != c.list || strings.Contains(fmt.Sprint(got), "KEY") {
				t.Errorf("the line holds %v, want the reason %q", got, c.reason)
			}
		})
	}
	if got := line(t, socket("Origin", "https://app.example")); len(got) != 0 {
		t.Errorf("a WebSocket that is served logs %v", got)
	}
	if got := line(t, requestTo(http.MethodPost, "http://app.example/save", "Cookie", "session=s", "Origin", "https://evil.example")); len(got) != 0 {
		t.Errorf("a refused write logs %v", got)
	}
}

// Only a WebSocket is looked at so: a program that offers HTTP/2 on a plain read, as curl
// and Java's client do, goes on to the handler.
func TestCrossOriginKnowsAWebSocketFromAnotherProtocol(t *testing.T) {
	for name, c := range map[string]struct {
		upgrade []string
		want    bool
	}{
		"none":                       {nil, true},
		"HTTP/2":                     {[]string{"h2c"}, true},
		"an empty field":             {[]string{""}, true},
		"a longer name":              {[]string{"websocket2"}, true},
		"a WebSocket":                {[]string{"websocket"}, false},
		"in capitals":                {[]string{"WebSocket"}, false},
		"behind another in one line": {[]string{"h2c , websocket"}, false},
		"in a second line":           {[]string{"h2c", "websocket"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := requestTo(http.MethodGet, "https://app.example/ws", "Cookie", "session=s", "Origin", "https://evil.example")
			for _, v := range c.upgrade {
				r.Header.Add("Upgrade", v)
			}
			if got := serveGuarded(t, httpserver.CrossOriginConfig{CredentialCookies: []string{"session"}}, r); got != c.want {
				t.Errorf("served = %v, want %v", got, c.want)
			}
		})
	}
}

func everyWriteConfig(origins ...string) httpserver.CrossOriginConfig {
	return httpserver.CrossOriginConfig{
		Origins:    func() []string { return origins },
		EveryWrite: true,
	}
}

func TestCrossOriginEveryWriteRefusesUnprovenWrite(t *testing.T) {
	cases := []struct {
		name, method string
		header       []string
	}{
		{"neither header and no cookie", http.MethodPost, nil},
		{"Basic credentials with neither header", http.MethodPost, []string{"Authorization", "Basic dTpw"}},
		{"Origin with the http scheme", http.MethodPost, []string{"Origin", "http://example.com"}},
		{"Origin of another host", http.MethodPost, []string{"Origin", "https://evil.example"}},
		{"cross-site", http.MethodPost, []string{"Sec-Fetch-Site", "cross-site", "Origin", "https://example.com"}},
		{"DELETE cross-site", http.MethodDelete, []string{"Sec-Fetch-Site", "cross-site"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if serveGuarded(t, everyWriteConfig("https://example.com"), guardedRequest(tc.method, tc.header...)) {
				t.Error("the wrapped handler ran for a write that did not prove its origin")
			}
		})
	}
}

func TestCrossOriginEveryWriteAdmitsProvenWrite(t *testing.T) {
	cases := []struct {
		name   string
		header []string
	}{
		{"same-origin", []string{"Sec-Fetch-Site", "same-origin"}},
		{"exact Origin", []string{"Origin", "https://example.com"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !serveGuarded(t, everyWriteConfig("https://example.com"), guardedRequest(http.MethodPost, tc.header...)) {
				t.Error("refused a write that proved its origin")
			}
		})
	}
}

func TestCrossOriginEveryWriteWithCookiesChecksCookielessWrite(t *testing.T) {
	cfg := sessionConfig("https://example.com")
	cfg.EveryWrite = true
	cases := []struct {
		name   string
		header []string
	}{
		{"no cookie", nil},
		{"another cookie", []string{"Cookie", "other_session=x"}},
		{"the credential cookie", []string{"Cookie", "session=abc"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if serveGuarded(t, cfg, guardedRequest(http.MethodPost, append(tc.header, "Sec-Fetch-Site", "cross-site")...)) {
				t.Error("admitted a cross-site write")
			}
			if !serveGuarded(t, cfg, guardedRequest(http.MethodPost, append(tc.header, "Sec-Fetch-Site", "same-origin")...)) {
				t.Error("refused a same-origin write")
			}
		})
	}
}

// hostsConfig checks every write and takes hosts, parsed with opts, as its
// host allowlist.
func hostsConfig(t *testing.T, hosts []string, opts ...httpserver.HostAllowlistOption) httpserver.CrossOriginConfig {
	t.Helper()
	policy, invalid := httpserver.ParseHostEntries(hosts, opts...)
	if len(invalid) != 0 {
		t.Fatalf("ParseHostEntries(%q) refused entries %v", hosts, invalid)
	}
	return httpserver.CrossOriginConfig{Hosts: policy, EveryWrite: true}
}

func TestCrossOriginHostsAdmitsSelfOrigin(t *testing.T) {
	cases := []struct {
		name, target string
		hosts        []string
		opts         []httpserver.HostAllowlistOption
		origins      []string
		header       []string
	}{
		{"listed address", "http://192.168.1.10:8080/api", []string{"192.168.1.10:8080"}, nil, nil, []string{"Origin", "http://192.168.1.10:8080"}},
		{"listed name in another case", "http://terminal.lan:8080/api", []string{"Terminal.LAN"}, nil, nil, []string{"Origin", "http://TERMINAL.lan:8080"}},
		{"default port", "http://terminal.lan/api", []string{"terminal.lan"}, nil, nil, []string{"Origin", "http://terminal.lan:80"}},
		{"https request", "https://192.168.1.10:8443/api", []string{"192.168.1.10"}, nil, nil, []string{"Origin", "https://192.168.1.10:8443"}},
		{"IPv6 address", "http://[2001:db8::10]:8080/api", []string{"[2001:db8::10]"}, nil, nil, []string{"Origin", "http://[2001:db8::10]:8080"}},
		{"IP literal the policy admits", "http://192.168.1.20:8080/api", []string{"terminal.lan"}, []httpserver.HostAllowlistOption{httpserver.WithDirectHosts(true)}, nil, []string{"Origin", "http://192.168.1.20:8080"}},
		{"localhost the policy admits", "http://localhost:8080/api", []string{"terminal.lan"}, []httpserver.HostAllowlistOption{httpserver.WithDirectHosts(true)}, nil, []string{"Origin", "http://localhost:8080"}},
		{"exact Origins entry", "http://192.168.1.10:8080/api", []string{"192.168.1.10"}, nil, []string{"https://terminal.example"}, []string{"Origin", "https://terminal.example"}},
		{"same-origin", "http://192.168.1.10:8080/api", []string{"192.168.1.10"}, nil, nil, []string{"Sec-Fetch-Site", "same-origin"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := hostsConfig(t, tc.hosts, tc.opts...)
			if tc.origins != nil {
				cfg.Origins = func() []string { return tc.origins }
			}
			if !serveGuarded(t, cfg, requestTo(http.MethodPost, tc.target, tc.header...)) {
				t.Error("refused a write that proved its origin")
			}
		})
	}
}

func TestCrossOriginHostsRefusesOtherOrigin(t *testing.T) {
	const self = "http://192.168.1.10:8080"
	cases := []struct {
		name, target string
		header       []string
	}{
		{"rebound name", "http://evil.example:8080/api", []string{"Origin", "http://evil.example:8080"}},
		{"unlisted address", "http://192.168.1.20:8080/api", []string{"Origin", "http://192.168.1.20:8080"}},
		{"localhost without the option", "http://localhost:8080/api", []string{"Origin", "http://localhost:8080"}},
		{"https Origin to a plain request", self + "/api", []string{"Origin", "https://192.168.1.10:8080"}},
		{"http Origin to a TLS request", "https://192.168.1.10:8080/api", []string{"Origin", self}},
		{"another port", self + "/api", []string{"Origin", "http://192.168.1.10:9090"}},
		{"another listed host", self + "/api", []string{"Origin", "http://terminal.lan:8080"}},
		{"cross-site beside the own Origin", self + "/api", []string{"Sec-Fetch-Site", "cross-site", "Origin", self}},
		{"two Origin lines", self + "/api", []string{"Origin", self, "Origin", self}},
		{"Origin with a path", self + "/api", []string{"Origin", self + "/x"}},
		{"no Origin", self + "/api", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := hostsConfig(t, []string{"192.168.1.10:8080", "terminal.lan"})
			if serveGuarded(t, cfg, requestTo(http.MethodPost, tc.target, tc.header...)) {
				t.Error("the wrapped handler ran for a write that did not prove its origin")
			}
		})
	}
}

func TestCrossOriginNoSelfMatchWithoutAListedHost(t *testing.T) {
	empty, _ := httpserver.ParseHostEntries([]string{"", " "})
	configs := map[string]httpserver.CrossOriginConfig{
		"nil":             {EveryWrite: true},
		"listing nothing": {Hosts: empty, EveryWrite: true},
		"cookie check":    {CredentialCookies: []string{"session"}},
	}
	for name, cfg := range configs {
		t.Run(name, func(t *testing.T) {
			r := requestTo(http.MethodPost, "http://192.168.1.10:8080/api", "Cookie", "session=abc", "Origin", "http://192.168.1.10:8080")
			if serveGuarded(t, cfg, r) {
				t.Error("admitted the request's own origin with no host allowlist naming it")
			}
		})
	}
}

// TestCrossOriginSelfMatchIgnoresLoopbackExemption pins that the self-match
// reads only the policy's names: a loopback peer naming localhost passes
// WithLoopbackExempt's Allows but is not on the list.
func TestCrossOriginSelfMatchIgnoresLoopbackExemption(t *testing.T) {
	cfg := hostsConfig(t, []string{"192.168.1.10:8080"}, httpserver.WithLoopbackExempt(true))
	r := requestTo(http.MethodPost, "http://localhost:8080/api", "Origin", "http://localhost:8080")
	r.RemoteAddr = "127.0.0.1:41000"
	if !cfg.Hosts.Allows(r) {
		t.Fatal("the policy refuses the fixture, so the case proves nothing")
	}
	if serveGuarded(t, cfg, r) {
		t.Error("the self-match took the loopback exemption for a Host off the list")
	}
}

func TestCrossOriginReadsOriginsPerRequest(t *testing.T) {
	configured := []string{"https://old.example"}
	cfg := httpserver.CrossOriginConfig{
		Origins:           func() []string { return configured },
		CredentialCookies: []string{"session"},
	}
	ran := 0
	h := httpserver.CrossOrigin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran++ }), nil, cfg)
	send := func() int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, guardedRequest(http.MethodPost, "Cookie", "session=abc", "Origin", "https://new.example"))
		return rec.Code
	}
	if code := send(); code != http.StatusForbidden || ran != 0 {
		t.Fatalf("before the change: status = %d, ran = %d; want 403 and 0", code, ran)
	}
	configured = []string{"https://new.example"}
	if code := send(); code != http.StatusOK || ran != 1 {
		t.Errorf("after the change: status = %d, ran = %d; want 200 and 1", code, ran)
	}
}

func TestCrossOriginNilOriginsAdmitsSecFetchSiteAlone(t *testing.T) {
	cfg := httpserver.CrossOriginConfig{CredentialCookies: []string{"session"}}
	t.Run("same-origin", func(t *testing.T) {
		if !serveGuarded(t, cfg, guardedRequest(http.MethodPost, "Cookie", "session=abc", "Sec-Fetch-Site", "same-origin")) {
			t.Error("refused a same-origin write")
		}
	})
	t.Run("Origin alone", func(t *testing.T) {
		if serveGuarded(t, cfg, guardedRequest(http.MethodPost, "Cookie", "session=abc", "Origin", "https://example.com")) {
			t.Error("admitted an Origin with no configured origins")
		}
	})
}

func TestCrossOriginPanicsOnUnusableCredentialCookies(t *testing.T) {
	cases := map[string][]string{
		"nil":              nil,
		"empty":            {},
		"empty name":       {"session", ""},
		"padded name":      {" session"},
		"name with =":      {"a=b"},
		"name with ;":      {"a;b"},
		"name with a rune": {"s\u00e9ssion"},
	}
	for name, cookies := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("CrossOrigin(CredentialCookies: %q) did not panic", cookies)
				}
			}()
			httpserver.CrossOrigin(http.NotFoundHandler(), nil, httpserver.CrossOriginConfig{CredentialCookies: cookies})
		})
	}
}

func TestCrossOriginEveryWritePanicsOnlyOnBadCookieName(t *testing.T) {
	for name, cookies := range map[string][]string{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if v := recover(); v != nil {
					t.Errorf("CrossOrigin(EveryWrite, CredentialCookies: %q) panicked: %v", cookies, v)
				}
			}()
			httpserver.CrossOrigin(http.NotFoundHandler(), nil, httpserver.CrossOriginConfig{CredentialCookies: cookies, EveryWrite: true})
		})
	}
	t.Run("name with =", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("CrossOrigin(EveryWrite, CredentialCookies: a=b) did not panic")
			}
		}()
		httpserver.CrossOrigin(http.NotFoundHandler(), nil, httpserver.CrossOriginConfig{CredentialCookies: []string{"a=b"}, EveryWrite: true})
	})
}

func TestCrossOriginCopiesCredentialCookies(t *testing.T) {
	names := []string{"session"}
	h := httpserver.CrossOrigin(http.NotFoundHandler(), nil, httpserver.CrossOriginConfig{CredentialCookies: names})
	names[0] = "other"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, guardedRequest(http.MethodPost, "Cookie", "session=abc"))
	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403: changing the caller's slice changed the check", rec.Code)
	}
}

func TestCrossOriginCallsResponderOnRefusal(t *testing.T) {
	type call struct {
		status int
		code   errcode.Code
	}
	var calls []call
	errs := func(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
		calls = append(calls, call{status, code})
		httpserver.WriteError(w, r, status, code, msg)
	}
	h := httpserver.CrossOrigin(http.NotFoundHandler(), errs, sessionConfig())

	h.ServeHTTP(httptest.NewRecorder(), guardedRequest(http.MethodGet, "Cookie", "session=abc", "Sec-Fetch-Site", "cross-site"))
	if len(calls) != 0 {
		t.Fatalf("responder ran for an admitted GET: %v", calls)
	}
	h.ServeHTTP(httptest.NewRecorder(), guardedRequest(http.MethodPost, "Cookie", "session=abc", "Sec-Fetch-Site", "cross-site"))
	if len(calls) != 1 || calls[0] != (call{http.StatusForbidden, "cross_origin_refused"}) {
		t.Fatalf("responder calls = %v, want one 403 cross_origin_refused", calls)
	}
}
