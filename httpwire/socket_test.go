package httpwire_test

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

var errSignedOut = errors.New("signed out")

type (
	screenParams struct {
		ID label `json:"id"`
	}
	screenQuery struct {
		Rows port `json:"rows,omitempty"`
	}
	// screens is an app with one socket. Its guard ends an admission when out is
	// called, and counts what it holds where full is set.
	screens struct {
		fixtureGuard
		api      *httpwire.API
		srv      *httptest.Server
		log      *logSink
		serve    func(http.ResponseWriter, *http.Request)
		out      atomic.Pointer[context.CancelCauseFunc]
		held     atomic.Int32
		released atomic.Int32
		ended    atomic.Int32
		full     atomic.Bool
		ungated  bool
	}
	countingScreens struct{ *screens }
)

func (s *screens) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	switch {
	case r.Header.Get("Cookie") == "":
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "auth_required", Message: "sign in"}, `Cookie realm="fixture"`)
	case holds && s.full.Load():
		return httpwire.Refuse(httpwire.SessionPrincipal("s:a", hintA, nil), &httpwire.Error{Code: "held_limit", Message: "too many"}, "")
	}
	ctx, end := context.WithCancelCause(r.Context())
	s.out.Store(&end)
	return httpwire.Admitted(ctx, httpwire.SessionPrincipal("s:a", hintA, nil), "session").OnEnd(func() { s.ended.Add(1) })
}

func (countingScreens) CountsHolds() {}

func screenTable(t *testing.T) *httpwire.Table {
	t.Helper()
	return &httpwire.Table{
		Prefix: "/api", ClientVersion: true,
		Catalog: newCatalog(t, map[errcode.Code]httpwire.Spec{
			"auth_required":   {Status: http.StatusUnauthorized, Remediation: "Sign in.", NoEffect: true, PreLookup: true},
			"screen_gone":     {Status: http.StatusNotFound, Remediation: "Read the screens.", NoEffect: true},
			"screen_starting": {Status: http.StatusServiceUnavailable, Remediation: "Wait.", NoEffect: true, RetryAfter: 2 * time.Second},
		}),
		Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}},
		Endpoints: []httpwire.Endpoint{{
			Name: "screens.open", Method: http.MethodGet, Path: "/screens/{id}/open", Kind: httpwire.Socket, Summary: "Open a screen", Description: "Opens a screen.",
			Params: reflect.TypeFor[screenParams](), Query: reflect.TypeFor[screenQuery](),
			Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}},
			Codes:  []errcode.Code{"screen_gone", "screen_starting"}, Reasons: map[errcode.Code]httpwire.ReasonSet{"screen_gone": {Listed: []string{"closed"}}},
		}},
	}
}

func screenCodes(httpwire.Access) []errcode.Code { return []errcode.Code{"auth_required"} }

func (*screens) Codes(a httpwire.Access) []errcode.Code { return screenCodes(a) }

