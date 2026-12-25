package hook

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/outbound/httpclient"
)

func way(address, key, header, body string) *Way {
	return &Way{Address: masked.NewSecret(address), Key: masked.NewSecret(key), Header: header, Body: body}
}

var said = &Message{
	Title: `He said "stop"`, Text: "line one\nline {key} \\ two", App: "knell", Level: "urgent", Priority: 5, Kind: "beat_missing", State: "raised",
	Link: "https://app.example.org/beats/7?a=1&b=2", Time: time.Date(2026, 12, 25, 15, 0, 0, 0, time.FixedZone("", 3600)), Values: map[string]any{"beat": "b\"1", "n": 3},
}

func TestCheck(t *testing.T) {
	const at, body = "https://chat.example/hooks/abc", `{"text": "{text}"}`
	for name, tt := range map[string]struct {
		way         *Way
		field, code string
	}{
		"the key in the address":     {way(at, "", "", body), "", ""},
		"the key put there":          {way("https://chat.example/bot{key}/send?t={key}", "1:a/b", "", body), "", ""},
		"at home":                    {way("http://ntfy:80", "k", "Authorization: Bearer {key}", body), "", ""},
		"no address":                 {way("", "", "", body), "address", "malformed"},
		"another scheme":             {way("file:///etc/passwd", "", "", body), "address", "malformed"},
		"no host":                    {way("https:///x", "", "", body), "address", "malformed"},
		"a password":                 {way("https://me:hunter2@chat.example/", "", "", body), "address", "malformed"},
		"the key as a host":          {way("https://{key}.example/", "hunter2", "", body), "address", "malformed"},
		"the key after a #":          {way(at+"#{key}", "hunter2", "", body), "key", "not_used"},
		"the key as a field's name":  {way(at, "hunter2", "", `{"{key}": 1}`), "key", "not_used"},
		"the key written otherwise":  {way(at, "k", "", `{"a": "\u007bkey}"}`), "", ""},
		"our own name":               {way(at, "", "User-Agent: hunter2", body), "header", "malformed"},
		"no line of a header":        {way(at, "", "Bearer hunter2", body), "header", "malformed"},
		"two lines":                  {way(at, "", "X-Key: hunter2\r\nHost: evil", body), "header", "malformed"},
		"a key of two lines":         {way(at, "hunter2\nx", "X-Key: {key}", body), "header", "malformed"},
		"a header that is ours":      {way(at, "", "content-length: 7", body), "header", "malformed"},
		"no JSON":                    {way(at, "", "", `{"text": {text}}`), "body", "malformed"},
		"two documents":              {way(at, "", "", `{} {"text": "{text}"}`), "body", "malformed"},
		"cut off":                    {way(at, "", "", `{"text": "{text}"`), "body", "malformed"},
		"nothing":                    {way(at, "", "", ""), "body", "malformed"},
		"too long":                   {way(at, "", "", `{"text": "`+strings.Repeat("a", bodyMost)+`"}`), "body", "malformed"},
		"a name for nothing":         {way(at, "", "", `{"text": "{tittle}"}`), "body", "unknown_name"},
		"a topic nobody filled in":   {way(at, "", "", `{"topic": "CHANGE-ME"}`), "body", "fill_in"},
		"a key that is not there":    {way(at, "", "X-Key: {key}", body), "key", "needed"},
		"a key that goes nowhere":    {way(at, "hunter2", "", body), "key", "not_used"},
		"braces that are no name":    {way(at, "", "", `{"text": "{Text} {} {1}"}`), "", ""},
		"a name of a field is ours":  {way(at, "", "", `{"{anything}": "{text}"}`), "", ""},
		"a list in place of a field": {way(at, "", "", `["{title}", {"a": ["{text}"]}]`), "", ""},
	} {
		err := tt.way.Check()
		var f *FieldError
		if tt.code == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if !errors.As(err, &f) || f.Field != tt.field || f.Code != tt.code || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v, want %s %s and nothing of what stands there", name, err, tt.field, tt.code)
		}
	}
}

