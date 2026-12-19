package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/enums"
	"github.com/cplieger/go/wiregen/v3/testdata/strict"
)

// With a secret-like value set in a variable the go command does not read,
// a type lookup, a json tag, a missing package and two enum Values
// diagnostics, one from a Values that returns the value, each name their
// own error and hold no trace of it.
func TestDiagnosticsHoldNoEnvironmentValue(t *testing.T) {
	const canary = "wgcanary-4f1d9b2e7a"
	t.Setenv("WIREGEN_CANARY_TOKEN", canary)
	for _, c := range []struct {
		name string
		reg  func() *testRegistry
		want string
	}{
		{"a type its package lacks", func() *testRegistry {
			return strictReg(nil, wiregen.Type{PkgPath: strictPkg, Name: "NoSuchType"})
		}, "type NoSuchType not found in package " + strictPkg},
		{"a json tag name", func() *testRegistry {
			return strictReg(nil, wiregen.TypeRef[strict.BadNames]())
		}, strictPkg + ".BadNames.Escaped: json tag name"},
		{"a package the go command cannot load", func() *testRegistry {
			return strictReg(nil, wiregen.Type{PkgPath: strictPkg + "/nosuchpackage", Name: "X"})
		}, "wiregen: package " + strictPkg + "/nosuchpackage: "},
		{"an enum's Values", func() *testRegistry {
			r := strictReg(nil, wiregen.TypeRef[strict.Tagged]())
			r.Enums = []wiregen.EnumRef{wiregen.StringEnum[enums.Twice]()}
			return r
		}, "has Values listing one member at positions 0 and 1"},
		{"an enum whose Values returns the environment's value", func() *testRegistry {
			r := strictReg(nil, wiregen.TypeRef[strict.Tagged]())
			r.Enums = []wiregen.EnumRef{wiregen.StringEnum[strict.FromEnv]()}
			return r
		}, "has Values listing one member at positions 0 and 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := generateErr(t, c.reg())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Generate = %v, want it to contain %q", err, c.want)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("the diagnostic holds the environment's value:\n%v", err)
			}
		})
	}
}

// With its variable empty, FromEnv lists one member and generates, so the
// canary's duplicate case shows its Values read the variable.
func TestFromEnvReadsTheVariable(t *testing.T) {
	t.Setenv("WIREGEN_CANARY_TOKEN", "")
	r := strictReg(nil, wiregen.TypeRef[strict.Tagged]())
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[strict.FromEnv]()}
	if err := generateErr(t, r); err != nil {
		t.Errorf("Generate = %v, want nil with the variable empty", err)
	}
}
