package site

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRead(t *testing.T) {
	const date = "Thu, 24 Dec 2026 15:00:00 GMT" // 1798124400
	tests := []struct {
		name, headers string
		status        int
		want          Answer
	}{
		{"fine", "", 200, Answer{Kind: Good}},
		{"not changed", "", 304, Answer{Kind: Good}},
		{"sent on", "", 302, Answer{}},
		{"not found", "X-RateLimit-Remaining: 7", 404, Answer{}},
		{"broken", "", 500, Answer{}},
		{"forbidden", "", 403, Answer{}},
		{"key refused", "Retry-After: 5", 401, Answer{Kind: Refused}},
		{"too many", "", 429, Answer{Kind: TooMany}},
		{"too many with seconds", "Retry-After: 30", 429, Answer{TooMany, 30 * time.Second}},
		{"too many with a time", "Retry-After: Thu, 24 Dec 2026 15:02:00 GMT", 429, Answer{TooMany, 2 * time.Minute}},
		{"a time that is over", "Retry-After: Thu, 24 Dec 2026 14:02:00 GMT", 429, Answer{Kind: TooMany}},
		{"nonsense", "Retry-After: soon\nX-RateLimit-Remaining: 0\nX-RateLimit-Reset: -4", 429, Answer{Kind: TooMany}},
		{"GitHub, some left", "X-RateLimit-Remaining: 9\nX-RateLimit-Reset: 1798128000", 429, Answer{Kind: TooMany}},
		{"GitHub, none left", "X-RateLimit-Remaining: 0\nX-RateLimit-Reset: 1798128000", 403, Answer{TooMany, time.Hour}},
		{"GitHub, second limit", "Retry-After: 60", 403, Answer{TooMany, time.Minute}},
		{"the last one of this second", "RateLimit-Remaining: 0\nRateLimit-Reset: 1", 200, Answer{Good, time.Second}},
		{"Discord, a part of a second", "X-RateLimit-Remaining: 0\nX-RateLimit-Reset: 1798124401.25", 200, Answer{Good, 2 * time.Second}},
		{"away for a while", "Retry-After: 120", 503, Answer{TooMany, 2 * time.Minute}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: tt.status, Header: http.Header{"Date": {date}}}
			for line := range strings.Lines(tt.headers) {
				k, v, _ := strings.Cut(line, ":")
				resp.Header.Set(k, strings.TrimSpace(v))
			}
			if got := Read(resp); got != tt.want {
				t.Errorf("Read = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// Some sites say it only in the content, and the app still gets all of it.
func TestReadContent(t *testing.T) {
	answer := func(status int, header, text string) *http.Response {
		return &http.Response{StatusCode: status, Header: http.Header{header: {"x"}}, Body: io.NopCloser(io.MultiReader(strings.NewReader(text), failed{io.ErrUnexpectedEOF}))}
	}
	const second = `{"message": "You have exceeded a secondary rate limit."}`
	for _, tt := range []struct {
		resp *http.Response
		text string
		want Kind
	}{
		{answer(403, "X-Github-Request-Id", second), second, TooMany},                                     //nolint:bodyclose // made up here
		{answer(403, "X-Github-Request-Id", "Resource not accessible"), "Resource not accessible", Other}, //nolint:bodyclose // made up here
		{answer(403, "Server", second), second, Other},                                                    //nolint:bodyclose // made up here
	} {
		if got := Read(tt.resp); got.Kind != tt.want {
			t.Errorf("Read of %q = %v, want %v", tt.text, got.Kind, tt.want)
		}
		if got, err := io.ReadAll(tt.resp.Body); string(got) != tt.text || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("content afterwards = %q, %v; want all of it and its error", got, err)
		}
	}
	long := &http.Response{Body: io.NopCloser(strings.NewReader("0123456789"))}
	start := string(Peek(long, 4))
	if rest, err := io.ReadAll(long.Body); start != "0123" || string(rest) != "0123456789" || err != nil {
		t.Errorf("Peek = %q, then %q, %v", start, rest, err)
	}
}

// One client, a real server: a turn lasts until the body is closed, another
// host's refusal does not stop the site, its own does.
func TestWrap(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer other.Close()
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		switch r.URL.Path {
		case "/file":
			http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1), http.StatusFound)
		case "/port":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/key":
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer server.Close()

	s := New(Config{Name: "x", AtOnce: 1, Max: 100, Log: quiet})
	client := &http.Client{Transport: s.Wrap(http.DefaultTransport), Timeout: 5 * time.Second}
	get := func(path string) error {
		resp, err := client.Get(server.URL + path)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	for _, path := range []string{"/", "/file", "/key"} {
		if err := get(path); err != nil {
			t.Fatalf("GET %s = %v", path, err)
		}
	}
	err := get("/")
	if e, ok := errors.AsType[*Error](err); !ok || e.Code != Stopped || asked != 3 {
		t.Errorf("after a refused key: %v and %d requests at the server; want it stopped and 3", err, asked)
	}
	if st := s.State(); st.Used != 3 || s.running != 0 {
		t.Errorf("used %d, running %d; want 3 and 0", st.Used, s.running)
	}
	client.CloseIdleConnections()
}

// forgetful does not say which request it answers, as one of an app's own may.
type forgetful struct{}

func (forgetful) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		resp.Request = nil
	}
	return resp, err
}

// A redirect to another host gets nothing that is a secret of this one, also
// with a client that follows everything.
func TestRedirectTakesNoKeyAlong(t *testing.T) {
	var got *http.Request
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1), http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client := &http.Client{Transport: New(Config{Name: "x", Log: quiet}).Wrap(forgetful{})}
	ask := func(method, body string) error {
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+"/file?key=geheim", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"X-Api-Key": {"geheim"}, "User-Agent": {"app"}, "Range": {"bytes=5-"}}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := ask(http.MethodGet, ""); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.UserAgent() != "app" || got.Header.Get("Range") != "bytes=5-" || strings.Contains(fmt.Sprint(got.Header, got.URL), "geheim") {
		t.Fatalf("the other host got %+v", got)
	}
	got = nil
	if err := ask(http.MethodPost, "password=geheim"); err == nil || got != nil {
		t.Errorf("content went to the other host: %v", err)
	}
}