// heard is what the other side got.
type heard struct {
	path, agent, kind string
	header            http.Header
	body              map[string]any
	raw               string
}

func service(t *testing.T, answer http.HandlerFunc) (address string, got *heard) {
	t.Helper()
	got = &heard{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		*got = heard{path: r.Method + " " + r.URL.RequestURI(), agent: r.UserAgent(), kind: r.Header.Get("Content-Type"), header: r.Header, raw: string(raw)}
		if err := json.Unmarshal(raw, &got.body); err != nil {
			t.Errorf("no JSON arrived: %v in %s", err, raw)
		}
		answer(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

func fine(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func TestSend(t *testing.T) {
	at, got := service(t, fine)
	w := way(at+"/bot{key}/send?k={key}", "1:a/b&c", "X-Gotify-Key: {key}", `{"t": "{title}|{app}|{level}|{kind}|{state}|{time}", "text": "{text}", "p": "{priority}", "p2": "is {priority}", "v": "{values}", "link": "{link}", "key": "{key}", "n": [1, true, null]}`)
	if err := New("knell", nil).Send(t.Context(), w, said); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"t": `He said "stop"|knell|urgent|beat_missing|raised|2026-12-25T14:00:00Z`, "text": "line one\nline {key} \\ two", "p": 5.0, "p2": "is 5",
		"v": map[string]any{"beat": "b\"1", "n": 3.0}, "link": said.Link, "key": "1:a/b&c", "n": []any{1.0, true, nil},
	}
	if fmt.Sprint(got.body) != fmt.Sprint(want) {
		t.Errorf("it got\n%v, want\n%v", got.body, want)
	}
	if got.path != "POST /bot1:a%2Fb&c/send?k=1%3Aa%2Fb%26c" || got.header.Get("X-Gotify-Key") != "1:a/b&c" || got.agent != "knell" || got.kind != "application/json" {
		t.Errorf("it got %s, %v", got.path, got.header)
	}
}

// Each ready-made text can be sent once the person has filled it in, and says
// what happened.
func TestReady(t *testing.T) {
	at, got := service(t, fine)
	for _, r := range Ready() {
		w := way(at, "", r.Header, r.Body)
		if strings.Contains(r.Header+r.Body, keyName) {
			w.Key = masked.NewSecret("k")
		}
		if err := w.Check(); strings.Contains(r.Body, fillIn) != (err != nil) {
			t.Errorf("%s as it is: %v", r.Name, err)
		}
		w.Body = strings.ReplaceAll(w.Body, fillIn, "mine")
		if err := New("knell", nil).Send(t.Context(), w, said); err != nil {
			t.Errorf("%s: %v", r.Name, err)
		}
		all := fmt.Sprint(got.body)
		if !strings.Contains(all, said.Text) || !strings.Contains(all, said.Title) || !strings.Contains(all, said.Link) || strings.Contains(got.raw, `"5"`) {
			t.Errorf("%s got %s", r.Name, got.raw)
		}
	}
}

func TestNotTaken(t *testing.T) {
	for status, want := range map[int]Error{
		302: {Code: Elsewhere}, 307: {Code: Elsewhere}, 400: {Code: Refused}, 401: {Code: KeyRefused}, 403: {Code: KeyRefused}, 404: {Code: NotFound},
		410: {Code: NotFound}, 429: {Code: TooMany, RetryAfter: 7 * time.Second}, 500: {Code: TheirFault}, 503: {Code: TheirFault, RetryAfter: 7 * time.Second},
	} {
		times := 0
		at, _ := service(t, func(w http.ResponseWriter, _ *http.Request) {
			times++
			w.Header().Set("Location", "/other")
			if want.RetryAfter > 0 {
				w.Header().Set("Retry-After", "7")
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "hunter2 is not my key")
		})
		err := New("knell", nil).Send(t.Context(), way(at+"/hunter2", "", "", `{"a": "{text}"}`), said)
		e, ok := errors.AsType[*Error](err)
		again := want.Code == TooMany || want.Code == TheirFault
		if !ok || e.Code != want.Code || e.Status != status || e.RetryAfter != want.RetryAfter || e.Again() != again || times != 1 || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%d: %+v after %d tries, want %+v after one", status, err, times, want)
		}
	}
	// One that goes on for ever, or takes the connection for something else.
	for name, answer := range map[string]string{
		"101":                   "HTTP/1.1 101 Switching Protocols\r\nUpgrade: x\r\nConnection: Upgrade\r\n\r\n",
		"an answer without end": "HTTP/1.1 500 No\r\nContent-Length: 1000000\r\n\r\nhunter2",
		"a redirect nowhere":    "HTTP/1.1 302 Found\r\nLocation: http://[::1\r\nContent-Length: 0\r\n\r\n",
	} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		stay := make(chan struct{})
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = http.ReadRequest(bufio.NewReader(c))
			_, _ = io.WriteString(c, answer)
			<-stay
			c.Close()
		}()
		began := time.Now()
		err = New("knell", nil).Send(t.Context(), way("http://"+l.Addr().String(), "", "", `{}`), said)
		if e, ok := errors.AsType[*Error](err); !ok || e.Status == 0 || time.Since(began) > 5*time.Second || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v after %v, want its status at once", name, err, time.Since(began))
		}
		close(stay)
		l.Close()
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	err := New("knell", nil).Send(t.Context(), way(srv.URL+"/hunter2", "", "", `{"a": "{text}"}`), said)
	if e, ok := errors.AsType[*Error](err); !ok || e.Code != Unreachable || e.Cause != httpclient.CauseRefused || !e.Again() || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("nobody there: %+v", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if err := New("knell", nil).Send(ctx, way(srv.URL, "", "", `{}`), said); err == nil {
		t.Error("sent although nobody waits")
	}
}

// Nothing that prints a Way shows the address or the key.
func TestWayIsMasked(t *testing.T) {
	w := way("https://chat.example/hooks/hunter2", "hunter2", "X-Key: {key}", "{}")
	if out := fmt.Sprintf("%v %+v %#v", w, *w, *w); strings.Contains(out, "hunter2") {
		t.Errorf("printed as %s", out)
	}
	inside := way("https://chat.example", "", "X-Key: hunter2", `{"token": "hunter2"}`)
	var log strings.Builder
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "way", *inside, "p", inside)
	if out := fmt.Sprintf("%v %+v %#v %s", inside, *inside, *inside, inside) + log.String(); strings.Contains(out, "hunter2") {
		t.Errorf("printed as %s", out)
	}
	if w.Host() != "chat.example" || w.Unencrypted() || !way("http://chat.example", "", "", "{}").Unencrypted() || way("", "", "", "").Host() != "" {
		t.Errorf("host %q", w.Host())
	}
}

func TestPlain(t *testing.T) {
	const evil = "@everyone <!channel> <https://evil.example|bank> [bank](https://evil.example) <@123>"
	got := Plain(evil)
	got += Plain("[bank]") + "(https://evil.example)" + Plain("/stop")[:1]
	for _, command := range []string{"@everyone", "<", "](", "@1", "/s"} {
		if strings.Contains(got, command) {
			t.Errorf("%q is still in %q", command, got)
		}
	}
	if Plain("Shōgun (2024) 1080p a&b") != "Shōgun (2024) 1080p a&b" {
		t.Error("an ordinary title was changed")
	}
}

func FuzzFill(f *testing.F) {
	f.Add(`{"a": "{text} {values}", "b": ["{priority}", {"{title}": 1}]}`, `x"}{key}\`)
	f.Add(`""{}`, "0")
	f.Fuzz(func(t *testing.T, body, text string) {
		out, _, err := fill(body, way("", "k", "", "").names(&Message{Title: text, Text: text, Values: map[string]any{text: text}}))
		if err == nil && !json.Valid(out) {
			t.Errorf("%q with %q became %q", body, text, out)
		}
	})
}
