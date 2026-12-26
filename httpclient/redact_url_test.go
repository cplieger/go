package httpclient

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
)

func TestRedactOrigin(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"query dropped", "https://tautulli.example/api/v2?apikey=supersecret&cmd=get_history", "https://tautulli.example"},
		{"userinfo dropped", "https://user:hunter2@example.com/path", "https://example.com"},
		{"username-only token dropped", "https://sk_live_abc123@prowlarr.example/1/api", "https://prowlarr.example"},
		{"path secret dropped", "https://hooks.example/api/webhooks/1/tok3n-abc123", "https://hooks.example"},
		{"fragment dropped", "https://example.com/p#secretfrag", "https://example.com"},
		{"port kept", "http://127.0.0.1:8080/healthz", "http://127.0.0.1:8080"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactOrigin(tc.in); got != tc.want {
				t.Errorf("redactOrigin(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRedactOrigin_unparseableYieldsPlaceholder(t *testing.T) {
	got := redactOrigin("://\x7f-not-a-url")
	if got != "[unparseable url]" {
		t.Errorf("redactOrigin(bad) = %q, want %q", got, "[unparseable url]")
	}
}

func TestLogSafeError(t *testing.T) {
	if LogSafeError(nil) != nil {
		t.Fatal("LogSafeError(nil) should be nil")
	}

	// A transport *url.Error embeds the full URL; LogSafeError drops it.
	ue := &url.Error{
		Op:  "Get",
		URL: "https://example.com/p?apikey=supersecret",
		Err: errors.New("dial tcp: connection refused"),
	}
	got := LogSafeError(ue)
	if strings.Contains(got.Error(), "supersecret") || strings.Contains(got.Error(), "example.com") {
		t.Errorf("LogSafeError leaked URL: %q", got.Error())
	}
	// The cause is text net/http did not write, so it renders as the opaque
	// class and stays reachable by identity.
	if got.Error() != "transport failure" {
		t.Errorf("LogSafeError = %q, want the opaque class %q", got, "transport failure")
	}
	if !errors.Is(got, ue.Err) {
		t.Errorf("LogSafeError = %q no longer reaches its cause", got)
	}

	// A *StatusError passes through (its Error() already redacts) and the
	// unwrap chain is preserved.
	se := newStatusError(&http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}}, "https://example.com/p?apikey=supersecret")
	got2 := LogSafeError(se)
	if _, ok := errors.AsType[*StatusError](got2); !ok {
		t.Error("LogSafeError(*StatusError) broke the unwrap chain")
	}
	if strings.Contains(got2.Error(), "supersecret") {
		t.Errorf("StatusError still leaked the secret: %q", got2.Error())
	}
}

func TestRedactTransportError_unwraps_url_error_and_drops_url(t *testing.T) {
	ue := &url.Error{
		Op:  "Get",
		URL: "https://user:pw@host.example/api?apikey=supersecret",
		Err: errors.New("dial tcp: connection refused"),
	}
	got := RedactTransportError(ue, "fetch", "supersecret")
	if got == nil {
		t.Fatal("RedactTransportError(*url.Error) = nil, want error")
	}
	msg := got.Error()
	for _, leak := range []string{"supersecret", "host.example", "apikey", "pw"} {
		if strings.Contains(msg, leak) {
			t.Errorf("RedactTransportError leaked %q: %q", leak, msg)
		}
	}
	if msg != "fetch: transport failure" {
		t.Errorf("RedactTransportError = %q, want the prefix over the opaque class", msg)
	}
	if !errors.Is(got, ue.Err) {
		t.Errorf("RedactTransportError = %q no longer reaches its cause", msg)
	}
}

