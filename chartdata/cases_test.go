package chartdata_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/chartdata/v2"
)

// declaredConsts returns the values of the constants of type typ this
// package declares, in declaration order across its files by name.
func declaredConsts(t *testing.T, typ string) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	fset := token.NewFileSet()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				v := spec.(*ast.ValueSpec)
				if id, ok := v.Type.(*ast.Ident); !ok || id.Name != typ {
					continue
				}
				for _, val := range v.Values {
					s, err := strconv.Unquote(val.(*ast.BasicLit).Value)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// TestValuesListEveryDeclaredConstant pins each enum's Values to the
// constants the package declares of its type, in declaration order, so a
// constant added later cannot be left out of the list a document reads.
func TestValuesListEveryDeclaredConstant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		typ    string
		values []string
	}{
		{"FrameType", chartdata.FrameType("").Values()},
		{"FrameAxis", chartdata.FrameAxis("").Values()},
		{"FrameEventKind", chartdata.FrameEventKind("").Values()},
	} {
		if want := declaredConsts(t, tc.typ); len(want) == 0 || !slices.Equal(tc.values, want) {
			t.Errorf("%s Values() = %v, want the declared constants %v", tc.typ, tc.values, want)
		}
	}
}

// TestCasesMatchFrameEvent pins FrameEvent's Cases to the type: a case per
// FrameEventKind, tagged by kind, each case member a FrameEvent field of
// the same name, type and tag, and every other FrameEvent field in some
// case, so a field or kind added later cannot be left out of the union.
func TestCasesMatchFrameEvent(t *testing.T) {
	t.Parallel()
	tag, cases := chartdata.FrameEvent{}.Cases()
	if tag != "kind" {
		t.Errorf("Cases tag = %q, want kind", tag)
	}
	if got, want := slices.Sorted(func(yield func(string) bool) {
		for k := range cases {
			if !yield(k) {
				return
			}
		}
	}), slices.Sorted(slices.Values(chartdata.FrameEventKind("").Values())); !slices.Equal(got, want) {
		t.Errorf("Cases kinds = %v, want every FrameEventKind %v", got, want)
	}
	event := reflect.TypeFor[chartdata.FrameEvent]()
	covered := map[string]bool{"Kind": true}
	for kind, ct := range cases {
		for f := range ct.Fields() {
			own, ok := event.FieldByName(f.Name)
			switch {
			case !ok:
				t.Errorf("case %s has %s, which FrameEvent lacks", kind, f.Name)
			case own.Type != f.Type || own.Tag.Get("json") != f.Tag.Get("json"):
				t.Errorf("case %s has %s %v %q, but FrameEvent has %v %q", kind, f.Name, f.Type, f.Tag.Get("json"), own.Type, own.Tag.Get("json"))
			}
			covered[f.Name] = true
		}
	}
	for f := range event.Fields() {
		if !covered[f.Name] {
			t.Errorf("FrameEvent.%s is in no case", f.Name)
		}
	}
}
