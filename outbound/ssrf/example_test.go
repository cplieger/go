package ssrf_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/cplieger/go/outbound/ssrf"
)

func ExampleValidateURL() {
	err := ssrf.ValidateURL("https://example.com/data.json")
	fmt.Println(err)
	// Output: <nil>
}

func ExampleSafeTransport() {
	client := &http.Client{
		Transport: ssrf.SafeTransport(),
	}
	_ = client // use client for outbound requests
}

func ExampleSafeRedirectPolicy() {
	client := &http.Client{
		Transport:     ssrf.SafeTransport(),
		CheckRedirect: ssrf.SafeRedirectPolicy(nil),
	}
	_ = client // use client for outbound requests
}

func ExampleSafeRoundTripper() {
	policy := ssrf.NewURLPolicy()
	client := &http.Client{
		Transport:     ssrf.SafeRoundTripper(ssrf.WithURLPolicy(policy)),
		CheckRedirect: policy.RedirectPolicy(nil),
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "ftp://example.com/data.json", http.NoBody)
	if err != nil {
		panic(err)
	}
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	refusal, ok := errors.AsType[*ssrf.Error](err)
	fmt.Println(ok && refusal.Kind == ssrf.KindBadScheme)
	// Output: true
}

func ExampleURLPolicy() {
	// Allow plain HTTP alongside HTTPS (e.g. for legacy endpoints).
	policy := ssrf.NewURLPolicy("https", "http")
	client := &http.Client{
		Transport:     ssrf.SafeTransport(ssrf.WithAllowedPorts(443, 80)),
		CheckRedirect: policy.RedirectPolicy(nil),
	}
	_ = client
	fmt.Println(policy.Validate("https://example.com/data.json"))
	// Output: <nil>
}