func newScreens(t *testing.T, guard func(*screens) httpwire.Guard, opts ...httpwire.Option) *screens {
	t.Helper()
	s := &screens{log: &logSink{}}
	s.serve = func(w http.ResponseWriter, r *http.Request) { echo(t, w, r) }
	may := func(_ context.Context, c httpwire.Call[screenParams, screenQuery, noB, noH]) error {
		switch c.Params.ID {
		case "gone":
			return &httpwire.Error{Code: "screen_gone", Message: "no such screen", Reason: "closed"}
		case "starting":
			return &httpwire.Error{Code: "screen_starting", Message: "wait"}
		}
		return nil
	}
	api, err := httpwire.New(described(screenTable(t)), []httpwire.Binding{
		httpwire.BindSocket("screens.open", may, func(w http.ResponseWriter, r *http.Request, _ httpwire.Call[screenParams, screenQuery, noB, noH]) {
			s.serve(w, r)
		}),
	}, append([]httpwire.Option{
		httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(guard(s)), httpwire.WithLogger(slog.New(s.log)),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:a" }),
		httpwire.WithClientFloor(httpwire.ClientFloor{Below: func(v string) bool { return v == "0" }, Message: "newer", Required: func(*http.Request) bool { return true }}),
	}, append([]httpwire.Option{httpwire.WithHold(s.hold)}, opts...)...)...)
	if err != nil {
		t.Fatal(err)
	}
	s.api = api
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.ungated {
			api.ServeHTTP(w, r)
			return
		}
		gateHandler(api).ServeHTTP(w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *screens) hold(*http.Request) (func(), *httpwire.Error) {
	s.held.Add(1)
	return func() { s.released.Add(1) }, nil
}

func screensAlone(s *screens) httpwire.Guard     { return s }
func screensThatCount(s *screens) httpwire.Guard { return countingScreens{s} }

// take does what a WebSocket library does with w, but for the frames.
func take(t *testing.T, w http.ResponseWriter) (net.Conn, *bufio.ReadWriter) {
	t.Helper()
	w.Header().Set("Upgrade", "websocket")
	w.Header().Set("Connection", "Upgrade")
	w.WriteHeader(http.StatusSwitchingProtocols)
	h, ok := w.(http.Hijacker)
	if !ok {
		t.Error("the writer of a socket is no Hijacker")
		return nil, nil
	}
	c, rw, err := h.Hijack()
	if err != nil {
		t.Errorf("Hijack: %v", err)
	}
	return c, rw
}

func echo(t *testing.T, w http.ResponseWriter, r *http.Request) {
	c, rw := take(t, w)
	stop := context.AfterFunc(r.Context(), func() {
		fmt.Fprintf(c, "bye: %v\n", context.Cause(r.Context()))
		c.Close()
	})
	defer stop()
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		fmt.Fprint(c, "you said "+line)
	}
}

const ownAccount = "?" + httpwire.AccountParam + "=" + hintA

// heard is what came back over a connection: the answer's code where it is a
// refusal, and all that follows a 101 in in.
type heard struct {
	net.Conn
	in     *bufio.Reader
	header http.Header
	code   errcode.Code
	status int
}

// ask sends one request over a connection of its own.
func (s *screens) ask(t *testing.T, method, target string, header ...string) *heard {
	t.Helper()
	c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", s.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: example.com\r\n", method, target)
	for i := 0; i < len(header); i += 2 {
		fmt.Fprintf(c, "%s: %s\r\n", header[i], header[i+1])
	}
	fmt.Fprint(c, "\r\n")
	h := &heard{Conn: c, in: bufio.NewReader(c)}
	res, err := http.ReadResponse(h.in, &http.Request{Method: method, URL: &url.URL{}})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	h.status, h.header = res.StatusCode, res.Header
	if h.status != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(res.Body)
		if env, err := httpwire.DecodeEnvelope(b); err == nil {
			h.code = env.Code
		}
	}
	return h
}

