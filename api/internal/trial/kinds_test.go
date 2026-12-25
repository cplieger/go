package trial

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

func TestFileInParts(t *testing.T) {
	t.Parallel()
	e := start(t)
	a := e.do(t, "GET", "/api/titles/1/poster", "", read)
	if a.status != 200 || len(a.body) != 1000 || a.head.Get("Content-Type") != "image/png" || a.head.Get("ETag") == "" {
		t.Errorf("whole: %d, %d bytes, %v", a.status, len(a.body), a.head)
	}
	tag := a.head.Get("ETag")
	if a = e.do(t, "GET", "/api/titles/1/poster", "", read, "Range: bytes=10-14"); a.status != 206 || a.body != "01234" {
		t.Errorf("a part: %d %q", a.status, a.body)
	}
	if a = e.do(t, "GET", "/api/titles/1/poster", "", read, "If-None-Match: "+tag); a.status != 304 || a.body != "" {
		t.Errorf("unchanged: %d %q", a.status, a.body)
	}
	want(t, e.do(t, "GET", "/api/titles/1/poster", "", read, "Range: bytes=5000-"), 416, "wrong_range")
	want(t, e.do(t, "GET", "/api/titles/1/poster", ""), 401, "sign_in_needed")
	want(t, e.do(t, "GET", "/api/titles/999/poster", "", read), 500, "internal_error")
	for name, v := range map[string]string{"Content-Security-Policy": "sandbox", "X-Content-Type-Options": "nosniff"} {
		if !strings.Contains(a.head.Get(name), v) {
			t.Errorf("%s: %q", name, a.head.Get(name))
		}
	}
}

func TestFileToSave(t *testing.T) {
	t.Parallel()
	e := start(t)
	a := e.do(t, "GET", "/api/export", "", read)
	if a.status != 200 || !strings.HasPrefix(a.body, "number;name\n1;Title 1\n") || strings.Count(a.body, "\n") != 121 || !strings.HasPrefix(a.head.Get("Content-Disposition"), "attachment; filename") {
		t.Errorf("%d %q %q", a.status, a.body, a.head.Get("Content-Disposition"))
	}
}

// A file that breaks off, here because the key is withdrawn, must not look
// complete.
func TestFileEndsWithKey(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.ExportHangs = true
	ctx, withdraw := context.WithCancel(t.Context())
	e.Keys["read"].Context = ctx
	req, _ := http.NewRequest(http.MethodGet, e.url+"/api/export", nil)
	req.Header.Set("Authorization", "Bearer read")
	time.AfterFunc(100*time.Millisecond, withdraw)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return // broken off before anything arrived
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return // the key ended before the file began
	}
	if b, err := io.ReadAll(res.Body); err == nil {
		t.Errorf("a cut file looks whole: %q", b)
	}
}

func TestUpload(t *testing.T) {
	t.Parallel()
	e := start(t)
	a := e.do(t, "PUT", "/api/titles/1/poster", PNG+strings.Repeat("p", 299_992), full, "Content-Type: image/png")
	if a.status != 200 || a.body != `{"bytes":300000,"type":"image/png"}` {
		t.Errorf("%d %s", a.status, a.body)
	}
	if a = e.do(t, "GET", "/api/titles/1/poster", "", read); a.body != PNG+strings.Repeat("p", 299_992) {
		t.Errorf("what came back: %d bytes, %.20q", len(a.body), a.body)
	}
	if a = e.do(t, "PUT", "/api/titles/1/poster", "x", full, "Content-Type: text/html"); a.status != 415 || !strings.Contains(a.body, `"accepted":"image/png, image/jpeg"`) {
		t.Errorf("a type nobody takes: %d %s", a.status, a.body)
	}
	for _, other := range []string{"<script>alert(1)</script>", "GIF89a", "x"} {
		if a = e.do(t, "PUT", "/api/titles/1/poster", other, full, "Content-Type: image/png"); a.status != 400 || len(a.Fields) != 1 || a.Fields[0].Code != "other_type" {
			t.Errorf("%q as a picture: %d %s", other, a.status, a.body)
		}
	}
	want(t, e.do(t, "PUT", "/api/titles/1/poster", strings.Repeat("p", 1<<20+1), full, "Content-Type: image/png"), 413, "too_large")
	want(t, e.do(t, "PUT", "/api/titles/1/poster", "x", read, "Content-Type: image/png"), 403, "permission_needed")
	// Without a length the limit shows only while reading.
	req, _ := http.NewRequest(http.MethodPut, e.url+"/api/titles/1/poster", io.MultiReader(strings.NewReader(PNG), io.LimitReader(endless{}, 2<<20)))
	req.Header = http.Header{"Authorization": {"Bearer full"}, "Content-Type": {"image/png"}}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Skip("the client saw the connection end first:", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("without a length: %d", res.StatusCode)
	}
}

