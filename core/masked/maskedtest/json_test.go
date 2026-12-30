package maskedtest_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked/maskedtest"
)

type unexported struct {
	APIKey string
}

type word string

// SecretNamed reports a field exactly when encoding/json writes it.
func TestSecretNamed_agreesWithJSON(t *testing.T) {
	const text = "sentinel"
	for name, v := range map[string]any{
		"an exported field": struct{ Token string }{text},
		"an unexported field": struct {
			token string //nolint:unused // encoding/json leaves it out, and so must SecretNamed
		}{text},
		"an unexported struct, embedded": struct{ unexported }{unexported{APIKey: text}},
		"an unexported struct, embedded with a name": struct {
			unexported `json:"in"`
		}{unexported{APIKey: text}},
		"an unexported string, embedded with a name": struct {
			word `json:"token"`
		}{text},
		"left out": struct {
			unexported `json:"-"`
		}{unexported{APIKey: text}},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			found := maskedtest.SecretNamed(maskedtest.NameAllow{}, reflect.TypeOf(v))
			if written := strings.Contains(string(out), text); written != (len(found) > 0) {
				t.Errorf("encoding/json writes %s, and SecretNamed found %q", out, found)
			}
		})
	}
}

func TestLeak_emptyText(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Leak with an empty text did not panic")
		}
	}()
	maskedtest.Leak("any output", "")
}
