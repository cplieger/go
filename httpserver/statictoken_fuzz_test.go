package httpserver_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpserver/v3"
)

// FuzzStaticTokenVerifier asserts, for every configured and presented pair,
// that Verify never panics; an empty configured secret and the zero verifier
// accept nothing, the empty string included; a non-empty secret accepts
// exactly what string equality would; and a secret verifies against itself
// on every call.
func FuzzStaticTokenVerifier(f *testing.F) {
	seeds := [][2]string{
		{"", ""},
		{"", "presented"},
		{"", " "},
		{"secret", ""},
		{"secret", "secret"},
		{"secret", "Secret"},
		{"secret", "secret "},
		{"a", "aa"},
		{"aa", "a"},
		{"a\x00b", "ab"},
		{"pässwörd-日本語", "pässwörd-日本語"},
		{strings.Repeat("k", 300), strings.Repeat("k", 300)},
		{strings.Repeat("k", 300), strings.Repeat("k", 299) + "x"},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, configured, presented string) {
		v := httpserver.NewStaticTokenVerifier(masked.NewSecret(configured))
		got := v.Verify(presented)
		if configured == "" {
			if got {
				t.Fatalf("NewStaticTokenVerifier(%q).Verify(%q) = true; empty configured must fail closed", configured, presented)
			}
			var zero httpserver.StaticTokenVerifier
			if zero.Verify(presented) {
				t.Fatalf("zero StaticTokenVerifier.Verify(%q) = true; zero value must fail closed", presented)
			}
			return
		}
		if want := configured == presented; got != want {
			t.Fatalf("NewStaticTokenVerifier(%q).Verify(%q) = %v, want %v (string-equality oracle)", configured, presented, got, want)
		}
		if !v.Verify(configured) {
			t.Fatalf("NewStaticTokenVerifier(%q).Verify(<itself>) = false, want true (identity)", configured)
		}
	})
}
