package httpwire_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	one "github.com/cplieger/go/httpwire/testdata/samename/one/web"
	two "github.com/cplieger/go/httpwire/testdata/samename/two/web"
)

const (
	inOne = "(github.com/cplieger/go/httpwire/testdata/samename/one/web)"
	inTwo = "(github.com/cplieger/go/httpwire/testdata/samename/two/web)"
)

// namesakeUnion holds as one package's Query what its case declares as the
// other's.
type namesakeUnion struct {
	Kind namesakeKind `json:"kind"`
	Q    *one.Query   `json:"q,omitempty"`
}

type namesakeKind string

func (namesakeKind) Values() []string    { return []string{"a"} }
func (namesakeKind) Bytes() (lo, hi int) { return 1, 8 }

func (namesakeUnion) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct {
		Q two.Query `json:"q"`
	}]()}
}

// A line that holds two types against each other says which is which, also when
// both have one name.
func TestAMessageTellsTwoTypesOfOneNameApart(t *testing.T) {
	t.Run("a union's member, held and declared", func(t *testing.T) {
		tb := fixtureTable(t)
		row(tb, "job.get").Response = reflect.TypeFor[namesakeUnion]()
		_, err := httpwire.Derive(described(tb), guardCodes)
		checkWebLines(t, err, []string{`case "a" with member "q" of type web.Query ` + inTwo + ", but it carries *web.Query " + inOne})
	})
	t.Run("an item's type and a map's", func(t *testing.T) {
		for name, types := range map[string][3]any{
			"a list":            {[]two.Query{}, []one.Query{}, "[]web.Query"},
			"a list of a map's": {[]map[string]two.Query{}, []map[string]one.Query{}, "[]map[string]web.Query"},
			"a map's key":       {map[two.Query]int{}, map[one.Query]int{}, "map[web.Query]int"},
		} {
			got, want := httpwire.TypeNames(reflect.TypeOf(types[0]), reflect.TypeOf(types[1]))
			if short := types[2].(string); got != short+" "+inTwo || want != short+" "+inOne {
				t.Errorf("%s: named %q and %q, want %s with each package", name, got, want, short)
			}
		}
	})
	t.Run("a binding's type and its row's", func(t *testing.T) {
		c := newCase(t)
		row(c.tb, "job.get").Query = reflect.TypeFor[one.Query]()
		c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, two.Query, noB, noH]) (job, error) {
			return job{}, nil
		})
		_, err := c.build()
		checkWebLines(t, err, []string{"the binding's Q is web.Query " + inTwo + ", but the row's Query is web.Query " + inOne})
	})
}

// checkWebLines holds the lines of err that name a type of a package web to
// those that end in want, in any order.
func checkWebLines(t *testing.T, err error, want []string) {
	t.Helper()
	if err == nil {
		t.Fatal("no refusal")
	}
	var got []string
	for l := range strings.Lines(err.Error()) {
		if strings.Contains(l, "web.") {
			got = append(got, strings.TrimSpace(l))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.EqualFunc(got, want, strings.HasSuffix) {
		t.Errorf("the lines\n%s\nwant ones ending in\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
