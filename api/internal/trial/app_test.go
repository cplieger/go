package trial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

type env struct {
	*App
	api *api.API
	url string
	log *lines
	// first, when set, runs once when events has read the first message: then
	// the line is open for sure, however busy the machine is.
	first func()
}

// lines is a log that many goroutines may write.
type lines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(b)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func start(t *testing.T) *env {
	t.Helper()
	a := NewApp(120)
	all := []string{"titles.read", "titles.edit", "jobs.start"}
	a.Keys = map[string]*api.Who{"full": {ID: "key:1", Name: "robot", Holds: all}, "read": {ID: "key:2", Name: "reader", Holds: all[:1]}}
	a.Session = map[string]*api.Who{"s1": {ID: "person:1", Name: "Ann", Holds: all}, "s2": {ID: "person:2", Name: "Bob", Holds: all}}
	log := &lines{}
	cfg := a.Config()
	cfg.Log = slog.New(slog.NewTextHandler(log, nil))
	api, err := api.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(api.Bare())
	t.Cleanup(func() { api.Stop(); s.Close() })
	return &env{App: a, api: api, url: s.URL, log: log}
}

type answer struct {
	status int
	head   http.Header
	body   string
	Code   string      `json:"code"`
	ID     string      `json:"request_id"`
	Fields []api.Field `json:"fields"`
}

