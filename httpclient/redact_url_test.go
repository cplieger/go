package httpclient

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/core/urlform"
)

// A line of a failed call and the refusal of a redirect write one place in one way.
func TestOneOriginReadsOneWay(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"https://NAS.example:443/a", "http://nas.example:443", "http://[2001:DB8::1]:80/", "http://[fe80::1%25eth0]:8989/", "https://b\u00fccher.example"} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if line, refusal := urlform.LogOrigin(raw), originOf(u); line != refusal {
			t.Errorf("%s reads %q in a line and %q in a refusal", raw, line, refusal)
		}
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

// TestReductionNeverNilsAFailure pins the floor under LogSafeError: a non-nil
// error never comes back nil, and carries no part of the URL. A *url.Error
// whose Err is nil, or a nil *url.Error, which net/http never builds, would
// otherwise read as a success.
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
	for name, in := range inputs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := LogSafeError(in)
			if got == nil {
				t.Fatalf("LogSafeError(%s) = nil, want a non-nil error", name)
			}
			for _, leak := range leaks {
				if strings.Contains(got.Error(), leak) {
					t.Errorf("LogSafeError(%s) leaked %q: %q", name, leak, got.Error())
				}
			}
		})
	}
}
