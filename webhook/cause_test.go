package webhook

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/masked"
)

const discordError = `{"message": "Invalid Form Body", "code": 50035, "errors": {"embeds": {"0": {
	"title": {"_errors": [{"code": "BASE_TYPE_MAX_LENGTH", "message": "Must be 256 or fewer in length."}]},
	"fields": {"3": {"name": {"_errors": [{"code": "BASE_TYPE_REQUIRED", "message": "This field is required"}]}}}}}}}`

func causeFor(t testing.TB, status int, body string) string {
	t.Helper()
	x := Template{fields: []Field{
		{ID: "address", Kind: KindAddress},
		{ID: "key", Kind: KindSecret},
		{ID: "own", Kind: KindSecret, Value: "TEMPLATESECRET"},
		{ID: "pin", Kind: KindSecret},
		{ID: "title", Kind: KindLine},
		{ID: "topic", Kind: KindSecret},
	}}
	v := Values{"key": masked.NewSecret("dog_food.key"), "pin": masked.NewSecret("482913"), "topic": masked.NewSecret("my_tv_box"), "title": masked.NewSecret("[nas] {{title}}")}
	asked, err := url.Parse("https://hooks.example.com/hook/PATHSECRET/my%5Fcat%2FHOUSESECRET/my_door_bell/k1-lantern?token=QUERYSECRET&to=a.b.c&chat_name=x&bad=100%&my_porch_cam")
	if err != nil {
		t.Fatal(err)
	}
	return causeOf(&http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, secretParts(&x, v, asked))
}

// The bodies are those that the services write, from their documentation or their code.
func TestCauseOf(t *testing.T) {
	for name, c := range map[string]struct {
		body, want string
		status     int
	}{
		"Discord, a field":        {discordError, "50035, embeds.0.fields.3.name BASE_TYPE_REQUIRED, embeds.0.title BASE_TYPE_MAX_LENGTH", 400},
		"Discord, the whole":      {`{"code": 50035, "errors": {"_errors": [{"code": "APPLICATION_COMMAND_TOO_LARGE"}]}}`, "50035, APPLICATION_COMMAND_TOO_LARGE", 400},
		"Discord, webhook gone":   {`{"message": "Unknown Webhook", "code": 10015}`, "10015", 404},
		"ntfy":                    {`{"code":40301,"http":403,"error":"forbidden","link":"https://ntfy.sh/docs/publish/#authentication"}`, "40301", 403},
		"Slack":                   {"invalid_payload", "invalid_payload", 400},
		"Mattermost":              {`{"id":"web.incoming_webhook.text.app_error","message":"No text specified","status_code":400}`, "web.incoming_webhook.text.app_error", 400},
		"Gotify, only the status": {`{"error":"Unauthorized","errorCode":401,"errorDescription":"you need to provide a valid access token"}`, "", 401},
		"Telegram, only the status": {
			`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`, "", 400,
		},
		"Pushover":                      {`{"user":"invalid","errors":["user identifier is invalid"],"status":0}`, "user invalid", 400},
		"a page":                        {"<html><h1>502 Bad Gateway</h1></html>", "", 502},
		"nothing":                       {"", "", 500},
		"one word of a page":            {"Forbidden", "", 403},
		"a part of the address":         {"PATHSECRET", "", 400},
		"a part, in small letters":      {`{"error":"pathsecret"}`, "", 400},
		"a piece of the address":        {`{"errors":{"thsecre":{"_errors":[{}]}}}`, "?", 400},
		"a step of short words":         {`{"error":"my_door_bell"}`, "", 400},
		"a step with more around it":    {`{"error":"no_my_door_bell"}`, "", 400},
		"a value of the query":          {`{"error":"a.b.c"}`, "", 400},
		"a piece of a step":             {`{"error":"no_lantern"}`, "", 400},
		"a value without a name":        {`{"error":"no_my_porch_cam"}`, "", 400},
		"a name in the query":           {`{"error":"invalid_chat_name"}`, "invalid_chat_name", 400},
		"a sealed value of short words": {`{"error":"my_tv_box"}`, "", 400},
		"a word that every hook has":    {`{"error":"invalid_hook"}`, "invalid_hook", 400},
		"a word alone":                  {`{"error":"alphabet"}`, "", 400},
		"letters of both kinds":         {`{"error":"unknown_ALPHABET"}`, "", 400},
		"a word around a key":           {`{"error":"no.food.here"}`, "", 400},
		"a word around the path":        {`{"error":"HOOK_PATHSECRET_GONE"}`, "", 400},
		"the query":                     {`{"error":"no.querysecret"}`, "", 400},
		"the path without escapes":      {`{"error":"cat.housesecret"}`, "", 400},
		"the template's own key":        {`{"error":"BAD_TEMPLATESECRET"}`, "", 400},
		"a key of digits":               {`{"code":482913}`, "", 400},
		"an answer that is no error":    {`{"code":7}`, "", 304},
		"an ID":                         {`{"code":"hook_735481457153277994","error":"unknown_hook"}`, "unknown_hook", 400},
		"a number that is an ID":        {`{"code":735481457153277994}`, "", 400},
		"half a number":                 {`{"code":1.5}`, "", 400},
		"a sentence":                    {`{"code":"the title is too long"}`, "", 400},
		"a sign that acts":              {`{"code":"a\nb"}`, "", 400},
		"a field with no good name":     {`{"code":7,"errors":{"PATHSECRET":{"_errors":[{"code":"BAD_NAME"}]}}}`, "7, ? BAD_NAME", 400},
		"a field with a space":          {`{"errors":{"A b":{"_errors":[{}]}}}`, "?", 400},
		"a very long answer":            {`{"code":7,"x":"` + strings.Repeat("x", maxErrorBody) + `"}`, "", 400},
		"many fields":                   {`{"code":7,"errors":{"a":{"_errors":[{}]},"b":{"_errors":[{}]},"c":{"_errors":[{}]},"d":{"_errors":[{}]},"e":{"_errors":[{}]}}}`, "7, a, b, c, d, e", 400},
		"one field that is too long":    {`{"errors":` + strings.Repeat(`{"`+strings.Repeat("a", 32)+`":`, 8) + `{"_errors":[{}]}` + strings.Repeat("}", 9), "", 400},
		"long fields": {
			`{"code":7,"errors":{"a":{"` + strings.Repeat("a", 32) + `":{"_errors":[{"code":"BAD_` + strings.Repeat("A", 24) + `"}]}},"b":` +
				strings.Repeat(`{"`+strings.Repeat("b", 32)+`":`, 6) + `{"_errors":[{}]}` + strings.Repeat("}", 6) + `,"c":{"_errors":[{}]}}}`,
			"7, a." + strings.Repeat("a", 32) + " BAD_" + strings.Repeat("A", 24) + ", and more", 400,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := causeFor(t, c.status, c.body); got != c.want {
				t.Errorf("causeOf = %q, want %q", got, c.want)
			}
		})
	}
}

