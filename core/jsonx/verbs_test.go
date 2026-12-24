package jsonx_test

import (
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/jsonx"
)

// verbs are the fmt verbs a log line can apply to an error value, and
// errorVerbs the ones for which fmt calls an error's Error method.
var (
	verbs      = []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x", "%X", "%t"}
	errorVerbs = map[string]bool{"%v": true, "%+v": true, "%s": true, "%q": true, "%x": true, "%X": true}
)

// keyedDoc decodes a refused value under a map key, which is document text.
type keyedDoc struct {
	Hosts map[string]struct {
		N int `json:"n"`
	} `json:"hosts"`
}

var keyedBody = []byte(`{"hosts":{"` + secretText + `":{"n":"x"}}}`)

// heldFault and heldValue are an app's own records, holding a jsonx error in
// unexported fields that fmt prints without calling Error.
type heldFault struct {
	val jsonx.DecodeFault
	ptr *jsonx.DecodeFault
}

type heldValue struct {
	val jsonx.ValueError
	ptr *jsonx.ValueError
}

// holdsSecret reports s holding secretText as sent or as %x writes it.
func holdsSecret(s string) bool {
	h := hex.EncodeToString([]byte(secretText))
	return strings.Contains(s, secretText) || strings.Contains(s, h) || strings.Contains(s, strings.ToUpper(h))
}

func TestDecodeFaultPrintsNoMapKeyAtAnyVerb(t *testing.T) {
	t.Parallel()
	f, ok := jsonx.Fault(jsonx.Unmarshal(keyedBody, new(keyedDoc), jsonx.Limits{}), reflect.TypeFor[keyedDoc]())
	if !ok {
		t.Fatal("Fault = false, want the refused member placed")
	}
	if named := f.Path(func(key string) (string, bool) { return key, true }); named != "hosts["+secretText+"].n" {
		t.Fatalf("Path(hook) = %q, want the key the fault holds", named)
	}
	for _, verb := range verbs {
		t.Run(verb, func(t *testing.T) {
			t.Parallel()
			for what, v := range map[string]any{
				"the fault":            f,
				"a copy":               *f,
				"a copy in a field":    heldFault{val: *f},
				"a pointer in a field": heldFault{ptr: f},
			} {
				if s := fmt.Sprintf(verb, v); holdsSecret(s) {
					t.Errorf("%s of %s = %q, want no map key", verb, what, s)
				}
			}
		})
	}
}

func TestValueErrorPrintsDocumentTextOnlyThroughError(t *testing.T) {
	t.Parallel()
	ve, ok := errors.AsType[*jsonx.ValueError](jsonx.Unmarshal(keyedBody, new(keyedDoc), jsonx.Limits{}))
	if !ok {
		t.Fatal("Unmarshal's error is no *jsonx.ValueError")
	}
	if !holdsSecret(ve.Error()) {
		t.Fatalf("Error() = %q, want encoding/json's text, which names the key", ve.Error())
	}
	for _, verb := range verbs {
		t.Run(verb, func(t *testing.T) {
			t.Parallel()
			forms := map[string]any{
				"a copy":               *ve,
				"a copy in a field":    heldValue{val: *ve},
				"a pointer in a field": heldValue{ptr: ve},
			}
			// The error's own text can quote the document by contract.
			if !errorVerbs[verb] {
				forms["the error"] = ve
			}
			for what, v := range forms {
				if s := fmt.Sprintf(verb, v); holdsSecret(s) {
					t.Errorf("%s of %s = %q, want no document text", verb, what, s)
				}
			}
		})
	}
}

func TestZeroValueErrorIsNoFailure(t *testing.T) {
	t.Parallel()
	var ve jsonx.ValueError
	if got, want := ve.Error(), "jsonx: no decode failure"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if err := ve.Unwrap(); err != nil {
		t.Errorf("Unwrap() = %v, want nil", err)
	}
	if f, ok := jsonx.Fault(&ve, reflect.TypeFor[keyedDoc]()); ok {
		t.Errorf("Fault = %v, true, want false", f)
	}
}
