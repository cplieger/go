package imagecache

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
)

const upstreamURL = "https://user:pa55@upstream.example/poster?apikey=s3cr3t"

// netTimeout is a net.Error that reports a timeout, as an http.Client's own
// Timeout does.
type netTimeout struct{}

func (netTimeout) Error() string   { return "i/o timeout at " + upstreamURL }
func (netTimeout) Timeout() bool   { return true }
func (netTimeout) Temporary() bool { return true }

func jsonSyntaxError(t *testing.T) error {
	t.Helper()
	var v any
	err := json.Unmarshal([]byte("{"+upstreamURL), &v)
	if err == nil {
		t.Fatal("json.Unmarshal(garbage) = nil, want an error")
	}
	return err
}

// A failed Fetch whose error holds no operating system reason logs a fixed
// class word, never an empty reason and never the error's text.
func TestFetchFailedNamesClass(t *testing.T) {
	wrap := func(err error) error { return &url.Error{Op: "Get", URL: upstreamURL, Err: err} }
	cases := []struct {
		err  func(t *testing.T) error
		name string
		want string
	}{
		{name: "canceled", want: "canceled", err: func(*testing.T) error { return wrap(context.Canceled) }},
		{name: "context deadline", want: "timeout", err: func(*testing.T) error { return wrap(context.DeadlineExceeded) }},
		{name: "deadline exceeded", want: "timeout", err: func(*testing.T) error { return wrap(os.ErrDeadlineExceeded) }},
		{name: "client timeout", want: "timeout", err: func(*testing.T) error { return wrap(netTimeout{}) }},
		{name: "dns", want: "dns", err: func(*testing.T) error {
			return wrap(&net.DNSError{Err: "no such host", Name: "upstream.example", IsNotFound: true})
		}},
		{name: "unknown authority", want: "tls", err: func(*testing.T) error { return wrap(x509.UnknownAuthorityError{}) }},
		{name: "hostname mismatch", want: "tls", err: func(*testing.T) error { return wrap(x509.HostnameError{Host: "upstream.example"}) }},
		{name: "alert", want: "tls", err: func(*testing.T) error { return wrap(tls.AlertError(40)) }},
		{name: "record header", want: "tls", err: func(*testing.T) error {
			return wrap(tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"})
		}},
		{name: "unexpected eof", want: "eof", err: func(*testing.T) error { return wrap(io.ErrUnexpectedEOF) }},
		{name: "eof", want: "eof", err: func(*testing.T) error { return wrap(io.EOF) }},
		{name: "json syntax", want: "decode", err: func(t *testing.T) error { return fmt.Errorf("lookup %s: %w", upstreamURL, jsonSyntaxError(t)) }},
		{name: "json type", want: "decode", err: func(*testing.T) error {
			return fmt.Errorf("lookup %s: %w", upstreamURL, &json.UnmarshalTypeError{Value: "string", Field: upstreamURL})
		}},
		{name: "status", want: "other", err: func(*testing.T) error { return errors.New("GET " + upstreamURL + ": HTTP 500") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.err(t)
			c, _, buf := canaryCache(t, func(context.Context, Key) (Image, bool, error) { return Image{}, false, err })
			c.fetchChecked(t.Context(), Key{Space: "s", ID: "1", File: "f"})
			assertLogFree(t, buf.String(), `msg=imagecache.fetch.failed space=s file=f reason=`+tc.want+"\n",
				"pa55", "s3cr3t", "upstream.example")
		})
	}
	t.Run("panic", func(t *testing.T) {
		c, _, buf := canaryCache(t, func(context.Context, Key) (Image, bool, error) { panic(upstreamURL) })
		c.fetchChecked(t.Context(), Key{Space: "s", ID: "1", File: "f"})
		assertLogFree(t, buf.String(), `msg=imagecache.fetch.failed space=s file=f reason=panic`+"\n",
			"pa55", "s3cr3t", "upstream.example")
	})
}

// Every line a flight logs bounds and sanitises the key parts it carries, as
// the store's lines do: a part is the caller's own string.
func TestFlightLinesSanitiseKeyParts(t *testing.T) {
	k := Key{Space: "api-key-" + strings.Repeat("A", 80), ID: "1", File: "poster\nforged=1"}
	wantSpace := "space=api-key-" + strings.Repeat("A", 53) + "..."
	png := "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 64)
	cases := []struct {
		fetch func(context.Context, Key) (Image, bool, error)
		ctx   func(t *testing.T) context.Context
		name  string
		msg   string
	}{
		{name: "not started", msg: "imagecache.fetch.unstarted", ctx: func(t *testing.T) context.Context {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			return ctx
		}},
		{name: "failed", msg: "imagecache.fetch.failed", fetch: func(context.Context, Key) (Image, bool, error) {
			return Image{}, false, errors.New("upstream down")
		}},
		{name: "dropped", msg: "imagecache.image.dropped", fetch: func(context.Context, Key) (Image, bool, error) {
			return Image{Type: "image/png\nforged=1", Data: []byte(png)}, true, nil
		}},
		{name: "panicked", msg: "imagecache.fetch.panicked", fetch: func(context.Context, Key) (Image, bool, error) { panic("boom") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _, buf := canaryCache(t, tc.fetch)
			ctx := t.Context()
			if tc.ctx != nil {
				ctx = tc.ctx(t)
			}
			c.fetchChecked(ctx, k)
			var line string
			for l := range strings.Lines(buf.String()) {
				if strings.Contains(l, "msg="+tc.msg+" ") {
					line = l
				}
			}
			if line == "" {
				t.Fatalf("log = %q, want a %q line", buf.String(), tc.msg)
			}
			if !strings.Contains(line, wantSpace) || !strings.Contains(line, `file="poster forged=1"`) {
				t.Errorf("line = %q, want %q and the file sanitised", line, wantSpace)
			}
			if strings.Contains(line, `\nforged`) {
				t.Errorf("line = %q, carries a part's newline", line)
			}
		})
	}
}