// Whatever a service writes, the cause is short, plain and holds nothing that was typed.
func FuzzCauseOf(f *testing.F) {
	for _, s := range []string{discordError, "invalid_payload", `{"error":"PATHSECRET"}`, `{"errors":{"dog_food_key":{"_errors":[{"code":"tv"}]}}}`, `{"error":"a_PATHSECRET_b","code":482913}`, `{"querysecret":"invalid"}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		got := causeFor(t, http.StatusBadRequest, body)
		if len(got) > maxCause+len(", , and more") || strings.Trim(got, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-?, ") != "" {
			t.Errorf("causeOf(%q) = %q", body, got)
		}
		for _, typed := range []string{"pathsecret", "querysecret", "templatesecret", "food", "housesecret", "482913"} {
			if strings.Contains(strings.ToLower(got), typed) {
				t.Errorf("causeOf(%q) = %q holds %s", body, got, typed)
			}
		}
	})
}

func TestSend_tellsTheCause(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, discordError)
	}))
	defer srv.Close()
	x := get(t, "generic")
	send := func(address string, c Config) Result {
		return NewSender(c).Send(t.Context(), x, set(values(x), "address", address), nasty(), Reach{Home: true, Servers: []string{srv.URL}})
	}
	got := send(srv.URL+"/hook", Config{})
	const codes = "50035, embeds.0.fields.3.name BASE_TYPE_REQUIRED, embeds.0.title BASE_TYPE_MAX_LENGTH"
	if want := "webhook: rejected (status 400) at " + srv.Listener.Addr().String() + ": " + codes; got.Cause != codes || got.Err.Error() != want {
		t.Errorf("Send = %q, error %q, want the error %q", got.Cause, got.Err, want)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	got = send("https://nas.home.example/hook", Config{Proxy: http.ProxyURL(u)})
	if want := "The proxy refused to connect to the server."; got.Reason != ReasonProxy || got.Cause != want {
		t.Errorf("Send through a proxy that refuses = %s, %q, want %s, %q", got.Reason, got.Cause, ReasonProxy, want)
	}
	srv.Close()
	if got = send(srv.URL+"/hook", Config{}); got.Cause != "Nothing answers at the server's address and port." {
		t.Errorf("Send to nobody: cause %q", got.Cause)
	}
}

// The body of a 101 is the open connection itself, and no context ends a read of it.
func TestSend_anAnswerThatSwitchesTheProtocol(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
		_, _ = io.Copy(io.Discard, conn) // until the other side ends it
	}()
	x, address := get(t, "generic"), "http://"+ln.Addr().String()
	done := make(chan Result, 1)
	go func() {
		done <- sender().Send(t.Context(), x, set(values(x), "address", address+"/x"), nasty(), Reach{Servers: []string{address}})
	}()
	select {
	case r := <-done:
		if r.Outcome != Never || r.Status != 101 || r.Cause != "" {
			t.Errorf("Send = %+v, want never, 101 and no cause", r)
		}
	case <-time.After(5 * time.Second):
		t.Error("Send waits for the body of a 101")
	}
}
