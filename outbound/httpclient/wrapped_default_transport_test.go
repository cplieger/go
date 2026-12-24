package httpclient

import (
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient/internal/wrapglobal"
)

// The test reruns its own binary with wrapglobal.Env set. This file's import
// makes Go initialize wrapglobal before httpclient (imports first), so
// httpclient's package variables meet a global that is not an
// *http.Transport, as they do in a program whose instrumentation package
// sorts before httpclient. Every constructor that takes no base must still
// work and send nothing through the wrapper.
func TestConstructors_work_when_DefaultTransport_was_wrapped_before_init(t *testing.T) {
	if os.Getenv(wrapglobal.Env) == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), wrapglobal.Env+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the run with a wrapped http.DefaultTransport failed: %v\n%s", err, out)
		}
		return
	}
	w, ok := http.DefaultTransport.(*wrapglobal.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is %T, want the wrapper", http.DefaultTransport)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	plain := httptest.NewServer(handler)
	t.Cleanup(plain.Close)
	tlsSrv := httptest.NewTLSServer(handler)
	t.Cleanup(tlsSrv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
	once := TransportConfig{MaxAttempts: -1}
	for _, c := range []struct {
		name, url string
		build     func() (http.RoundTripper, error)
	}{
		{"New", plain.URL, func() (http.RoundTripper, error) { return New(5 * time.Second).Transport, nil }},
		{"NewRetryRoundTripper(nil)", plain.URL, func() (http.RoundTripper, error) { return NewRetryRoundTripper(nil, once), nil }},
		{"zero RetryRoundTripper", plain.URL, func() (http.RoundTripper, error) { return &RetryRoundTripper{}, nil }},
		{"Transport", plain.URL, func() (http.RoundTripper, error) { return Transport(), nil }},
		{"CATransport", tlsSrv.URL, func() (http.RoundTripper, error) { return CATransport(ca) }},
	} {
		if err := getStatusOK(t, c.build, c.url); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if n := w.Requests.Load(); n != 0 {
		t.Errorf("the wrapper carried %d requests, want 0", n)
	}
}

func getStatusOK(t *testing.T, build func() (http.RoundTripper, error), url string) (err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panicked: %v", r)
		}
	}()
	rt, err := build()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: rt, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d, want 200", resp.StatusCode)
	}
	return nil
}
