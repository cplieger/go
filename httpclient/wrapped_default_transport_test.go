package httpclient

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2/internal/wrapglobal"
)

// The test reruns its own binary with wrapglobal.Env set. This file's import
// makes Go initialize wrapglobal before httpclient (imports first), so
// httpclient's package variables meet a global that is not an
// *http.Transport, as they do in a program whose instrumentation package
// sorts before httpclient. Every client built without a base must still work
// and send nothing through the wrapper.
func TestClients_work_when_DefaultTransport_was_wrapped_before_init(t *testing.T) {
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	t.Cleanup(srv.Close)
	once := TransportConfig{MaxAttempts: -1}
	for name, build := range map[string]func() *http.Client{
		"New":                       func() *http.Client { return New(5 * time.Second) },
		"NewRetryRoundTripper(nil)": func() *http.Client { return &http.Client{Transport: NewRetryRoundTripper(nil, once)} },
		"zero RetryRoundTripper":    func() *http.Client { return &http.Client{Transport: &RetryRoundTripper{}} },
	} {
		if err := getStatusOK(t, build, srv.URL); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := w.Requests.Load(); n != 0 {
		t.Errorf("the wrapper carried %d requests, want 0", n)
	}
}

func getStatusOK(t *testing.T, build func() *http.Client, url string) (err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panicked: %v", r)
		}
	}()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := build().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d, want 200", resp.StatusCode)
	}
	return nil
}
