package webhook

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked"
)

const discordError = `{"message": "Invalid Form Body", "code": 50035, "errors": {"embeds": {"0": {
	"title": {"_errors": [{"code": "BASE_TYPE_MAX_LENGTH", "message": "Must be 256 or fewer in length."}]},
	"fields": {"3": {"name": {"_errors": [{"code": "BASE_TYPE_REQUIRED", "message": "This field is required"}]}}}}}}}`

func causeFor(status int, body string) string {
	v := Values{
		"address": masked.NewSecret("https://hooks.example.com/hook/PATHSECRET"),
		"key":     masked.NewSecret("dog_food_key"), "topic": masked.NewSecret("tv"),
	}
	return causeOf(&http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, v)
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
		"Gotify, only the status": {`{"error":"Unauthorized","errorCode":401,"errorDescription":"you need to provide a valid access token"}`, "Unauthorized", 401},
		"Telegram, only the status": {
			`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`, "", 400,
		},
		"Pushover, sentences alone":  {`{"user":"invalid","errors":["user identifier is invalid"],"status":0}`, "", 400},
		"a page":                     {"<html><h1>502 Bad Gateway</h1></html>", "", 502},
		"nothing":                    {"", "", 500},
		"one word of a page":         {"Forbidden", "", 403},
		"a part of the address":      {"PATHSECRET", "", 400},
		"a part, in small letters":   {`{"error":"pathsecret"}`, "", 400},
		"a word around a key":        {`{"error":"no.dog_food_key.here"}`, "", 400},
		"an ID":                      {`{"code":"hook_735481457153277994","error":"unknown"}`, "unknown", 400},
		"a number that is an ID":     {`{"code":735481457153277994}`, "", 400},
		"half a number":              {`{"code":1.5}`, "", 400},
		"a sentence":                 {`{"code":"the title is too long"}`, "", 400},
		"a sign that acts":           {`{"code":"a\nb"}`, "", 400},
		"a field with no good name":  {`{"code":7,"errors":{"PATHSECRET":{"_errors":[{"code":"BAD"}]}}}`, "7, ? BAD", 400},
		"a very long answer":         {`{"code":7,"x":"` + strings.Repeat("x", maxErrorBody) + `"}`, "", 400},
		"many fields":                {`{"code":7,"errors":{"a":{"_errors":[{}]},"b":{"_errors":[{}]},"c":{"_errors":[{}]},"d":{"_errors":[{}]},"e":{"_errors":[{}]}}}`, "7, a, b, c, d, e", 400},
		"one field that is too long": {`{"errors":{"` + strings.Repeat(strings.Repeat("a", 60)+`":{"`, 5) + `b":{"_errors":[{}]}` + strings.Repeat("}", 6) + "}", "", 400},
		"long fields": {
			`{"code":7,"errors":{"` + strings.Repeat("a", 64) + `":{"` + strings.Repeat("b", 64) + `":{"_errors":[{}]}},"` + strings.Repeat("c", 64) + `":{"` + strings.Repeat("d", 64) + `":{"_errors":[{}]}}}}`,
			"7, " + strings.Repeat("a", 64) + "." + strings.Repeat("b", 64) + ", and more", 400,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := causeFor(c.status, c.body); got != c.want {
				t.Errorf("causeOf = %q, want %q", got, c.want)
			}
		})
	}
}

// Whatever a service writes, the cause is short, plain and holds nothing that was typed.
func FuzzCauseOf(f *testing.F) {
	for _, s := range []string{discordError, "invalid_payload", `{"error":"PATHSECRET"}`, `{"errors":{"dog_food_key":{"_errors":[{"code":"tv"}]}}}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		got := causeFor(http.StatusBadRequest, body)
		if len(got) > maxCause+len(", , and more") || strings.Trim(got, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-?, ") != "" {
			t.Errorf("causeOf(%q) = %q", body, got)
		}
		for _, typed := range []string{"pathsecret", "dog_food_key", "hooks.example"} {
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