// TestReductionNeverNilsAFailure pins the floor under both *url.Error
// reductions: a NON-nil error never comes back nil. A *url.Error whose Err is
// nil (net/http never builds one, but errors.As matches whatever a caller
// hands in) used to reduce to that nil field — so Do logged a failed attempt
// with an empty "error" value, and a consumer returning the reduced error as
// its own reported the failure as a success. A typed-nil *url.Error panicked
// on the same path, and RedactTransportError panicked calling Error() on the
// nil it had just produced. The stand-in must also carry no part of the URL.
func TestReductionNeverNilsAFailure(t *testing.T) {
	t.Parallel()
	const rawURL = "https://t0ken@webhook.example/api/webhooks/1/s3cr3t?apikey=k3y"
	leaks := []string{"t0ken", "s3cr3t", "k3y", "webhook.example"}

	var typedNil *url.Error
	inputs := map[string]error{
		"nil cause":            &url.Error{Op: "Post", URL: rawURL},
		"nil cause wrapped":    fmt.Errorf("delivering notification: %w", &url.Error{Op: "Post", URL: rawURL}),
		"typed-nil *url.Error": typedNil,
	}
	// prefix/secret combinations matter: an empty prefix with a non-empty
	// secret is the shape that panicked (Error() on the nil cause), and an
	// empty prefix with an empty secret is the LogSafeError-equivalent path.
	reductions := map[string]func(error) error{
		"LogSafeError":                    LogSafeError,
		"RedactTransportError(no prefix)": func(e error) error { return RedactTransportError(e, "", "") },
		"RedactTransportError(prefix)":    func(e error) error { return RedactTransportError(e, "fetch", "") },
		"RedactTransportError(secret)":    func(e error) error { return RedactTransportError(e, "", "s3cr3t") },
		"RedactTransportError(both)":      func(e error) error { return RedactTransportError(e, "fetch", "s3cr3t") },
		"RedactSecret":                    func(e error) error { return RedactSecret(e, "s3cr3t") },
	}
	for inName, in := range inputs {
		for redName, reduce := range reductions {
			t.Run(inName+"/"+redName, func(t *testing.T) {
				t.Parallel()
				got := reduce(in)
				if got == nil {
					t.Fatalf("%s(%s) = nil, want a non-nil error (a nil erases the diagnostic and reads as success)", redName, inName)
				}
				for _, leak := range leaks {
					if strings.Contains(got.Error(), leak) {
						t.Errorf("%s(%s) leaked %q: %q", redName, inName, leak, got.Error())
					}
				}
			})
		}
	}
}

func TestRedactSecret_replaces_secret_occurrences(t *testing.T) {
	got := RedactSecret(errors.New("auth failed: apikey=supersecret123 rejected"), "supersecret123")
	if got == nil {
		t.Fatal("RedactSecret = nil, want error")
	}
	msg := got.Error()
	if strings.Contains(msg, "supersecret123") {
		t.Errorf("RedactSecret = %q, must not contain the secret", msg)
	}
	if msg != classTransport {
		t.Errorf("RedactSecret = %q, want the opaque class: a foreign error's words are never kept", msg)
	}
}

// A secret as large as envx reads one is taken out like any other.
func TestRedactSecretString_large_secret(t *testing.T) {
	secret := strings.Repeat("k/", 1<<19)
	if got := RedactSecretString(`{"key":"`+strings.ReplaceAll(secret, "/", `\/`)+`"}`, Secret(secret)); got != `{"key":"REDACTED"}` {
		t.Errorf("RedactSecretString() kept %d bytes, want the secret replaced", len(got))
	}
}

// The prefix of an error is text a caller took from an answer or an address too.
func TestRedactTransportError_prefix_with_an_encoded_secret(t *testing.T) {
	for _, prefix := range []string{`{"key":"\u0061\/b+c="}`, "GET /x?apikey=%61%2Fb%2bc%3D"} {
		got := RedactTransportError(syscall.ECONNRESET, prefix, "a/b+c=").Error()
		if !strings.Contains(got, "REDACTED") || strings.Contains(got, "c%3D") || strings.Contains(got, "c=") {
			t.Errorf("RedactTransportError(err, %q, secret) = %q, want the secret taken out of the prefix", prefix, got)
		}
	}
}

