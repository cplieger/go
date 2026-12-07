package slogx_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/cplieger/go/slogx"
)

// credentialURL is a connection string of the shape a driver error quotes.
const credentialURL = "postgres://app:hunter2@db/app"

// attrText renders the attributes as a handler would, so an assertion covers
// an attribute the test does not name.
func attrText(attrs []slog.Attr) string {
	var b strings.Builder
	for _, a := range attrs {
		fmt.Fprintf(&b, " %s=%v", a.Key, a.Value.Any())
	}
	return b.String()
}

// recoverAttrs panics with v and returns what PanicAttrs reports, called the
// way a consumer calls it: directly from the deferred function.
func recoverAttrs(v any) (attrs []slog.Attr) {
	defer func() {
		if rv := recover(); rv != nil {
			attrs = slogx.PanicAttrs(rv)
		}
	}()
	panic(v)
}

func TestPanicAttrs_namesTheTypeAndNeverTheValue(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  string
	}{
		{"error", fmt.Errorf("dial %s", credentialURL), "*errors.errorString"},
		{"wrapped error", fmt.Errorf("dial: %w", fmt.Errorf("at %s", credentialURL)), "*fmt.wrapError"},
		{"string", "dial " + credentialURL, "string"},
		{"struct", struct{ Token string }{credentialURL}, "struct { Token string }"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := attrText(recoverAttrs(tc.value))
			if strings.Contains(text, "hunter2") {
				t.Errorf("attrs hold the password:%s", text)
			}
			if strings.Contains(text, credentialURL) {
				t.Errorf("attrs hold the connection string:%s", text)
			}
			for _, a := range recoverAttrs(tc.value) {
				if a.Key == "panic_type" && a.Value.String() != tc.want {
					t.Errorf("panic_type = %q, want %q", a.Value.String(), tc.want)
				}
			}
		})
	}
}

func TestPanicAttrs_stackCarriesNoArgumentWords(t *testing.T) {
	var stack string
	for _, a := range recoverAttrs(fmt.Errorf("dial %s", credentialURL)) {
		if a.Key == "stack" {
			stack = a.Value.String()
		}
	}
	if stack == "" {
		t.Fatal("no stack attribute")
	}
	if strings.Contains(stack, "0x") {
		t.Errorf("stack carries argument words:\n%s", stack)
	}
	if strings.Contains(stack, "hunter2") {
		t.Errorf("stack holds the password:\n%s", stack)
	}
	if !strings.Contains(stack, "slogx_test.recoverAttrs") {
		t.Errorf("stack does not start at PanicAttrs's caller:\n%s", stack)
	}
	if strings.Contains(stack, "slogx.PanicAttrs") {
		t.Errorf("stack holds the helper's own frames:\n%s", stack)
	}
}

func TestPanicAttrs_keysAreStable(t *testing.T) {
	attrs := recoverAttrs("boom")
	if len(attrs) != 2 {
		t.Fatalf("got %d attrs, want 2", len(attrs))
	}
	for i, want := range []string{"panic_type", "stack"} {
		if attrs[i].Key != want {
			t.Errorf("attrs[%d].Key = %q, want %q", i, attrs[i].Key, want)
		}
	}
}