// handshake is RFC 6455 section 1.3's.
var handshake = []string{"Connection", "keep-alive, Upgrade", "Upgrade", "websocket", "Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "sentinelsentinelsentiA=="}

func (s *screens) dial(t *testing.T, target string, header ...string) *heard {
	t.Helper()
	return s.ask(t, http.MethodGet, target, append(slices.Clone(handshake), header...)...)
}

func (h *heard) line() string {
	line, _ := h.in.ReadString('\n')
	return line
}

// What refuses the socket is what its check says, in the same words.
func TestASocketAndItsCheckRefuseAlike(t *testing.T) {
	s := newScreens(t, screensAlone)
	const cookie = "sid=a"
	for name, tc := range map[string]struct {
		target, cookie string
		account        string
		full           bool
		want           errcode.Code
		wait           string
	}{
		"it opens":                {target: "/api/screens/a/open", cookie: cookie},
		"with a query":            {target: "/api/screens/a/open?rows=24", cookie: cookie},
		"no sign-in":              {target: "/api/screens/a/open", want: "auth_required"},
		"another signed in since": {target: "/api/screens/a/open", cookie: cookie, account: hintBert, want: "account_mismatch"},
		"a query with a bad sign": {target: "/api/screens/a/open?rows=%zz", cookie: cookie, want: "bad_query"},
		"the app's own no":        {target: "/api/screens/gone/open", cookie: cookie, want: "screen_gone"},
		"the app's own not yet":   {target: "/api/screens/starting/open", cookie: cookie, want: "screen_starting", wait: "2"},
		"a wrong query":           {target: "/api/screens/a/open?rows=many", cookie: cookie, want: "bad_query"},
		"a query nobody takes":    {target: "/api/screens/a/open?cols=8", cookie: cookie, want: "bad_query"},
		"no place left":           {target: "/api/screens/a/open", cookie: cookie, full: true, want: "held_limit", wait: "1"},
		"a path that is too long": {target: "/api/screens/" + strings.Repeat("a", 300) + "/open", cookie: cookie, want: "invalid_path"},
	} {
		t.Run(name, func(t *testing.T) {
			s.full.Store(tc.full)
			defer s.full.Store(false)
			head := []string{}
			if tc.cookie != "" {
				head = append(head, "Cookie", tc.cookie)
			}
			path, query, _ := strings.Cut(tc.target, "?")
			sep := "?"
			if query != "" {
				sep = "?" + query + "&"
			}
			open := s.dial(t, path+sep+httpwire.AccountParam+"="+cmp.Or(tc.account, hintA), head...)
			said := s.ask(t, http.MethodGet, path+"/check"+strings.TrimSuffix("?"+query, "?"), append(head, "Client-Version", "2", "Account-Expect", `"`+cmp.Or(tc.account, hintA)+`"`)...)
			if tc.want == "" {
				if open.status != http.StatusSwitchingProtocols || said.status != http.StatusNoContent {
					t.Errorf("the socket answers %d and its check %d, want 101 and 204", open.status, said.status)
				}
				return
			}
			a, b := open.code, said.code
			if a != tc.want || b != tc.want || open.status != said.status {
				t.Errorf("the socket answers %d %s and its check %d %s, want %s from both", open.status, a, said.status, b, tc.want)
			}
			if w1, w2 := open.header.Get("Retry-After"), said.header.Get("Retry-After"); w1 != tc.wait || w2 != tc.wait {
				t.Errorf("Retry-After %q and %q, want %q", w1, w2, tc.wait)
			}
		})
	}
}

// A page names its account in the address, since it can set no header.
func TestASocketIsOfTheAccountThePageMeans(t *testing.T) {
	s := newScreens(t, screensThatCount)
	for name, tc := range map[string]struct {
		query string
		want  int
	}{
		"its own":       {ownAccount, http.StatusSwitchingProtocols},
		"another":       {"?" + httpwire.AccountParam + "=" + hintBert, http.StatusConflict},
		"none":          {"", http.StatusConflict},
		"two":           {ownAccount + "&" + httpwire.AccountParam + "=" + hintBert, http.StatusConflict},
		"one in quotes": {"?" + httpwire.AccountParam + "=%22" + hintA + "%22", http.StatusConflict},
	} {
		res := s.dial(t, "/api/screens/a/open"+tc.query, "Cookie", "sid=a")
		if res.status != tc.want {
			t.Errorf("%s: %d, want %d", name, res.status, tc.want)
		}
	}
	if res := s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a", "Account-Expect", `"`+hintBert+`"`); res.code != "account_mismatch" {
		t.Errorf("one account in the address and another in the header: %d %s, want account_mismatch", res.status, res.code)
	}
	if res := s.ask(t, http.MethodGet, "/api/screens/a/open/check", "Cookie", "sid=a", "Client-Version", "2"); res.code != "account_mismatch" {
		t.Errorf("a check that names no account: %d %s, want account_mismatch", res.status, res.code)
	}
}

