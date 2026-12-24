package httpclient_test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

func ExampleGetBytes() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "hello")
	}))
	defer srv.Close()

	// context.Background() (not t.Context()): an Example has no *testing.T.
	body, err := httpclient.GetBytes(context.Background(), srv.Client(), srv.URL,
		httpclient.WithMaxAttempts(3),
		httpclient.WithBaseDelay(100*time.Millisecond),
	)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(string(body))
	// Output: hello
}

// CertPool gives a tls.Config of your own the pool CATransport trusts. A
// client certificate would go in the config's Certificates.
func ExampleCertPool() {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	pool, err := httpclient.CertPool(caPEM)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	tr := httpclient.Transport()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Get(srv.URL)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_ = resp.Body.Close()
	fmt.Println(resp.StatusCode)
	// Output: 204
}

func ExampleDo() {
	attempts := 0
	// context.Background() (not t.Context()): an Example has no *testing.T.
	result, err := httpclient.Do(context.Background(), func(_ context.Context) (string, error) {
		attempts++
		if attempts < 2 {
			return "", &httpclient.StatusError{Code: 503}
		}
		return "done", nil
	}, httpclient.WithMaxAttempts(3), httpclient.WithBaseDelay(time.Millisecond), httpclient.WithLabel("example"))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(result)
	// Output: done
}

func ExampleWithObserver() {
	calls := 0
	// One observer per upstream: the records carry no URL, so the observer
	// itself names the upstream it counts.
	observer := httpclient.Observer{
		Attempt: func(a httpclient.Attempt) {
			fmt.Printf("attempt %d: status %d, waiting: %t\n", a.Number, a.Status, a.Wait > 0)
		},
		Outcome: func(o httpclient.Outcome) {
			// The record's error is the door's reduced diagnostic, not the
			// caller's own: read its class, and leave the text to whoever
			// receives the returned error.
			fmt.Printf("call: %d attempts, failed: %t\n", o.Attempts, o.Err != nil)
		},
	}
	// context.Background() (not t.Context()): an Example has no *testing.T.
	_, _ = httpclient.Do(context.Background(), func(_ context.Context) (string, error) {
		calls++
		if calls < 2 {
			return "", &httpclient.StatusError{Code: 503}
		}
		return "done", nil
	}, httpclient.WithBaseDelay(time.Millisecond), httpclient.WithObserver(observer))
	// Output:
	// attempt 1: status 503, waiting: true
	// attempt 2: status 0, waiting: false
	// call: 2 attempts, failed: false
}