// events reads n messages of a stream.
func (e *env) events(t *testing.T, path string, n int, heads ...string) (out []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.url+path, nil)
	for _, h := range heads {
		k, v, _ := strings.Cut(h, ": ")
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	for err == nil && res.StatusCode == http.StatusTooManyRequests { // the server is still noticing that the one before left
		res.Body.Close()
		time.Sleep(20 * time.Millisecond)
		res, err = http.DefaultClient.Do(req)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%s: %d %s", path, res.StatusCode, res.Header.Get("Content-Type"))
	}
	id := ""
	for s := bufio.NewScanner(res.Body); len(out) < n && s.Scan(); {
		if v, ok := strings.CutPrefix(s.Text(), "id: "); ok {
			id = v
		}
		if v, ok := strings.CutPrefix(s.Text(), "data: "); ok {
			out = append(out, id+" "+v)
			if first := e.first; first != nil {
				e.first = nil
				first()
			}
		}
	}
	return out
}

func TestStream(t *testing.T) {
	t.Parallel()
	e := start(t)
	want(t, e.do(t, "GET", "/api/titles/4/notes?after=banana", "", read), 400, "invalid_next")
	got := e.events(t, "/api/titles/4/notes", 2, read)
	if len(got) != 2 || got[0] != `1 {"line":"note 1\nof 4"}` || !strings.HasPrefix(got[1], "2 ") {
		t.Errorf("%q", got)
	}
	for _, again := range [][]string{{"/api/titles/4/notes?after=7", read}, {"/api/titles/4/notes", read, "Last-Event-ID: 7"}} {
		if got = e.events(t, again[0], 1, again[1:]...); len(got) != 1 || !strings.HasPrefix(got[0], "8 ") {
			t.Errorf("%q goes on with %q", again, got)
		}
	}
	want(t, e.do(t, "GET", "/api/titles/4/notes", ""), 401, "sign_in_needed")
	want(t, e.do(t, "GET", "/api/titles?after=7", "", read), 400, "invalid_request", "query.after unknown")
}

// A stream ends with the key and with the server, and is counted.
func TestStreamEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*env, func()){
		"key":    func(_ *env, withdraw func()) { withdraw() },
		"server": func(e *env, _ func()) { e.api.Stop() },
	} {
		e := start(t)
		ctx, withdraw := context.WithCancel(t.Context())
		e.Keys["read"].Context = ctx
		began := time.Now()
		e.first = func() { end(e, withdraw) }
		if n := len(e.events(t, "/api/titles/1/notes", 1000, read)); n == 0 || time.Since(began) > 2*time.Second {
			t.Errorf("%s: %d messages, over after %v", name, n, time.Since(began))
		}
		withdraw()
	}
	e := start(t)
	for range 2 {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, e.url+"/api/titles/1/notes", nil)
		req.Header.Set("Authorization", "Bearer read")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
	}
	want(t, e.do(t, "GET", "/api/titles/1/notes", "", read), 429, "too_many_waiting")
}

func (e *env) dial(t *testing.T, heads string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(e.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "GET /api/shell HTTP/1.1\r\nHost: "+c.RemoteAddr().String()+"\r\nConnection: Upgrade\r\nUpgrade: echo\r\n"+heads+"\r\n")
	return c, bufio.NewReader(c)
}

func TestSocket(t *testing.T) {
	t.Parallel()
	e := start(t)
	ctx, withdraw := context.WithCancel(t.Context())
	e.Keys["full"].Context = ctx
	c, r := e.dial(t, full+"\r\n")
	if l, _ := r.ReadString('\n'); !strings.Contains(l, "101") {
		t.Fatal(l)
	}
	for l := "x"; l != "\r\n" && l != ""; l, _ = r.ReadString('\n') {
	}
	_, _ = io.WriteString(c, "hello\n")
	if l, _ := r.ReadString('\n'); l != "you said hello\n" {
		t.Errorf("%q", l)
	}
	began := time.Now()
	withdraw()
	if _, err := r.ReadString('\n'); err == nil || time.Since(began) > 3*time.Second {
		t.Errorf("the connection outlives the key: %v after %v", err, time.Since(began))
	}
}