func TestWhatOpensNoSocket(t *testing.T) {
	s := newScreens(t, screensThatCount)
	for name, tc := range map[string]struct {
		method string
		header []string
		want   errcode.Code
	}{
		"a plain read":              {http.MethodGet, nil, "websocket_required"},
		"another protocol":          {http.MethodGet, []string{"Connection", "Upgrade, HTTP2-Settings", "Upgrade", "h2c"}, "websocket_required"},
		"no word of the connection": {http.MethodGet, []string{"Upgrade", "websocket"}, "websocket_required"},
		"no key":                    {http.MethodGet, handshake[:6], "websocket_required"},
		"a key that is none":        {http.MethodGet, append(slices.Clone(handshake[:6]), "Sec-WebSocket-Key", "abc"), "websocket_required"},
		"two keys":                  {http.MethodGet, append(slices.Clone(handshake), handshake[6:]...), "websocket_required"},
		"an older version":          {http.MethodGet, append(slices.Clone(handshake[:4]), "Sec-WebSocket-Version", "8", "Sec-WebSocket-Key", handshake[7]), "websocket_required"},
		"a write":                   {http.MethodPost, []string{"Connection", "Upgrade", "Upgrade", "websocket", "Client-Version", "2"}, "method_not_allowed"},
	} {
		res := s.ask(t, tc.method, "/api/screens/a/open"+ownAccount, append([]string{"Cookie", "sid=a"}, tc.header...)...)
		if got := res.code; got != tc.want {
			t.Errorf("%s: %d %s, want %s", name, res.status, got, tc.want)
		}
		if tc.want == "websocket_required" && (res.header.Get("Upgrade") != "websocket" || res.header.Get("Sec-WebSocket-Version") != "13" || res.status != http.StatusUpgradeRequired) {
			t.Errorf("%s: %d with Upgrade %q and version %q, want 426, websocket and 13", name, res.status, res.header.Get("Upgrade"), res.header.Get("Sec-WebSocket-Version"))
		}
	}
	if res := s.ask(t, http.MethodHead, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a", "Client-Version", "2"); res.status != http.StatusMethodNotAllowed {
		t.Errorf("HEAD: %d, want 405", res.status)
	}
	s.ungated = true
	if res := s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a"); res.code != "internal_not_run" || !strings.Contains(strings.Join(s.log.all(), "\n"), "httpwire.gate.missing") {
		t.Errorf("behind no gate: %d, log %s", res.status, strings.Join(s.log.all(), "\n"))
	}
}

// An answer over HTTP/2 that carries Upgrade or Connection is malformed (RFC
// 9113 section 8.2.2), and curl gives it to nobody.
func TestOverHTTP2TheRefusalOfASocketIsReadable(t *testing.T) {
	s := newScreens(t, screensThatCount)
	srv := httptest.NewUnstartedServer(gateHandler(s.api))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/screens/a/open"+ownAccount, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "example.com"
	req.Header.Set("Cookie", "sid=a")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	env, err := httpwire.DecodeEnvelope(b)
	if res.ProtoMajor != 2 || err != nil || env.Code != "websocket_required" || res.Header.Get("Upgrade") != "" || res.Header.Get("Connection") != "" {
		t.Errorf("%s %d %v %s, want websocket_required over HTTP/2 with no connection field", res.Proto, res.StatusCode, res.Header, b)
	}
}

