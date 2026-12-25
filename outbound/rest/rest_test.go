package rest

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
	"github.com/cplieger/go/outbound/site"
)

func TestAddress(t *testing.T) {
	for address, want := range map[string]string{
		"http://192.0.2.10:8181":               "",
		" https://media.example/jellyfin/ ":    "",
		"192.0.2.10:8181":                      "must begin with",
		"media.example":                        "must begin with",
		"ftp://media.example":                  "must begin with",
		"http://":                              "names no host",
		"http://ann:hunter2@media.example":     "a user or a password",
		"http://media.example/?apikey=hunter2": "before a ?",
		"http://media.example/%zz":             "must begin with",
	} {
		_, err := New(address, http.DefaultClient, nil)
		if want == "" && err != nil || want != "" && (!errors.Is(err, ErrAddress) || !strings.Contains(err.Error(), want)) {
			t.Errorf("New(%q) = %v, want %q", address, err, want)
		}
		if err != nil && (strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "media.example")) {
			t.Errorf("New(%q) = %v, and that repeats the address", address, err)
		}
	}
}

func TestUnencrypted(t *testing.T) {
	for address, want := range map[string]bool{
		"http://192.0.2.10": true, "http://plex.home.example": true, "http://[2001:db8::1]": true,
		"https://192.0.2.10": false, "http://localhost:80": false, "http://127.0.0.1": false, "http://[::ffff:127.0.0.1]": false, "http://plex:32400": false,
	} {
		s, err := New(address, http.DefaultClient, nil)
		if err != nil || s.Unencrypted() != want {
			t.Errorf("Unencrypted of %s: want %v, %v", address, want, err)
		}
	}
}

// service is a Service on a server that answers with h, quick to try again.
func service(t *testing.T, h http.HandlerFunc) *Service {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	s, err := New(srv.URL+"/base/", srv.Client(), func(r *http.Request) { r.Header.Set("X-Key", "hunter2") })
	if err != nil {
		t.Fatal(err)
	}
	s.Retry = []httpclient.Option{httpclient.WithBaseDelay(time.Millisecond)}
	return s
}

func TestDo(t *testing.T) {
	s := service(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, `{"saw": %q}`, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery+" "+r.Header.Get("X-Key")+" "+r.Header.Get("Content-Type")+" "+string(body))
	})
	for want, r := range map[string]Request{
		"GET /base/items? hunter2  ":                                {Route: "/items"},
		"GET /base/items/a%2Fb%20c/x?q=1 hunter2  ":                 {Route: "/items/{id}/{part}", Path: []string{"a/b c", "x"}, Query: url.Values{"q": {"1"}}},
		"GET /base/items?file=%2Fa%20b%2Bc%26d hunter2  ":           {Route: "/items", Query: url.Values{"file": {"/a b+c&d"}}},
		`PUT /base/items/7? hunter2 application/json {"name":"Bo"}`: {Method: "PUT", Route: "/items/{id}", Path: []string{"7"}, Body: map[string]string{"name": "Bo"}},
	} {
		var out struct{ Saw string }
		if err := s.Do(t.Context(), r, &out); err != nil || out.Saw != want {
			t.Errorf("Do(%v) saw %q, %v; want %q", r, out.Saw, err, want)
		}
	}
	var raw []byte
	if err := s.Do(t.Context(), Request{Method: "POST", Route: "/form", Body: url.Values{"a": {"b c"}}}, &raw); err != nil || !strings.Contains(string(raw), `application/x-www-form-urlencoded a=b+c`) {
		t.Errorf("a form, the answer as bytes = %q, %v", raw, err)
	}
	if err := s.Do(t.Context(), Request{Route: "/long", Max: 5}, &raw); !strings.Contains(fmt.Sprint(err), "exceed") {
		t.Errorf("an answer longer than the request allows = %v", err)
	}
	for _, r := range []Request{
		{Route: "/items/{id}"},
		{Route: "/items/{id}", Path: []string{""}},
		{Route: "/items/{id}", Path: []string{".."}},
		{Route: "/items/{id", Path: []string{"7"}},
		{Route: "/items", Path: []string{"7"}},
		{Route: "items"},
	} {
		if err := s.Do(t.Context(), r, nil); !errors.Is(err, ErrNotSent) {
			t.Errorf("Do(%v) = %v, want that nothing was sent", r, err)
		}
	}
}

// A read is tried again, also after a body that broke off; a write is not.
func TestTries(t *testing.T) {
	var calls atomic.Int32
	s := service(t, func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.Header().Set("Content-Length", "50")
			fmt.Fprint(w, `{"n": `)
		default:
			fmt.Fprint(w, `{"n": 3}`)
		}
	})
	var out struct{ N int }
	if err := s.Do(t.Context(), Request{Route: "/n"}, &out); err != nil || out.N != 3 || calls.Load() != 3 {
		t.Errorf("a read = %v, %d after %d calls; want 3 after 3", err, out.N, calls.Load())
	}
	for _, r := range []Request{{Method: "POST", Route: "/n"}, {Route: "/n", Once: true}} {
		calls.Store(0)
		status, ok := errors.AsType[*httpclient.StatusError](s.Do(t.Context(), r, nil))
		if !ok || status.Code != http.StatusServiceUnavailable || calls.Load() != 1 {
			t.Errorf("%v: %v after %d calls, want the 503 after one", r, status, calls.Load())
		}
	}
}

