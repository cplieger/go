package httpwire_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	formattedAt struct {
		At time.Time `json:"at,format:RFC3339"`
	}
	quotedTag struct {
		Kind string `json:"kind,string"`
		Name *label `json:"name,omitempty"`
	}
	quotedTagCase struct {
		Name label `json:"name"`
	}
)

func (quotedTag) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[quotedTagCase]()}
}

// A type encoding/json refuses every value of is a mistake of the table, in
// a request and in an answer.
func TestDeriveRefusesTypesNoJSONCarries(t *testing.T) {
	for name, c := range map[string]struct {
		body reflect.Type
		want string
	}{
		"a format option":       {holderOf(reflect.TypeFor[formattedAt]()), "field At with a format option"},
		"a quoted union tag":    {holderOf(reflect.TypeFor[quotedTag]()), `Cases tagged "kind" under a ,string option`},
		"a channel":             {holderOf(reflect.TypeFor[chan int]()), "is a chan, which JSON has no form for"},
		"a function below more": {holderOf(reflect.TypeFor[[]func()]()), "is a func, which JSON has no form for"},
		"a complex number":      {holderOf(reflect.TypeFor[complex128]()), "is a complex128, which JSON has no form for"},
	} {
		runRefusals(t, map[string]refusal{
			name + " in an answer": {edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = c.body }), []string{`"job.get"`, c.want}},
			name + " in a request": {edit("settings.save", func(ep *httpwire.Endpoint) { ep.Request = c.body }), []string{`"settings.save"`, c.want}},
		})
	}
}

// Any JSON value fits an interface, so a number past a float64 is refused
// with no field to name.
func TestANumberPastAFloatInAnyNamesNoField(t *testing.T) {
	got := httpwire.CheckBodyAs(holderOf(reflect.TypeFor[any]()), []byte(`{"v":1e400}`))
	if len(got) != 1 || got[0].Code != errcode.FieldMalformed || got[0].Path != "" {
		t.Errorf("refused with %+v, want malformed and no path", got)
	}
}