// The connection lives as long as the sign-in, and hears why it ends.
func TestASocketEndsWithTheSignIn(t *testing.T) {
	s := newScreens(t, screensThatCount)
	c := s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a")
	if c.status != http.StatusSwitchingProtocols || c.header.Get("Wire-Version") != "" {
		t.Fatalf("%d %v", c.status, c.header)
	}
	fmt.Fprint(c, "hello\n")
	if line := c.line(); line != "you said hello\n" {
		t.Fatalf("read %q", line)
	}
	(*s.out.Load())(errSignedOut)
	line := c.line()
	if _, end := c.in.ReadByte(); line != "bye: signed out\n" || !errors.Is(end, io.EOF) {
		t.Errorf("after the sign-out the page hears %q, and then %v", line, end)
	}
}

// However the app's function ends, its place comes back and no page is left
// with a connection that nobody serves.
func TestHowASocketsFunctionEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		serve  func(*testing.T, http.ResponseWriter)
		status int
		code   errcode.Code
		log    string
	}{
		"it returns":                    {func(t *testing.T, w http.ResponseWriter) { take(t, w) }, http.StatusSwitchingProtocols, "", ""},
		"it panics":                     {func(t *testing.T, w http.ResponseWriter) { take(t, w); panic("boom") }, http.StatusSwitchingProtocols, "", "httpwire.socket.panicked"},
		"it panics before":              {func(*testing.T, http.ResponseWriter) { panic("boom") }, http.StatusInternalServerError, "internal_error", "httpwire.handler.panicked "},
		"it takes nothing":              {func(*testing.T, http.ResponseWriter) {}, http.StatusInternalServerError, "internal_error", "httpwire.socket.not_taken"},
		"its library refuses by itself": {func(_ *testing.T, w http.ResponseWriter) { http.Error(w, "no", http.StatusForbidden) }, http.StatusForbidden, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScreens(t, screensAlone)
			s.serve = func(w http.ResponseWriter, _ *http.Request) { tc.serve(t, w) }
			c := s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a")
			if c.status != tc.status || c.code != tc.code {
				t.Fatalf("%d %s, want %d %s", c.status, c.code, tc.status, tc.code)
			}
			if tc.status == http.StatusSwitchingProtocols {
				if b, err := c.in.ReadByte(); !errors.Is(err, io.EOF) {
					t.Errorf("read %q and %v from a connection that nobody serves, want its end", b, err)
				}
			}
			if err := s.api.Shutdown(t.Context()); err != nil { // it waits for the function's end
				t.Fatal(err)
			}
			if s.held.Load() != 1 || s.released.Load() != 1 || s.ended.Load() != 1 {
				t.Errorf("%d places taken, %d given back and %d ends for the guard, want one of each", s.held.Load(), s.released.Load(), s.ended.Load())
			}
			if tc.log != "" && !strings.Contains(strings.Join(s.log.all(), "\n"), tc.log) {
				t.Errorf("the log says %s, want %q", strings.Join(s.log.all(), "\n"), tc.log)
			}
			if tc.log == "" && strings.Join(s.log.all(), "\n") != "" {
				t.Errorf("the log says %s, want nothing", strings.Join(s.log.all(), "\n"))
			}
		})
	}
}

// A socket keeps its place until its function has returned, however long after
// the page is gone.
func TestASocketKeepsItsPlaceWhileItsFunctionRuns(t *testing.T) {
	s := newScreens(t, screensAlone)
	gone, back := make(chan struct{}), make(chan struct{})
	s.serve = func(w http.ResponseWriter, _ *http.Request) {
		c, _ := take(t, w)
		_, _ = c.Read(make([]byte, 1))
		close(gone)
		<-back
	}
	c := s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a")
	_ = c.Close()
	<-gone
	if e, r := s.ended.Load(), s.released.Load(); e != 0 || r != 0 {
		t.Errorf("%d ends and %d places given back while the function runs, want none", e, r)
	}
	close(back)
	if err := s.api.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e, r := s.ended.Load(), s.released.Load(); e != 1 || r != 1 {
		t.Errorf("%d ends and %d places given back, want one of each", e, r)
	}
}