// TestRedactSecretString pins the string-level redaction primitive: every
// occurrence of a non-empty secret becomes "REDACTED", an empty secret is a
// no-op, and an absent secret leaves the string unchanged.
func TestRedactSecretString(t *testing.T) {
	tests := []struct {
		name   string
		s      string
		secret Secret
		want   string
	}{
		{"single occurrence", "body key=abc123 end", "abc123", "body key=REDACTED end"},
		{"multiple occurrences", "abc123 and abc123", "abc123", "REDACTED and REDACTED"},
		{"secret absent", "nothing to see here", "abc123", "nothing to see here"},
		{"empty secret is a no-op", "keep abc123 intact", "", "keep abc123 intact"},
		{"empty input", "", "abc123", ""},
		{"in JSON", `{"error":"bad key p\"a\\s<s"}`, `p"a\s<s`, `{"error":"bad key REDACTED"}`},
		{"in JSON escaped for HTML", `{"error":"bad key p\"a\\s\u003cs"}`, `p"a\s<s`, `{"error":"bad key REDACTED"}`},
		{"in a query", "GET /x?apikey=a%2Fb%2Bc%3D&n=1", "a/b+c=", "GET /x?apikey=REDACTED&n=1"},
		{"in a path", "GET /hooks/a%2Fb+c=/now", "a/b+c=", "GET /hooks/REDACTED/now"},
		{"as it is and in JSON", "a&b {\"key\":\"a\\u0026b\"}", "a&b", `REDACTED {"key":"REDACTED"}`},
		{"in JSON that escapes the slash", `{"key":"a\/b+c="}`, "a/b+c=", `{"key":"REDACTED"}`},
		{"in JSON that escapes the plus", `{"key":"a/b\u002Bc="}`, "a/b+c=", `{"key":"REDACTED"}`},
		{"in a query with small digits", "apikey=a%2fb%2bc%3d&n=1", "a/b+c=", "apikey=REDACTED&n=1"},
		{"in a query with a plus for a space", "q=a+b%26c", "a b&c", "q=REDACTED"},
		{"a letter outside the BMP", `{"key":"k\ud83d\uDE00!"}`, "k\U0001F600!", `{"key":"REDACTED"}`},
		{"lines in JSON", `{"pem":"-----\nMII/a\n"}`, "-----\nMII/a\n", `{"pem":"REDACTED"}`},
		{"a tab in JSON", `{"key":"a\tb"}`, "a\tb", `{"key":"REDACTED"}`},
		{"a backslash at both ends", `{"key":"\\k\\"}`, `\k\`, `{"key":"REDACTED"}`},
		{"another secret", `{"key":"a\/bxc="}`, "a/b+c=", `{"key":"a\/bxc="}`},
		{"letters and digits as JSON codes", `{"key":"\u0061b\u0031\u00323"}`, "ab123", `{"key":"REDACTED"}`},
		{"letters and digits as URL codes", "apikey=%61b%312%33&n=1", "ab123", "apikey=REDACTED&n=1"},
		{"a run of backslashes as it is and in JSON", `\\\ {"key":"\\\\\\"}`, `\\\`, `REDACTED {"key":"REDACTED"}`},
		{"a byte that is no UTF-8, as it is, in JSON and in a URL", "k\xff! k\\ufffd! k%FF%21", "k\xff!", "REDACTED REDACTED REDACTED"},
		{"an escape cut short", `{"key":"a\u002`, "a+b", `{"key":"a\u002`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactSecretString(tc.s, tc.secret); got != tc.want {
				t.Errorf("RedactSecretString(%q, %q) = %q, want %q", tc.s, tc.secret, got, tc.want)
			}
		})
	}
}

// TestRedactTransportError_prefix_controls_wrapping pins the prefix branch: an
// empty prefix returns the reduced cause, a non-empty one renders
// "prefix: cause" with the secret redacted from the prefix, and the chain is
// kept either way.
func TestRedactTransportError_prefix_controls_wrapping(t *testing.T) {
	base := error(syscall.ECONNREFUSED)
	if got := RedactTransportError(base, "fetch k3y", "k3y"); got.Error() != "fetch REDACTED: connection refused" || !errors.Is(got, base) {
		t.Errorf(`RedactTransportError(err, "fetch k3y", "k3y") = %q, want the redacted prefix over the kept cause`, got.Error())
	}
	if got := RedactTransportError(base, "", ""); got.Error() != "connection refused" {
		t.Errorf(`RedactTransportError(err, "", "") = %q, want %q`, got.Error(), "connection refused")
	}
	if got := RedactTransportError(base, "fetch", ""); got.Error() != "fetch: connection refused" {
		t.Errorf(`RedactTransportError(err, "fetch", "") = %q, want %q`, got.Error(), "fetch: connection refused")
	}
}
