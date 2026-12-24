package trial

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/api"
)

func quiet(tb testing.TB) (*App, http.Handler) {
	a := NewApp(5)
	who := &api.Who{ID: "key:1", Name: "robot", Holds: []string{"titles.read", "titles.edit", "jobs.start"}}
	a.Keys = map[string]*api.Who{"full": who}
	h, err := api.New(a.Config())
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(h.Stop)
	return a, h.Bare()
}

func ask(h http.Handler, method, target, body string, heads map[string]string) *httptest.ResponseRecorder {
	u, err := url.ParseRequestURI(target)
	if err != nil {
		return nil
	}
	r := &http.Request{Method: method, URL: u, RequestURI: target, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{}, Host: "x", RemoteAddr: "127.0.0.1:5", Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
	for k, v := range heads {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Whatever body arrives: it is saved exactly as a second reader understands
// it, or refused in the one form and nothing is saved.
func FuzzBody(f *testing.F) {
	for _, s := range []string{good, `{}`, `[]`, `null`, `{"name":"a","season":1e0,"language":"en","tags":[]}`, `{"name":"a","name":"b","season":1,"language":"en","tags":[]}`, `{"Name":"a","season":1,"language":"en","tags":[]}`, `{"name":"\ud800","season":-0,"language":"en","tags":["\u0000"]}`, `{"name":"a","season":9007199254740993,"language":"en","tags":null}`, "\xef\xbb\xbf" + good, good + " {}"} {
		f.Add(s)
	}
	a, h := quiet(f)
	fresh := *a.titles[1]
	f.Fuzz(func(t *testing.T, body string) {
		*a.titles[1] = fresh
		w := ask(h, "PUT", "/api/titles/1", body, map[string]string{"Authorization": "Bearer full", "Content-Type": "application/json", "If-Match": `"1"`})
		now := *a.titles[1]
		if w.Code != 200 {
			refused(t, w)
			if now.Revision != 1 {
				t.Fatalf("refused with %d and saved: %q", w.Code, body)
			}
			return
		}
		var second map[string]any
		if err := json.Unmarshal([]byte(body), &second); err != nil {
			t.Fatalf("saved what no other reader takes: %q: %v", body, err)
		}
		if second["name"] != now.Name || second["language"] != string(now.Language) || int(second["season"].(float64)) != now.Season || len(second["tags"].([]any)) != len(now.Tags) {
			t.Fatalf("%q was saved as %+v", body, now)
		}
		if n := len([]rune(now.Name)); n < 1 || n > 200 || len(now.Tags) > 10 || now.Note != nil && len([]rune(*now.Note)) > 500 {
			t.Fatalf("outside the limits: %+v", now)
		}
		for name := range second {
			switch name {
			case "name", "season", "language", "tags", "note":
			default:
				t.Fatalf("%q was taken though it holds %q", body, name)
			}
		}
	})
}

// Whatever address arrives: one form, no fault of the server, and no answer to
// nobody.
func FuzzAddress(f *testing.F) {
	for _, s := range []string{"/api/titles?limit=2&sort=season", "/api/titles/1", "/api/titles/%31", "/api/titles?next=a.b", "/api//titles", "/api/titles/1/../2", "/api/titles?limit=2&limit=3", "/api/titles?language=en&language=fr", "/api/titles/1%2fposter", "/api/titles?limit=%zz", "/api/titles/٣", "/api/titles/+1", "/api/titles/01"} {
		f.Add(s)
	}
	_, h := quiet(f)
	f.Fuzz(func(t *testing.T, target string) {
		if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "/api/wait") || strings.HasPrefix(target, "/api/changes") || strings.Contains(target, "/notes") || strings.HasPrefix(target, "/api/shell") {
			return // these stay open
		}
		if w := ask(h, "GET", target, "", map[string]string{"Authorization": "Bearer full"}); w != nil && w.Code >= 400 {
			refused(t, w)
			if w.Code >= 500 && !strings.Contains(target, "66") && !strings.Contains(target, "999") { // the app's own faults
				t.Fatalf("%q: %d %s", target, w.Code, w.Body)
			}
		}
		w := ask(h, "GET", target, "", nil)
		if w == nil || w.Code >= 400 {
			return
		}
		switch path := strings.SplitN(target, "?", 2)[0]; path {
		case "/api/health", "/api/back", api.Catalog:
		default:
			t.Fatalf("a stranger gets %d from %q", w.Code, target)
		}
	})
}

func refused(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var e struct {
		Code, Message string
		RequestID     string `json:"request_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Code == "" || e.Message == "" || e.RequestID == "" || w.Body.Len() > 64<<10 {
		t.Fatalf("not the one form: %d, %d bytes, %.300s", w.Code, w.Body.Len(), w.Body)
	}
}