// do sends one request; heads are "Name: value".
func (e *env) do(t *testing.T, method, path, body string, heads ...string) answer {
	t.Helper()
	req, err := http.NewRequest(method, e.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	given := map[string][]string{} // a field given twice is sent twice
	for _, h := range heads {
		k, v, _ := strings.Cut(h, ": ")
		k = http.CanonicalHeaderKey(k)
		given[k] = append(given[k], v)
	}
	maps.Copy(req.Header, given)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	a := answer{status: res.StatusCode, head: res.Header, body: string(b)}
	if res.StatusCode >= 400 {
		if err := json.Unmarshal(b, &a); err != nil || a.Code == "" || a.ID == "" || a.ID != res.Header.Get("X-Request-Id") {
			t.Errorf("%s %s: not the one error form: %s", method, path, b)
		}
	}
	return a
}

func want(t *testing.T, a answer, status int, code string, paths ...string) {
	t.Helper()
	got := []string{}
	for _, f := range a.Fields {
		got = append(got, f.Path+" "+f.Code)
	}
	slices.Sort(got)
	slices.Sort(paths)
	if a.status != status || a.Code != code || len(paths) > 0 && !slices.Equal(got, paths) {
		t.Errorf("got %d %s %q, want %d %s %q\n%s", a.status, a.Code, got, status, code, paths, a.body)
	}
}

const (
	full = "Authorization: Bearer full"
	read = "Authorization: Bearer read"
	good = `{"name":"A","season":2,"language":"fr","tags":["x"]}`
)

func Test01NoPermissionNoStart(t *testing.T) {
	t.Parallel()
	for _, needs := range []string{"", "titles.destroy"} {
		a := NewApp(0)
		cfg := a.Config()
		cfg.Calls[1].Needs = needs
		if _, err := api.New(cfg); err == nil || !strings.Contains(err.Error(), "titles.get") {
			t.Errorf("needs %q: %v", needs, err)
		}
	}
}

func Test02WhoBeforeBody(t *testing.T) {
	t.Parallel()
	e := start(t)
	for head, code := range map[string]string{"": "401 sign_in_needed", read: "403 permission_needed"} {
		c, err := net.Dial("tcp", strings.TrimPrefix(e.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(c, "PUT /api/titles/1 HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 60000\r\n"+strings.TrimPrefix(head+"\r\n", "\r\n")+"\r\n{")
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		b := make([]byte, 4096)
		n, err := c.Read(b)
		status, name, _ := strings.Cut(code, " ")
		if err != nil || !strings.HasPrefix(string(b[:n]), "HTTP/1.1 "+status) || !strings.Contains(string(b[:n]), name) {
			t.Errorf("%q: %v %s", head, err, b[:n])
		}
		if status == "403" && !strings.Contains(string(b[:n]), `"permission":"titles.edit"`) {
			t.Errorf("the missing permission is not named: %s", b[:n])
		}
		if status == "401" && strings.Contains(string(b[:n]), "titles.edit") {
			t.Errorf("a stranger learns the permission: %s", b[:n])
		}
		c.Close()
	}
}

func Test03Body(t *testing.T) {
	t.Parallel()
	e := start(t)
	long := strings.Repeat("é", 201)
	for body, paths := range map[string][]string{
		`{"name":"A","season":2,"language":"fr","tags":[],"x":1}`:      {"x unknown"},
		`{"name":"A","name":"B","season":2,"language":"fr","tags":[]}`: {"name repeated"},
		`{"name":"A","Name":"B","season":2,"language":"fr","tags":[]}`: {"Name unknown"},
		good + ` x`:               {" text_after_json"},
		good + good:               {" text_after_json"},
		`{"name":"A","season":2,`: {"season malformed"},
		`{"name":7,"season":"2","language":"fr","tags":[]}`:                   {"name not_string", "season not_integer"},
		`{"name":"","season":99999999999999999999,"language":"xx","tags":[]}`: {"name out_of_range", "season out_of_range", "language not_allowed"},
		`{"name":"` + long + `","season":2.0,"language":"fr","tags":["a",1]}`: {"name out_of_range", "season not_integer", "tags[1] not_string"},
		`{"name":null,"season":2,"language":"fr","tags":null}`:                {"name null", "tags null"},
		`{"season":2,"language":"fr","tags":[]}`:                              {"name missing"},
		`[]`:                                                                  {" not_object"},
		`{"name":"A","season":2,"language":"fr","tags":[{"a":1,"a":2}]}`:      {"tags[0] not_string", "tags[0].a repeated"},
	} {
		want(t, e.do(t, "PUT", "/api/titles/1", body, full, `If-Match: "1"`), 400, "invalid_request", paths...)
	}
	a := e.do(t, "PUT", "/api/titles/1", strings.Replace(good, `"tags"`, `"note":null,"tags"`, 1), full, `If-Match: "1"`)
	if a.status != 200 || a.head.Get("ETag") != `"2"` {
		t.Errorf("a good save: %d %s", a.status, a.body)
	}
}

func Test04Query(t *testing.T) {
	t.Parallel()
	e := start(t)
	want(t, e.do(t, "GET", "/api/titles?foo=1&limit=2&limit=3&sort=size&language=en&language=xx", "", full), 400, "invalid_request",
		"query.foo unknown", "query.limit repeated", "query.sort not_allowed", "query.language[1] not_allowed")
	want(t, e.do(t, "GET", "/api/titles?limit=201", "", full), 400, "invalid_request", "query.limit out_of_range")
	want(t, e.do(t, "GET", "/api/titles/abc", "", full), 400, "invalid_request", "path.id not_integer")
}

func Test05Size(t *testing.T) {
	t.Parallel()
	e := start(t)
	want(t, e.do(t, "PUT", "/api/titles/1", `{"name":"`+strings.Repeat("a", 70<<10)+`"}`, full, `If-Match: "1"`), 413, "too_large")
	want(t, e.do(t, "PUT", "/api/titles/1", good, full, `If-Match: "1"`, "Content-Type: text/plain"), 415, "wrong_content_type")
	req, _ := http.NewRequest(http.MethodPut, e.url+"/api/titles/1", io.MultiReader(strings.NewReader(`{"name":"`), endless{}))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer full")
	req.Header.Set("If-Match", `"1"`)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Skip("the client saw the connection end first:", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("endless body: %d", res.StatusCode)
	}
}

type endless struct{}

func (endless) Read(b []byte) (int, error) { return copy(b, bytes.Repeat([]byte("a"), len(b))), nil }

func Test06And14OneForm(t *testing.T) {
	t.Parallel()
	e := start(t)
	want(t, e.do(t, "GET", "/api/nothing", ""), 404, "not_found")
	a := e.do(t, "DELETE", "/api/titles/1", "", full)
	want(t, a, 405, "wrong_method")
	if a.head.Get("Allow") != "GET, HEAD, PUT" {
		t.Error("Allow:", a.head.Get("Allow"))
	}
	for _, id := range []string{"666", "667"} {
		a := e.do(t, "GET", "/api/titles/"+id, "", full)
		want(t, a, 500, "internal_error")
		if strings.Contains(a.body, "secret") || !strings.Contains(e.log.String(), a.ID) {
			t.Errorf("%s: text went out or the log lacks the id: %s", id, a.body)
		}
	}
	want(t, e.do(t, "GET", "/api/titles/999", "", full), 404, "no_such_title")
}

func Test07Save(t *testing.T) {
	t.Parallel()
	e := start(t)
	a := e.do(t, "PUT", "/api/titles/1", good, full)
	want(t, a, 428, "tag_needed")
	if !strings.Contains(a.body, "Send as If-Match the ETag header of the answer to titles.get, as it came.") {
		t.Error("where does the tag come from?", a.body)
	}
	want(t, e.do(t, "PUT", "/api/titles/1", good, full, `If-Match: "7"`), 412, "changed")
}

func Test08SameOrderAgain(t *testing.T) {
	t.Parallel()
	e := start(t)
	for _, cred := range []string{full, "Cookie: session=s1"} {
		a := e.do(t, "POST", "/api/jobs", `{"title":1}`, cred, "Sec-Fetch-Site: same-origin")
		if a.status != 202 || len(e.jobs) != 1 {
			t.Errorf("%s: %d %s, %d jobs", cred, a.status, a.body, len(e.jobs))
		}
	}
}

func Test09Pages(t *testing.T) {
	t.Parallel()
	e := start(t)
	type page struct {
		Items []Title
		Total int
		Next  *string
	}
	for _, sort := range []string{"name", "season"} {
		ask := "/api/titles?limit=50&language=en&sort=" + sort
		seen, pages, next := map[int]bool{}, 0, ""
		for more := true; more; pages++ {
			a := e.do(t, "GET", ask+next, "", full)
			var p page
			if err := json.Unmarshal([]byte(a.body), &p); err != nil || p.Total != 120 {
				t.Fatal(a.status, a.body, err)
			}
			for _, i := range p.Items {
				if seen[i.ID] {
					t.Error("twice:", i.ID)
				}
				seen[i.ID] = true
			}
			if more = p.Next != nil; more {
				next = "&next=" + *p.Next
			}
		}
		if len(seen) != 120 || pages != 3 {
			t.Error(sort, "titles", len(seen), "pages", pages)
		}
		want(t, e.do(t, "GET", "/api/titles?language=fr&sort="+sort+next, "", full), 400, "invalid_next")
		want(t, e.do(t, "GET", ask+"&next=nonsense", "", full), 400, "invalid_next")
	}
}

func Test10Held(t *testing.T) {
	t.Parallel()
	e := start(t)
	got := make(chan answer, 2)
	for range 2 {
		go func() { got <- e.do(t, "GET", "/api/wait", "", full) }()
	}
	time.Sleep(200 * time.Millisecond)
	a := e.do(t, "GET", "/api/wait", "", full)
	want(t, a, 429, "too_many_waiting")
	if a.head.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	began := time.Now()
	e.api.Stop()
	for range 2 {
		want(t, <-got, 503, "stopping")
	}
	if d := time.Since(began); d > time.Second {
		t.Error("stopping took", d)
	}
}

// A browser may write only from the app's own page, whatever it carries. A
// sign-in is such a write: it carries nothing and would set a cookie.
func Test11OtherSite(t *testing.T) {
	t.Parallel()
	e := start(t)
	for _, evil := range []string{"Sec-Fetch-Site: cross-site", "Sec-Fetch-Site: same-site", "Origin: https://evil.example"} {
		for _, carries := range []string{"Cookie: session=s1", full, "X-Nothing: 1"} {
			want(t, e.do(t, "PUT", "/api/titles/1", good, carries, evil, `If-Match: "1"`), 403, "other_site")
			want(t, e.do(t, "POST", "/api/sign-in", `{"name":"ann","password":"p"}`, carries, evil), 403, "other_site")
		}
	}
	if a := e.do(t, "POST", "/api/sign-in", `{"name":"ann","password":"p"}`, "Sec-Fetch-Site: same-origin"); a.status != 204 {
		t.Error("the own page:", a.status, a.body)
	}
	if a := e.do(t, "PUT", "/api/titles/1", good, full, `If-Match: "1"`); a.status != 200 {
		t.Error("a program:", a.status, a.body)
	}
}

// People type passwords into the wrong field: what was sent is never
// answered back and never logged.
func TestValuesStaySecret(t *testing.T) {
	t.Parallel()
	e := start(t)
	for _, body := range []string{`{"name":"hunter2 hunter2 hunter2","password":7}`, `{"name":"hunter2 hunter2 hunter2","password":"hunter2"`, `{"name":"boom","password":"hunter2"}`} {
		a := e.do(t, "POST", "/api/sign-in?name=hunter2", body)
		b := e.do(t, "POST", "/api/sign-in", body)
		if a.status < 400 || b.status < 400 || strings.Contains(a.body+b.body+e.log.String(), "hunter2") {
			t.Errorf("%s\n%s\n%s", a.body, b.body, e.log)
		}
	}
}

func Test12Description(t *testing.T) {
	t.Parallel()
	api, err := api.New(NewApp(0).Config())
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := api.Generate()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Goes up with every save.", "Name as shown in lists.", `"x-permission": "titles.edit"`, `"no_such_title"`, "Only these languages.", `"maxLength": 200`} {
		if !bytes.Contains(b, []byte(s)) {
			t.Errorf("the description lacks %q", s)
		}
	}
	if n := bytes.Count(b, []byte(`"request_id"`)); n > 2 {
		t.Error("the error form is written", n, "times")
	}
	t.Log(len(b), "bytes")
}

func Test13Versions(t *testing.T) {
	t.Parallel()
	e := start(t) // serves 1.3
	for v, status := range map[string]int{"1.0": 200, "1.3": 200, "1.4": 409, "2.0": 409, "0.9": 409, "new": 409} {
		a := e.do(t, "GET", "/api/me", "", full, "Api-Version: "+v)
		if a.status != status || a.head.Get("Api-Version") != "1.3" {
			t.Errorf("client that needs %s: %d %s", v, a.status, a.body)
		}
	}
}

// A small request never gets a large answer, however many faults it has.
func TestManyFaults(t *testing.T) {
	t.Parallel()
	e := start(t)
	var b strings.Builder
	b.WriteString(`{"` + strings.Repeat("n", 5000) + `":1`)
	for i := range 4000 {
		fmt.Fprintf(&b, `,"x%d":1`, i)
	}
	a := e.do(t, "PUT", "/api/titles/1", b.String()+"}", full, `If-Match: "1"`)
	if a.status != 400 || len(a.Fields) != 100 || len(a.body) > 10<<10 {
		t.Errorf("%d, %d faults, %d bytes", a.status, len(a.Fields), len(a.body))
	}
}

func TestBodyWhereNoneIsTaken(t *testing.T) {
	t.Parallel()
	e := start(t)
	want(t, e.do(t, "GET", "/api/me", `{"a":1}`, full), 400, "invalid_request", " no_body_taken")
	want(t, e.do(t, "GET", "/api/me?a=1", "", full), 400, "invalid_request", "query.a unknown")
}

func TestSlowBody(t *testing.T) {
	t.Parallel()
	a := NewApp(1)
	a.Keys = map[string]*api.Who{"full": {ID: "key:1", Holds: []string{"titles.edit"}}}
	cfg := a.Config()
	cfg.BodyTime = 200 * time.Millisecond
	h, err := api.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h.Bare())
	defer s.Close()
	c, err := net.Dial("tcp", s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "PUT /api/titles/1 HTTP/1.1\r\nHost: x\r\n"+full+"\r\nContent-Type: application/json\r\nContent-Length: 60000\r\n\r\n{")
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	b := make([]byte, 4096)
	n, err := c.Read(b)
	if err != nil || !strings.Contains(string(b[:n]), "too_slow") {
		t.Errorf("%v %s", err, b[:n])
	}
}

// A key that carries a foreign cookie along is still checked.
func TestCookieBesideKey(t *testing.T) {
	t.Parallel()
	e := start(t)
	want(t, e.do(t, "PUT", "/api/titles/1", good, full, "Cookie: session=s1", "Sec-Fetch-Site: cross-site", `If-Match: "1"`), 403, "other_site")
}

// A held call ends when the key is withdrawn while it waits.
func TestHeldEndsWithKey(t *testing.T) {
	t.Parallel()
	e := start(t)
	ctx, withdraw := context.WithCancel(context.Background())
	e.Keys["full"].Context = ctx
	got := make(chan answer, 1)
	go func() { got <- e.do(t, "GET", "/api/wait", "", full) }()
	time.Sleep(200 * time.Millisecond)
	began := time.Now()
	withdraw()
	want(t, <-got, 401, "sign_in_needed")
	if d := time.Since(began); d > time.Second {
		t.Error("it took", d)
	}
}

// An input that judges itself, here from an embedded part many calls share.
func TestChecker(t *testing.T) {
	t.Parallel()
	e := start(t)
	if got := e.do(t, "GET", "/api/me", "", full, "Agent: ann"); got.status != 200 || !strings.Contains(got.body, `"agent":"ann"`) {
		t.Error(got.status, got.body)
	}
	want(t, e.do(t, "GET", "/api/me", "", full, "Agent: bob"), 409, "no_such_agent")
	want(t, e.do(t, "GET", "/api/me", "", "Agent: bob"), 401, "sign_in_needed") // a stranger learns nothing
	for _, s := range []string{`"no_such_agent"`, "Which agent speaks, when several share a key."} {
		if b, _, err := e.api.Generate(); err != nil || !strings.Contains(string(b), s) {
			t.Error("not described:", s)
		}
	}
}

// The same calls on a listener with a fixed caller: more people, same rules.
func TestFor(t *testing.T) {
	t.Parallel()
	e := start(t)
	s := httptest.NewServer(e.api.For(func(_ *http.Request, need string) (*api.Who, error) {
		if need == "titles.edit" {
			return nil, api.Refuse(api.PermissionNeeded, "")
		}
		return &api.Who{Context: context.Background(), ID: "server", Name: "server command"}, nil
	}))
	defer s.Close()
	f := &env{App: e.App, api: e.api, url: s.URL}
	if a := f.do(t, "GET", "/api/me", ""); a.status != 200 || !strings.Contains(a.body, "server command") {
		t.Error(a.status, a.body)
	}
	want(t, f.do(t, "PUT", "/api/titles/1", good, `If-Match: "1"`), 403, "permission_needed")
	want(t, f.do(t, "GET", "/api/me?x=1", ""), 400, "invalid_request", "query.x unknown")
	want(t, e.do(t, "GET", "/api/me", ""), 401, "sign_in_needed") // the ports are not touched
}