// A foreign page must not open a two-way connection with the visitor's
// cookie. The browser sends it as a GET, so the usual check lets it pass.
func TestSocketFromOtherSite(t *testing.T) {
	t.Parallel()
	for heads, status := range map[string]string{
		"Cookie: session=s1\r\nOrigin: https://evil.example\r\n": "403",
		"Cookie: session=s1\r\nSec-Fetch-Site: cross-site\r\n":   "403",
		"Cookie: session=s1\r\nSec-Fetch-Site: same-origin\r\n":  "101",
		"": "401",
	} {
		_, r := start(t).dial(t, heads)
		if l, _ := r.ReadString('\n'); !strings.Contains(l, status) {
			t.Errorf("%q: %s, want %s", heads, l, status)
		}
	}
}

func TestRedirectAndCookies(t *testing.T) {
	t.Parallel()
	e := start(t)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodGet, e.url+"/api/back", nil)
	req.Header.Set("Cookie", "seen=ann")
	visit := func() (int, http.Header) {
		t.Helper()
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode, res.Header
	}
	if status, head := visit(); status != http.StatusSeeOther || head.Get("Location") != "/hello/ann" || !strings.HasPrefix(head.Get("Set-Cookie"), "seen=again;") {
		t.Errorf("%d %v", status, head)
	}
	// A login service sends names nobody can list; other calls still refuse them.
	req.URL.RawQuery = "from=a%2Fb&iss=https%3A%2F%2Flogin.example&session_state=1"
	if status, head := visit(); status != http.StatusSeeOther || head.Get("Location") != "/hello/a%2Fb" {
		t.Error("with a query of its own:", status, head)
	}
	want(t, e.do(t, "GET", "/api/titles?iss=x", "", read), 400, "invalid_request", "query.iss unknown")
	req.URL.RawQuery = ""
	req.Header.Set("Cookie", `seen=/evil.example`) // /hello//evil.example stays a path here
	if status, head := visit(); status != http.StatusSeeOther || head.Get("Location") != "/hello//evil.example" {
		t.Error(status, head)
	}
}

// An answer of the app's own around a List keeps its other fields, and an
// empty list is a list.
func TestListInsideAnAnswer(t *testing.T) {
	t.Parallel()
	e := start(t)
	a := e.do(t, "GET", "/api/shelf", "", read)
	var got struct {
		Items json.RawMessage `json:"items"`
		Next  *string         `json:"next"`
		Room  int             `json:"room"`
	}
	if err := json.Unmarshal([]byte(a.body), &got); err != nil || string(got.Items) != "[]" || got.Room != 7 || got.Next == nil {
		t.Fatalf("%v %s", err, a.body)
	}
	if a = e.do(t, "GET", "/api/shelf?next="+*got.Next, "", read); a.status != 200 || strings.Contains(a.body, `"next":"`) {
		t.Errorf("the second page: %d %s", a.status, a.body)
	}
	e.ShelfLocked = true
	want(t, e.do(t, "GET", "/api/shelf", "", read), 409, "shelf_locked")
}

func TestSecondPermission(t *testing.T) {
	t.Parallel()
	e := start(t)
	if a := e.do(t, "PUT", "/api/secret", `{"address":"here","force":false}`, full); a.status != 204 {
		t.Error(a.status, a.body)
	}
	a := e.do(t, "PUT", "/api/secret", `{"address":"elsewhere","force":false}`, full)
	want(t, a, 403, "permission_needed")
	if !strings.Contains(a.body, `"permission":"people.manage"`) {
		t.Error("it does not name what is missing:", a.body)
	}
	if !strings.Contains(e.log.String(), "msg=refused call=secrets.save code=permission_needed") || !strings.Contains(e.log.String(), "who=key:1") {
		t.Error("the log does not say who was refused what:", e.log)
	}
}

func TestMistakesStopTheStart(t *testing.T) {
	t.Parallel()
	for what, change := range map[string]func(*api.Config){
		"a code with two meanings":     func(c *api.Config) { c.Calls[1].Codes = []api.Code{{Name: "changed", Status: 400, About: "x"}} },
		"a permission twice":           func(c *api.Config) { c.Permissions = append(c.Permissions, c.Permissions[0]) },
		"an unknown second permission": func(c *api.Config) { c.Calls[1].MayNeed = []string{"no.such"} },
		"a file without its types":     func(c *api.Config) { find(c, "titles.poster").Types = nil },
		"a stream that is no GET":      func(c *api.Config) { find(c, "notes.follow").Method = "POST" },
	} {
		cfg := NewApp(0).Config()
		change(&cfg)
		if _, err := api.New(cfg); err == nil {
			t.Error("it starts with", what)
		}
	}
}

func find(c *api.Config, name string) *api.Call {
	for i := range c.Calls {
		if c.Calls[i].Name == name {
			return &c.Calls[i]
		}
	}
	return nil
}
