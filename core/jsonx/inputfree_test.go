package jsonx_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cplieger/go/core/jsonx"
)

// secretText is shaped like a value a request body carries and a log must
// not: a token sent where a number or a member name belongs.
const secretText = "tok3n-abc123"

// assertInputFree fails when the error's text, its JSON form or its Go syntax
// holds secretText.
func assertInputFree(t *testing.T, err error) {
	t.Helper()
	b, merr := json.Marshal(err)
	if merr != nil {
		t.Fatalf("json.Marshal(%T) = %v", err, merr)
	}
	for what, s := range map[string]string{
		"Error()":      err.Error(),
		"json.Marshal": string(b),
		"%#v":          fmt.Sprintf("%#v", err),
	} {
		if strings.Contains(s, secretText) {
			t.Errorf("%s = %q, want it free of %q", what, s, secretText)
		}
	}
}

func TestParseErrorHoldsNoInput(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`"` + secretText + `"`,
		`"` + secretText,
		`{"` + secretText + `":1}`,
		`"` + strings.Repeat("x", 30) + secretText + `"`,
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			_, err := jsonx.ParseInt64([]byte(in), jsonx.Strict())
			if _, ok := errors.AsType[*jsonx.ParseError](err); !ok {
				t.Fatalf("ParseInt64(%q) error = %v, want *jsonx.ParseError", in, err)
			}
			assertInputFree(t, err)
		})
	}
}

func TestDuplicateKeyErrorHoldsNoKey(t *testing.T) {
	t.Parallel()
	body := `{"` + secretText + `":1,"` + secretText + `":2}`
	upper := `{"` + secretText + `":1,"` + strings.ToUpper(secretText) + `":2}`
	for name, decode := range map[string]func() error{
		"Unmarshal into a map": func() error { return jsonx.Unmarshal([]byte(body), new(any), jsonx.Limits{}) },
		"Unmarshal into a struct": func() error {
			return jsonx.Unmarshal([]byte(upper), new(struct{}), jsonx.Limits{})
		},
		"Preflight": func() error { return jsonx.Preflight(strings.NewReader(upper)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := decode()
			if !errors.Is(err, jsonx.ErrDuplicateKey) {
				t.Fatalf("error = %v, want ErrDuplicateKey", err)
			}
			assertInputFree(t, err)
			want := "jsonx: duplicate object key: the member name starting at byte 18"
			if got := err.Error(); got != want {
				t.Errorf("Error() = %q, want %q", got, want)
			}
		})
	}
}
