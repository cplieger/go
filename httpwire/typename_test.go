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

// Two types of one name stand in one line each, with their packages, where
// their lines would read the same; a type with no such double keeps its
// short name, and one met twice its one line.
func TestAMessageTellsTwoTypesOfOneNameApart(t *testing.T) {
	const noValue = `type web.State %shas Values listing no value`
	line := func(pkg string) string {
		if pkg != "" {
			pkg += " "
		}
		return strings.Replace(noValue, "%s", pkg, 1)
	}
	type (
		both struct {
			A one.State `json:"a"`
			B two.State `json:"b"`
		}
		alone struct {
			A one.State `json:"a"`
			B one.State `json:"b"`
		}
		bothItems struct {
			A []one.State `json:"a"`
			B []two.State `json:"b"`
		}
		bothHeaders struct {
			A one.State `header:"X-A"`
			B two.State `header:"X-B"`
		}
		bothQuery struct {
			A one.State `json:"a"`
			B two.State `json:"b"`
		}
	)
	owner := func(tb *httpwire.Table) {
		o := jobOwner()
		o.Codes = append(o.Codes,
			httpwire.OwnerCode{Type: reflect.TypeFor[*one.GoneError](), Code: "no_such_code"},
			httpwire.OwnerCode{Type: reflect.TypeFor[*two.GoneError](), Code: "no_such_code"})
		row(tb, "job.get").Owners = []*httpwire.Owner{o}
	}
	gone := `code "no_such_code" of type *web.GoneError `
	for name, tc := range map[string]struct {
		edit func(*httpwire.Table)
		want []string // the lines that name web's types
	}{
		"in an answer": {edit("job.get", func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[both]() }), []string{line(inOne), line(inTwo)}},
		"in lists":     {edit("job.get", func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[bothItems]() }), []string{line(inOne), line(inTwo)}},
		"in a query":   {edit("job.get", func(e *httpwire.Endpoint) { e.Query = reflect.TypeFor[bothQuery]() }), []string{line(inOne), line(inTwo)}},
		"in headers":   {edit("job.get", func(e *httpwire.Endpoint) { e.Headers = reflect.TypeFor[bothHeaders]() }), []string{line(inOne), line(inTwo)}},
		"one in the request, one in the answer": {edit("jobs.start", func(e *httpwire.Endpoint) {
			e.Request, e.Response = reflect.TypeFor[struct {
				A one.State `json:"a"`
			}](), reflect.TypeFor[struct {
				A two.State `json:"a"`
			}]()
		}), []string{line(inOne), line(inTwo)}},
		"in a union, held and declared": {
			edit("job.get", func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[namesakeUnion]() }),
			[]string{`case "a" with member "q" of type web.Query ` + inTwo + ", but it carries *web.Query " + inOne},
		},
		"mapped by an owner": {owner, []string{gone + inOne + " is not in the catalog", gone + inTwo + " is not in the catalog"}},
		"one type twice":     {edit("job.get", func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[alone]() }), []string{line("")}},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tc.edit(tb)
			_, err := httpwire.Derive(described(tb), guardCodes)
			checkWebLines(t, err, tc.want)
		})
	}
	t.Run("CheckHeaders", func(t *testing.T) {
		checkWebLines(t, httpwire.CheckHeaders(reflect.TypeFor[bothHeaders]()), []string{line(inOne), line(inTwo)})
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