// A body that is still being read holds the turn; at its end the turn is
// free, closed or not.
func TestWrapHoldsTheTurn(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "text") }))
	defer server.Close()
	s := New(Config{Name: "x", AtOnce: 1, Log: quiet})
	client := &http.Client{Transport: s.Wrap(http.DefaultTransport)}
	first, err := client.Get(server.URL) //nolint:bodyclose // on purpose, see above
	if err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() {
		resp, err := client.Get(server.URL)
		if err == nil {
			err = resp.Body.Close()
		}
		second <- err
	}()
	select {
	case err := <-second:
		t.Fatalf("the second request went while the first was read: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := io.ReadAll(first.Body); err != nil {
		t.Error(err)
	}
	if err := <-second; err != nil {
		t.Error(err)
	}
}

// Downloads count apart, and one that the site itself holds back is not
// counted.
func TestTwoSites(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	all := New(Config{Name: "all", Log: quiet})
	downloads := New(Config{Name: "downloads", Max: 2, Log: quiet})
	client := &http.Client{Transport: downloads.Wrap(all.Wrap(http.DefaultTransport))}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	turn, _ := all.Enter(t.Context())
	turn.End(Answer{TooMany, time.Hour})
	resp, err = client.Post(server.URL, "text/plain", io.NopCloser(strings.NewReader("x")))
	if err == nil {
		resp.Body.Close()
	}
	if e, ok := errors.AsType[*Error](err); !ok || e.Site != "all" || downloads.State().Used != 1 || downloads.running != 0 {
		t.Errorf("held back below: %v, used %d; want the reason of all, and one download used", err, downloads.State().Used)
	}
}
