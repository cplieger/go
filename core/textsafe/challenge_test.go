package textsafe_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/core/textsafe"
)

func TestChallenge_String(t *testing.T) {
	cases := []struct {
		name string
		in   textsafe.Challenge
		want string
	}{
		{"a bare scheme", textsafe.Challenge{Scheme: "Bearer"}, "Bearer"},
		{"one param", textsafe.Challenge{Scheme: "Bearer", Params: []textsafe.AuthParam{{Name: "realm", Value: "knell"}}}, `Bearer realm="knell"`},
		{
			"several params",
			textsafe.Challenge{Scheme: "Bearer", Params: []textsafe.AuthParam{{Name: "realm", Value: "subflux"}, {Name: "error", Value: "invalid_token"}}},
			`Bearer realm="subflux", error="invalid_token"`,
		},
		{"a quote and a backslash escaped", textsafe.Challenge{Scheme: "Basic", Params: []textsafe.AuthParam{{Name: "realm", Value: `a "b" \c`}}}, `Basic realm="a \"b\" \\c"`},
		{"an edge space kept", textsafe.Challenge{Scheme: "Basic", Params: []textsafe.AuthParam{{Name: "realm", Value: " my app "}}}, `Basic realm=" my app "`},
		{"an empty value", textsafe.Challenge{Scheme: "Bearer", Params: []textsafe.AuthParam{{Name: "realm", Value: ""}}}, `Bearer realm=""`},
		{"a non-ASCII value", textsafe.Challenge{Scheme: "Basic", Params: []textsafe.AuthParam{{Name: "realm", Value: "café"}}}, `Basic realm="café"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.String(); got != tc.want {
				t.Errorf("String() = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestChallenge_StringPanicsOnProgramErrors(t *testing.T) {
	cases := []struct {
		name string
		in   textsafe.Challenge
		want string
	}{
		{"an empty scheme", textsafe.Challenge{}, "Scheme"},
		{"a scheme with a space", textsafe.Challenge{Scheme: "Bear er"}, "Scheme"},
		{"a scheme with an LF", textsafe.Challenge{Scheme: "Bear\ner"}, "Scheme"},
		{"a param name with a CR", textsafe.Challenge{Scheme: "Bearer", Params: []textsafe.AuthParam{{Name: "re\ralm", Value: "x"}}}, "Params[0].Name"},
		{"a param name with a quote", textsafe.Challenge{Scheme: "Bearer", Params: []textsafe.AuthParam{{Name: `re"alm`, Value: "x"}}}, "Params[0].Name"},
		{"a value with a CR", textsafe.Challenge{Scheme: "Bearer", Params: []textsafe.AuthParam{{Name: "realm", Value: "a\rb"}}}, "control"},
		{"a value with an invisible rune", textsafe.Challenge{Scheme: "Bearer", Params: []textsafe.AuthParam{{Name: "realm", Value: "a\u200bb"}}}, "invisible"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				msg, _ := r.(string)
				if !strings.Contains(msg, tc.want) {
					t.Errorf("panic %v, want one naming %q", r, tc.want)
				}
				if strings.ContainsAny(msg, "\r\n") {
					t.Errorf("panic %q carries a raw control byte", msg)
				}
			}()
			_ = tc.in.String()
		})
	}
}
