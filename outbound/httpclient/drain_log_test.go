package httpclient_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/outbound/httpclient"
)

// webhookCredential is the path segment that IS the credential for a
// webhook-shaped URL (a Discord webhook token is the canonical case).
const webhookCredential = "verysecrettrailertoken"

// malformedTrailerServer serves one chunked response whose trailer section is
// missing its colon, so net/textproto rejects it while the BODY read is in
// flight and renders the offending bytes verbatim:
//
//	malformed MIME header: missing colon: "<remote bytes>"
//
// The trailer echoes the request URI, which is what an edge fronting a webhook
// does; for a webhook the path is the credential. This is the real net/http
// error path, not a synthetic error value: the point of the test is that the
// error text is authored by the far end and reaches a log line by itself.
func malformedTrailerServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n"+
					"Content-Type: text/plain\r\n"+
					"Trailer: X-Echo\r\n"+
					"Transfer-Encoding: chunked\r\n"+
					"\r\n"+
					"5\r\nhello\r\n"+
					"0\r\n"+
					"this-is-not-a-header"+req.URL.RequestURI()+"\r\n"+
					"\r\n")
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// cutBodyServer answers every request with status and a body cut short of its
// Content-Length, so draining it fails.
func cutBodyServer(t *testing.T, status string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 "+status+"\r\nContent-Length: 100\r\n\r\ncut short")
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// TestGetBytes_drains_on_its_logger swaps slog.Default; not parallel. A body
// GetBytes fails to drain, after a status it retries and after one it does
// not, is reported as one bare Debug record on its WithLogger, and nothing
// reaches slog.Default.
func TestGetBytes_drains_on_its_logger(t *testing.T) {
	var fallback bytes.Buffer
	swapDefaultLogger(t, bufLogger(&fallback))
	for _, status := range []string{"503 Service Unavailable", "404 Not Found"} {
		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		if _, err := httpclient.GetBytes(t.Context(), &http.Client{}, cutBodyServer(t, status)+"/",
			httpclient.WithMaxAttempts(1), httpclient.WithLogger(logger)); err == nil {
			t.Fatalf("%s: GetBytes = nil error, want the status", status)
		}
		var drains []string
		for line := range strings.Lines(buf.String()) {
			if strings.Contains(line, "failed to drain") {
				drains = append(drains, line)
			}
		}
		if len(drains) != 1 || !bareDebugLine(drains[0], "failed to drain response body") {
			t.Errorf("%s: drain records %q, want one Debug record with no attributes", status, drains)
		}
	}
	if fallback.Len() != 0 {
		t.Errorf("slog.Default received records:\n%s", fallback.String())
	}
}

// bareDebugLine reports whether line is one JSON record holding exactly the
// keys time, level and msg, once each, at level DEBUG with message msg.
func bareDebugLine(line, msg string) bool {
	dec := json.NewDecoder(strings.NewReader(line))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := map[string]string{}
	for dec.More() {
		tok, err := dec.Token()
		key, isKey := tok.(string)
		if err != nil || !isKey {
			return false
		}
		var value string
		if err := dec.Decode(&value); err != nil {
			return false
		}
		if _, dup := seen[key]; dup {
			return false
		}
		seen[key] = value
	}
	_, timed := seen["time"]
	return len(seen) == 3 && timed && seen["level"] == "DEBUG" && seen["msg"] == msg
}

// TestDrain_does_not_log_remote_authored_body_error swaps slog.Default; not parallel.
//
// Drain logs on the PACKAGE-level slog.Default(), which no httpclient option can
// reach: it takes no logger, and the client's WithLogger does not route this
// site. So a consumer whose request URL carries its credential in the path
// cannot close this by any caller-side move (knell could not, and hand-rolled
// a local drain instead). The body-read error's text is remote-authored, so
// the only fix is for the site to stop putting it in a record.
func TestDrain_does_not_log_remote_authored_body_error(t *testing.T) {
	srv := malformedTrailerServer(t)

	var buf bytes.Buffer
	swapDefaultLogger(t, bufLogger(&buf))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		srv+"/api/webhooks/1234567890/"+webhookCredential, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // DrainClose below closes it
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	httpclient.DrainClose(resp.Body)

	logged := buf.String()
	// The drain must be seen to fail, or the test proves nothing about the
	// path that logs.
	if !strings.Contains(logged, "failed to drain response body") {
		t.Fatalf("malformed trailer did not reach Drain's failure path; log was:\n%s", logged)
	}
	if strings.Contains(logged, webhookCredential) {
		t.Errorf("drain log leaked the credential from the request path:\n%s", logged)
	}
	// Nothing the far end authored may reach the record, credential-shaped or not.
	if strings.Contains(logged, "malformed MIME header") {
		t.Errorf("drain log carried remote-authored error text:\n%s", logged)
	}
}