// Go sends a GET again when a kept connection breaks before the answer. With
// Once it does not.
func TestOnce(t *testing.T) {
	for once, want := range map[bool]int32{true: 1, false: 2} {
		var writes atomic.Int32
		s := service(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/write") && writes.Add(1) == 1 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
				return
			}
			fmt.Fprint(w, `{}`)
		})
		s.Retry = append(s.Retry, httpclient.WithMaxAttempts(1))
		if err := s.Do(t.Context(), Request{Route: "/first"}, nil); err != nil { // the connection to keep
			t.Fatal(err)
		}
		err := s.Do(t.Context(), Request{Route: "/write", Once: once}, nil)
		if writes.Load() != want || (err != nil) != once {
			t.Errorf("once %v: the server was asked %d times, %v; want %d", once, writes.Load(), err, want)
		}
	}
}

// What went wrong is said without a word of the answer, a value or the key.
func TestErrors(t *testing.T) {
	type answer struct {
		List []struct {
			Year int `json:"year"`
			Tags map[string]int
		}
	}
	tests := []struct {
		name, answer string
		status       int
		field, want  string
	}{
		{name: "refused", status: 401, answer: `{"error": "hunter2 is wrong"}`, want: "HTTP 401"},
		{name: "a login page", answer: `<!doctype html><title>hunter2</title>`, want: "is no JSON; is the address right?"},
		{name: "nothing", answer: " \n", want: "is empty"},
		{name: "a wrong field", answer: `{"list": [{"year": 1}, {"year": "hunter2"}]}`, field: "/List/[]/year", want: "at /List/[]/year: it has a text, wanted is int"},
		{name: "a name of its own", answer: `{"list": [{"tags": {"hunter2": "x"}}]}`, field: "/List/[]/Tags/...", want: "at /List/[]/Tags/...: it has a text"},
		{name: "another shape", answer: `["hunter2"]`, want: "it has a list, wanted is struct"},
		{name: "too long", answer: `{"list": [` + strings.Repeat(" ", 2000) + `]}`, want: "exceed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := service(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(max(tt.status, 200))
				fmt.Fprint(w, tt.answer)
			})
			s.Max = 1000
			var out answer
			err := s.Do(t.Context(), Request{Route: "/shows/{id}", Path: []string{"hunter2"}, Query: url.Values{"q": {"hunter2"}}}, &out)
			if err == nil || !strings.HasPrefix(err.Error(), "GET /shows/{id}: ") || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("Do = %v, want the route, %q and nothing of the answer", err, tt.want)
			}
			if e, ok := errors.AsType[*AnswerError](err); ok && e.Field != tt.field || !ok && tt.field != "" {
				t.Errorf("Do = %v, want an AnswerError at %q", err, tt.field)
			}
		})
	}
	s := service(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	if err := s.Do(t.Context(), Request{Route: "/shows/{id}", Path: []string{"hunter2"}}, nil); err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("Do on a broken connection = %v, want it without the address", err)
	}
}

// Whoever sends something once must know whether it can have arrived.
func TestNotSent(t *testing.T) {
	refusedFirst := true
	busy := service(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	busy.reads.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if refusedFirst {
			refusedFirst = false
			return http.DefaultTransport.RoundTrip(r)
		}
		return nil, errors.New("not now")
	})
	broken := service(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	gone := httptest.NewServer(nil)
	gone.Close()
	away, err := New(gone.URL, httpclient.New(time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	held, err := New(gone.URL, &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, &site.Error{} })}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		s      *Service
		method string
		want   bool
	}{
		"nobody there": {away, "POST", true}, "held back by site": {held, "POST", true},
		"a transport that tells nothing, an answer": {mute(answer503), "POST", false}, "and an error": {mute(func(*http.Request) (*http.Response, error) { return nil, errors.New("gone") }), "POST", false}, "broken off": {broken, "POST", false},
		"answered at the first try, held back at the second": {busy, "GET", false},
	} {
		err := tt.s.Do(t.Context(), Request{Method: tt.method, Route: "/grab"}, nil)
		if err == nil || errors.Is(err, ErrNotSent) != tt.want {
			t.Errorf("%s: %v; want not sent %v", name, err, tt.want)
		}
		if name == "nobody there" && httpclient.CauseOf(err) != httpclient.CauseRefused {
			t.Errorf("%s: the cause is %v, want refused", name, httpclient.CauseOf(err))
		}
	}
}

// mute is a service over a transport that says nothing of its connections.
func mute(f roundTrip) *Service {
	s, err := New("http://mute.example", &http.Client{Transport: f}, nil)
	if err != nil {
		panic(err)
	}
	return s
}