func TestShutdownEndsTheSockets(t *testing.T) {
	s := newScreens(t, screensThatCount)
	if err := s.api.Shutdown(t.Context()); err != nil {
		t.Errorf("with none open: %v", err)
	}
	s = newScreens(t, screensThatCount)
	c := s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a")
	if err := s.api.Shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown = %v", err)
	}
	if line := c.line(); line != "bye: "+http.ErrServerClosed.Error()+"\n" {
		t.Errorf("the page hears %q", line)
	}
	c = s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a")
	if line := c.line(); !strings.HasPrefix(line, "bye: ") {
		t.Errorf("a socket after Shutdown hears %q, want its end", line)
	}
	stuck := make(chan struct{})
	s = newScreens(t, screensThatCount)
	s.serve = func(w http.ResponseWriter, _ *http.Request) { take(t, w); <-stuck }
	s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a")
	ctx, end := context.WithCancelCause(t.Context())
	end(errSignedOut)
	if err := s.api.Shutdown(ctx); !errors.Is(err, errSignedOut) {
		t.Errorf("Shutdown past its time = %v, want the cause", err)
	}
	close(stuck)
}

func TestDeriveRefusesAnotherScopeOnASocket(t *testing.T) {
	tb := screenTable(t)
	tb.Endpoints[0].Access.Scope, tb.Endpoints[0].Access.Or = "type", []string{"read"}
	if _, err := httpwire.Derive(described(tb), nil); err == nil || !strings.Contains(err.Error(), `row "screens.open": Access.Or is set only on a read`) {
		t.Errorf("Derive = %v", err)
	}
}

func TestDeriveMakesTheCheckOfASocket(t *testing.T) {
	d, err := httpwire.Derive(described(screenTable(t)), screenCodes)
	if err != nil {
		t.Fatal(err)
	}
	open, check := row(d, "screens.open"), row(d, "screens.open.check")
	switch {
	case check == nil:
		t.Fatal("Derive made no screens.open.check")
	case open.Status != http.StatusSwitchingProtocols || !open.Access.Passive || !check.Access.Passive || check.Checks != "screens.open" || check.Path != "/screens/{id}/open/check" || check.Status != http.StatusNoContent:
		t.Errorf("the socket is %+v and its check %+v", open, check)
	case !slices.Contains(open.Errors, "websocket_required") || slices.Contains(check.Errors, "websocket_required") || len(check.Reasons) != 1:
		t.Errorf("the codes are %v and %v", open.Errors, check.Errors)
	}
	for _, code := range []errcode.Code{"held_limit", "screen_gone", "bad_query", "account_mismatch"} {
		if !slices.Contains(open.Errors, code) || !slices.Contains(check.Errors, code) {
			t.Errorf("%s stands in %v and %v, want both", code, open.Errors, check.Errors)
		}
	}
	for name, tc := range map[string]struct {
		edit func(*httpwire.Endpoint)
		want string
	}{
		"a write":        {func(ep *httpwire.Endpoint) { ep.Method = http.MethodPost }, "a Socket row is a GET"},
		"headers":        {func(ep *httpwire.Endpoint) { ep.Headers = reflect.TypeFor[struct{}]() }, "a Socket row takes no Headers"},
		"an answer":      {func(ep *httpwire.Endpoint) { ep.Response = reflect.TypeFor[job]() }, "a Socket row sets no Response"},
		"another status": {func(ep *httpwire.Endpoint) { ep.Status = http.StatusOK }, "is not 101"},
		"two of them":    {func(ep *httpwire.Endpoint) { ep.Successes = []httpwire.Success{{Status: http.StatusNoContent}} }, "is not 101"},
		"a key":          {func(ep *httpwire.Endpoint) { ep.Keyed = true }, "Keyed"},
		"Held":           {func(ep *httpwire.Endpoint) { ep.Held = true }, "a Held row is a JSON row"},
		"a sign-in":      {func(ep *httpwire.Endpoint) { ep.SetsCredential = true }, "SetsCredential is set only on"},
		"the account's name in its query": {func(ep *httpwire.Endpoint) {
			ep.Query = reflect.TypeFor[struct {
				Account label `json:"account_expect,omitempty"`
			}]()
		}, "Query has a field account_expect"},
	} {
		tb := screenTable(t)
		tc.edit(&tb.Endpoints[0])
		if _, err := httpwire.Derive(described(tb), screenCodes); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Derive = %v, want %q", name, err, tc.want)
		}
	}
	public := screenTable(t)
	public.Endpoints[0].Access = httpwire.Access{Class: httpwire.Public}
	public.Schemes = nil
	if d, err := httpwire.Derive(described(public), nil); err != nil || row(d, "screens.open").Access.Passive {
		t.Errorf("a socket for everybody: %v", err)
	}
}

