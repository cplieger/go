package alertrules_test

import (
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
)

// recorded is one answer of a real Loki, in a file under testdata.
type recorded struct {
	Source  string // what answered, and when
	Request string // what was asked
	Header  http.Header
	Status  int
	Body    []byte
}

func load(t *testing.T, dir fs.FS, name string) recorded {
	t.Helper()
	text, err := fs.ReadFile(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Source, Request, Body string
		Headers               http.Header
		Status                int
	}
	if err := json.Unmarshal(text, &f); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return recorded{Source: f.Source, Request: f.Request, Header: f.Headers, Status: f.Status, Body: []byte(f.Body)}
}

// replay answers each route, "METHOD /path?query", with what was recorded,
// and keeps what it was asked.
type replay struct {
	routes map[string]recorded
	mu     sync.Mutex
	asked  []request
}

type request struct {
	Header http.Header
	Method string
	URI    string
	Body   []byte
}

func (r request) Route() string { return r.Method + " " + r.URI }

func newReplay(routes map[string]recorded) *replay { return &replay{routes: routes} }

func (p *replay) Requests() []request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

// Server serves p until the test ends. A request nothing was recorded for
// fails the test.
func (p *replay) Server(t testing.TB) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked := request{Header: r.Header.Clone(), Method: r.Method, URI: r.URL.RequestURI(), Body: body}
		p.mu.Lock()
		p.asked = append(p.asked, asked)
		p.mu.Unlock()
		a, ok := p.routes[asked.Route()]
		if !ok {
			t.Errorf("nothing was recorded for %s", asked.Route())
			http.NotFound(w, r)
			return
		}
		maps.Copy(w.Header(), a.Header)
		w.WriteHeader(a.Status)
		_, _ = w.Write(a.Body)
	}))
	t.Cleanup(srv.Close)
	return srv
}