func answer503(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Header: http.Header{}}, nil
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A read follows a redirect within its server, a request that goes once none,
// and the key never leaves the server.
func TestRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	var arrived atomic.Int32
	s := service(t, func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/base") {
		case "/here":
			http.Redirect(w, r, "/base/new", http.StatusTemporaryRedirect)
		case "/neighbor":
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		case "/sneaky":
			w.Header().Set("Location", "/base/%2e%2e/other")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/away":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		default:
			arrived.Add(1)
			fmt.Fprint(w, `{}`)
		}
	})
	if err := s.Do(t.Context(), Request{Route: "/here"}, nil); err != nil || arrived.Load() != 1 {
		t.Errorf("a read sent on within the server = %v, arrived %d times", err, arrived.Load())
	}
	for _, r := range []Request{{Route: "/neighbor"}, {Route: "/sneaky"}, {Route: "/away"}, {Method: "POST", Route: "/away"}, {Method: "POST", Route: "/here"}, {Route: "/here", Once: true}} {
		if err := s.Do(t.Context(), r, nil); err == nil || strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("%v = %v, want it refused, without an address", r, err)
		}
	}
	if arrived.Load() != 1 || elsewhere.Load() != 0 {
		t.Errorf("sent on %d times within the server and %d times elsewhere, want 1 and 0", arrived.Load(), elsewhere.Load())
	}
}

// The end of one try by the client's own limit is not the end of the read.
func TestSlowTry(t *testing.T) {
	var calls atomic.Int32
	s := service(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{}`)
	})
	s.reads.Timeout = 100 * time.Millisecond
	if err := s.Do(t.Context(), Request{Route: "/slow"}, nil); err != nil || calls.Load() != 2 {
		t.Errorf("Do = %v after %d calls, want it done at the second", err, calls.Load())
	}
}

func TestSaid(t *testing.T) {
	s := service(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotAcceptable)
		fmt.Fprint(w, "used up "+strings.Repeat("x", 9000))
	})
	err := s.Do(t.Context(), Request{Route: "/download"}, nil)
	refused, ok := errors.AsType[*RefusedError](err)
	status, isStatus := errors.AsType[*httpclient.StatusError](err)
	if !ok || !isStatus || status.Code != http.StatusNotAcceptable || len(refused.Said()) != maxSaid || !strings.HasPrefix(string(refused.Said()), "used up") || strings.Contains(err.Error(), "used up") {
		t.Errorf("Do = %v, want the status, and what was said only on request", err)
	}
}

// A server that answers with an open line instead of an answer holds nobody up.
func TestUpgradeNobodyAskedFor(t *testing.T) {
	s := service(t, func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		fmt.Fprint(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: other\r\n\r\n")
		_, _ = io.Copy(io.Discard, conn) // open until the other side closes it
		_ = conn.Close()
	})
	over := make(chan error, 1)
	go func() { over <- s.Do(t.Context(), Request{Route: "/x"}, nil) }()
	select {
	case err := <-over:
		if err == nil || !strings.Contains(err.Error(), "HTTP 101") {
			t.Errorf("Do = %v, want the status", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Do waits for a server that keeps the line open")
	}
}

// A library's own judgement is the same kind of error as this package's.
func TestNewAnswerError(t *testing.T) {
	for want, e := range map[string]*AnswerError{
		"the answer does not fit at /Items/[]/Path: it is missing": NewAnswerError("/Items/[]/Path", "it is missing"),
		"the answer does not fit: it has no count":                 NewAnswerError("", "it has no count"),
	} {
		err := fmt.Errorf("GET /Items: %w", e)
		if got, ok := errors.AsType[*AnswerError](err); !ok || got.Error() != want || got.Unwrap() != nil {
			t.Errorf("%v: want an AnswerError that says %q", err, want)
		}
		if httpclient.IsTransient(err) {
			t.Errorf("%v would be asked again", err)
		}
	}
}

// One file name in an old encoding does not cost the list it stands in.
func TestBrokenText(t *testing.T) {
	s := service(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{\"files\": [\"/media/Caf\xe9.mkv\", \"/media/Good.mkv\"], \"by\xe9\": 1}")
	})
	var out struct{ Files []string }
	if err := s.Do(t.Context(), Request{Route: "/files"}, &out); err != nil || !slices.Equal(out.Files, []string{"/media/Caf\uFFFD.mkv", "/media/Good.mkv"}) {
		t.Errorf("Do = %q, %v; want both names, the first with a mark", out.Files, err)
	}
}

// A library of 11,000 films comes in one answer of more than five million
// values. Whoever allows for its length gets it; a short answer of as many
// values is still refused.
func TestManyValues(t *testing.T) {
	many := []byte("[" + strings.Repeat("1,", maxValues+10) + "1]") // 10 MiB and a little
	s := service(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(many) })
	var out []int8
	if err := s.Do(t.Context(), Request{Route: "/films", Max: 20 << 20}, &out); !strings.Contains(fmt.Sprint(err), "too many values") {
		t.Errorf("with 20 MiB allowed: %v, want too many values", err)
	}
	if err := s.Do(t.Context(), Request{Route: "/films", Max: 80 << 20}, &out); err != nil || len(out) != maxValues+11 {
		t.Errorf("with 80 MiB allowed: %d values, %v; want all", len(out), err)
	}
}
