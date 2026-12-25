package httpclient

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/textproto"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"
)

// everyRendering is what the ways to log an error make of it.
func everyRendering(t *testing.T, err error) string {
	t.Helper()
	var out bytes.Buffer
	slog.New(slog.NewTextHandler(&out, nil)).Error("x", "error", err, "errs", []error{err})
	slog.New(slog.NewJSONHandler(&out, nil)).Error("x", "error", err, "errs", []error{err})
	fmt.Fprintf(&out, "%s|%v|%+v|%#v|%q", err, err, err, err, err)
	if err := json.NewEncoder(&out).Encode(err); err != nil {
		t.Fatal(err)
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		fmt.Fprintf(&out, "|%v", e)
	}
	return out.String()
}

// The address of a request, a Discord webhook or a Plex call with its key, is in
// no text of a reduced error, however it was wrapped.
func TestLogSafeErrorNeverShowsTheAddress(t *testing.T) {
	t.Parallel()
	const address = "https://user:tok3n-pw@api.example/webhooks/1/tok3n-path?X-Plex-Token=tok3n-query"
	request := func(err error) error { return &url.Error{Op: "Get", URL: address, Err: err} }
	for name, tc := range map[string]struct {
		in   error
		want string
	}{
		"refused":                 {request(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}), "connection refused"},
		"wrapped by the app":      {fmt.Errorf("posting to %s: %w", address, request(io.ErrUnexpectedEOF)), "unexpected EOF"},
		"two in one":              {fmt.Errorf("%w, then %w", errors.New(address), request(syscall.ECONNRESET)), "connection reset by peer"},
		"marked":                  {Permanent(request(syscall.ECONNRESET)), "connection reset by peer"},
		"an attempt's end":        {AttemptTimeout(request(context.DeadlineExceeded)), "timed out"},
		"canceled":                {request(context.Canceled), "context canceled"},
		"a client in a client":    {request(request(io.EOF)), "the server closed the connection before it answered"},
		"a name not found":        {request(&net.DNSError{Name: "tok3n.example", Err: "no such host", IsNotFound: true}), "the host name did not resolve"},
		"nothing known":           {request(errors.New("tok3n in words of a RoundTripper")), "transport failure"},
		"no cause":                {&url.Error{Op: "Get", URL: address}, "transport failure"},
		"an address without end":  {request(&selfWrap{}), "transport failure"},
		"a bad address":           {parseError("https://api.example/tok3n/%zz"), "bad request url"},
		"a status":                {fmt.Errorf("tok3n: %w", NewStatusError(503, time.Minute)), "HTTP 503 Service Unavailable"},
		"a step of the transport": {&stageError{stage: "rewind request body", err: &fs.PathError{Op: "open", Path: "/tok3n", Err: syscall.ENOENT}}, "httpclient: rewind request body"},
		"tries that ran out":      {&exhaustedError{err: LogSafeError(request(syscall.ECONNREFUSED)), after: time.Second}, "retries exhausted after 1s: connection refused"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := LogSafeError(tc.in)
			if got.Error() != tc.want {
				t.Errorf("LogSafeError = %q, want %q", got, tc.want)
			}
			for _, secret := range []string{"tok3n", "api.example"} {
				if text := everyRendering(t, got); strings.Contains(text, secret) {
					t.Errorf("a rendering shows %q: %s", secret, text)
				}
			}
			if ue, ok := errors.AsType[*url.Error](got); ok {
				t.Errorf("errors.As gives the *url.Error %v", ue)
			}
			if ne, ok := errors.AsType[net.Error](got); ok && strings.Contains(ne.Error(), "tok3n") {
				t.Errorf("errors.As gives a net.Error that reads %v", ne)
			}
			if again := LogSafeError(got); again != got {
				t.Errorf("a second LogSafeError gave another error: %v", again)
			}
		})
	}
	if LogSafeError(nil) != nil {
		t.Error("LogSafeError(nil) is not nil")
	}
}

func parseError(address string) error {
	_, err := url.Parse(address)
	return err
}

// What a server sent is in no text either: errors of net/http, crypto and
// textproto quote it.
func TestLogSafeErrorNeverShowsAServersWords(t *testing.T) {
	t.Parallel()
	named := &x509.Certificate{DNSNames: []string{operand + ".example"}}
	for name, tc := range map[string]struct {
		in   error
		want string
	}{
		"a header":             {textproto.ProtocolError("malformed MIME header line: " + operand), "malformed response header"},
		"names in certificate": {x509.HostnameError{Certificate: named, Host: "api.example"}, "tls: certificate is not valid for the host"},
		"an unknown authority": {x509.UnknownAuthorityError{Cert: named}, "tls: certificate signed by unknown authority"},
		"an old certificate":   {x509.CertificateInvalidError{Cert: named, Reason: x509.Expired}, "tls: certificate is not valid"},
		"a Location":           {errors.New("failed to parse Location header " + operand), "transport failure"},
		"a status line":        {errors.New("malformed HTTP response " + operand), "transport failure"},
		"a proxy's words":      {&net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New(operand)}, "httpclient: proxy connect failed: proxy_dial_failed"},
		"a file's name":        {&fs.PathError{Op: "read", Path: operand, Err: io.ErrClosedPipe}, "file operation failed"},
	} {
		got := LogSafeError(&url.Error{Op: "Get", URL: "https://api.example/", Err: tc.in})
		if got.Error() != tc.want {
			t.Errorf("%s: LogSafeError = %q, want %q", name, got, tc.want)
		}
		if text := everyRendering(t, got); strings.Contains(text, operand) {
			t.Errorf("%s: a rendering shows the server's words: %s", name, text)
		}
	}
}

// A reduced error answers what the original does.
func TestLogSafeErrorKeepsTheAnswers(t *testing.T) {
	t.Parallel()
	own := &says{transient: true, wait: time.Second}
	in := Permanent(fmt.Errorf("fetch: %w", errors.Join(own, io.ErrUnexpectedEOF, NewStatusError(404, 0))))
	got := LogSafeError(in)
	if found, ok := errors.AsType[*says](got); !ok || found != own {
		t.Error("errors.As does not reach the app's own error")
	}
	if hint, ok := errors.AsType[RetryAfterHint](got); !ok || hint.RetryAfterHint() != time.Second {
		t.Error("errors.As does not reach the wait")
	}
	if status, ok := errors.AsType[*StatusError](got); !ok || status.Code != 404 {
		t.Error("errors.As does not reach the status")
	}
	if !errors.Is(got, io.ErrUnexpectedEOF) || !IsPermanent(got) || CauseOf(got) != CauseOf(in) {
		t.Error("errors.Is, IsPermanent or CauseOf changed")
	}
	tunnel, ok := errors.AsType[*ProxyConnectError](LogSafeError(&url.Error{Op: "Get", URL: "x", Err: refusedDial()}))
	if !ok || tunnel.ProxyConnectReason() != ProxyDialFailed {
		t.Error("errors.As does not reach the failure at the proxy")
	}
}
