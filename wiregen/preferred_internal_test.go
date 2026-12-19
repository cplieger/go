package wiregen

import (
	"go/types"
	"reflect"
	"testing"

	"github.com/cplieger/go/httpwire/jsonshape"
	"github.com/cplieger/go/wiregen/v3/testdata/strict"
)

// TestPreferredMethodMatchesJSONShape holds preferredMethod, read from
// source, to jsonshape.PreferredMethod over reflect on each side, for types
// with each writer and reader, on either receiver, own or promoted.
func TestPreferredMethodMatchesJSONShape(t *testing.T) {
	pkgs, err := loadPackages(t.Context(), []string{strictPath})
	if err != nil {
		t.Fatal(err)
	}
	var scope *types.Scope
	for _, p := range pkgs {
		if p.PkgPath == strictPath {
			scope = p.Types.Scope()
		}
	}
	if scope == nil {
		t.Fatalf("package %s not loaded", strictPath)
	}
	for _, rt := range []reflect.Type{
		reflect.TypeFor[strict.Level](), reflect.TypeFor[strict.PtrText](), reflect.TypeFor[strict.PtrAppend](),
		reflect.TypeFor[strict.Appended](), reflect.TypeFor[strict.Streamed](), reflect.TypeFor[strict.AliasStreamed](),
		reflect.TypeFor[strict.GenericStreamed](), reflect.TypeFor[strict.Custom](), reflect.TypeFor[strict.ReadsJSON](),
		reflect.TypeFor[strict.TextReadsJSON](), reflect.TypeFor[strict.JSONObj](), reflect.TypeFor[strict.TextObj](),
		reflect.TypeFor[strict.ViaPointer](), reflect.TypeFor[strict.ViaValue](), reflect.TypeFor[strict.ViaInterface](),
		reflect.TypeFor[strict.OwnWriter](), reflect.TypeFor[strict.Spelled](), reflect.TypeFor[strict.PtrEnum](),
		reflect.TypeFor[strict.Tagged](), reflect.TypeFor[strict.StreamPair](), reflect.TypeFor[strict.PtrStream](),
	} {
		obj, ok := scope.Lookup(rt.Name()).(*types.TypeName)
		if !ok {
			t.Errorf("%s: not a type in the loaded package", rt.Name())
			continue
		}
		for _, side := range []jsonshape.Side{jsonshape.SideRead, jsonshape.SideWrite} {
			if got, want := preferredMethod(obj.Type(), side), jsonshape.PreferredMethod(rt, side); got != want {
				t.Errorf("%s on side %d: preferredMethod = %q, jsonshape.PreferredMethod = %q", rt.Name(), side, got, want)
			}
		}
	}
}

const strictPath = "github.com/cplieger/go/wiregen/v3/testdata/strict"