func TestNewWantsAPlaceForEachSocket(t *testing.T) {
	bind := []httpwire.Binding{httpwire.BindSocket("screens.open",
		func(context.Context, httpwire.Call[screenParams, screenQuery, noB, noH]) error { return nil },
		func(http.ResponseWriter, *http.Request, httpwire.Call[screenParams, screenQuery, noB, noH]) {})}
	opts := func(g httpwire.Guard) []httpwire.Option {
		return []httpwire.Option{
			httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(g), httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u" }),
			httpwire.WithClientFloor(httpwire.ClientFloor{Below: func(string) bool { return false }, Message: "newer"}),
		}
	}
	s := &screens{}
	if _, err := httpwire.New(described(screenTable(t)), bind, opts(s)...); err == nil || !strings.Contains(err.Error(), `a Socket row needs WithHold, or a guard that counts what it holds`) {
		t.Errorf("New with nobody who counts = %v", err)
	}
	if _, err := httpwire.New(described(screenTable(t)), bind, opts(countingScreens{s})...); err != nil {
		t.Errorf("New with a guard that counts = %v", err)
	}
	own := append(slices.Clone(bind), httpwire.Bind("screens.open.check", func(context.Context, httpwire.Call[screenParams, screenQuery, noB, noH]) (httpwire.None, error) {
		return httpwire.None{}, nil
	}))
	if _, err := httpwire.New(described(screenTable(t)), own, opts(countingScreens{s})...); err == nil || !strings.Contains(err.Error(), `binding "screens.open.check": the check of a Socket row`) {
		t.Errorf("New with a check of the app's own = %v", err)
	}
	none := []httpwire.Binding{httpwire.BindSocket[screenParams, screenQuery]("screens.open", nil, nil)}
	if _, err := httpwire.New(described(screenTable(t)), none, opts(countingScreens{s})...); err == nil || !strings.Contains(err.Error(), "nil handler") {
		t.Errorf("New with no functions = %v", err)
	}
	if _, err := httpwire.New(described(screenTable(t)), nil, opts(countingScreens{s})...); err == nil || !strings.Contains(err.Error(), `row "screens.open" has no binding`) || strings.Contains(err.Error(), "open.check") {
		t.Errorf("New with no binding = %v, want the socket named alone", err)
	}
}

// A guard that counts refuses past its cap, on a live stream too.
func TestAGuardRefusesAHeldRowWithHeldLimit(t *testing.T) {
	s := newScreens(t, screensThatCount)
	s.full.Store(true)
	open := s.dial(t, "/api/screens/a/open"+ownAccount, "Cookie", "sid=a")
	said := s.ask(t, http.MethodGet, "/api/screens/a/open/check", "Cookie", "sid=a", "Client-Version", "2", "Account-Expect", `"`+hintA+`"`)
	if a, b := open.code, said.code; a != "held_limit" || b != "held_limit" || cmp.Or(open.header.Get("Retry-After"), "none") == "none" {
		t.Errorf("the socket answers %s and its check %s, want held_limit with a wait", a, b)
	}
}
