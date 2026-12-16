package wiregen_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/strict"
)

const strictPkg = "github.com/cplieger/go/wiregen/v3/testdata/strict"

func strictReg(opts []wiregen.Option, types ...wiregen.Type) *testRegistry {
	r := newTestRegistry(opts...)
	r.Types = types
	return r
}

// generateErr runs Generate into a fresh directory and returns its error,
// failing the test when Generate wrote anything despite failing.
func generateErr(t *testing.T, r *testRegistry) error {
	t.Helper()
	dir := t.TempDir()
	err := r.generate(t.Context(), dir)
	if entries, _ := os.ReadDir(dir); err != nil && len(entries) > 0 {
		t.Errorf("a refused Generate wrote %d entries under %s", len(entries), dir)
	}
	return err
}

func wantRefusals(t *testing.T, err error, paths ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("Generate succeeded; want refusals of %v", paths)
	}
	for _, p := range paths {
		if !strings.Contains(err.Error(), strictPkg+"."+p+": ") {
			t.Errorf("error does not name %s:\n%v", p, err)
		}
	}
}

func TestStrictRefusesDuration(t *testing.T) {
	err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.HasDuration]()))
	wantRefusals(t, err, "HasDuration.Timeout")
	if err != nil && !strings.Contains(err.Error(), "milliseconds") {
		t.Errorf("refusal does not name the int64 milliseconds remedy:\n%v", err)
	}
}

func TestStrictRefusesUnknown(t *testing.T) {
	t.Run("one call reports every unknown shape", func(t *testing.T) {
		err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.Unknowns]()))
		wantRefusals(t, err, "Unknowns.Any", "Unknowns.Iface", "Unknowns.Inline")
		if err != nil && !strings.Contains(err.Error(), "3 field(s)") {
			t.Errorf("want a count of 3:\n%v", err)
		}
	})
	t.Run("every other unencodable shape is refused", func(t *testing.T) {
		err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.Exotic]()))
		wantRefusals(t, err, "Exotic.Base.Timeout", "Exotic.Items", "Exotic.ByFloat", "Exotic.Ch",
			"Exotic.Fn", "Exotic.Cplx", "Exotic.Fixed", "Exotic.Custom", "Exotic.Text", "Exotic.Nested")
		if err != nil && strings.Contains(err.Error(), "Exotic.Skipped") {
			t.Errorf("a json:\"-\" field is refused:\n%v", err)
		}
	})
	t.Run("raw messages pass and a text marshaler is a string", func(t *testing.T) {
		out := mustGen(t, strictReg(nil, wiregen.TypeRef[strict.Opaque]()).typesFile)
		for _, want := range []string{"raw: unknown;", "value: unknown;", "level: string;", "by_level: { [key: string]: number };"} {
			if !strings.Contains(out, want) {
				t.Errorf("types missing %q:\n%s", want, out)
			}
		}
	})
}

func TestUntaggedFieldByOption(t *testing.T) {
	t.Run("without the option the Go name is the wire name", func(t *testing.T) {
		r := strictReg(nil, wiregen.TypeRef[strict.T]())
		if types := mustGen(t, r.typesFile); !strings.Contains(types, "Value: string;") {
			t.Errorf("types missing Value:\n%s", types)
		}
		if dec := mustGen(t, r.decodersFile); !strings.Contains(dec, `reqStr(o, "Value", "$.t")`) {
			t.Errorf("decoder does not read Value:\n%s", dec)
		}
	})
	t.Run("the option refuses an untagged field", func(t *testing.T) {
		r := strictReg([]wiregen.Option{wiregen.WithRequireJSONTags(true)}, wiregen.TypeRef[strict.T]())
		wantRefusals(t, generateErr(t, r), "T.Value")
	})
	t.Run("the option passes a tagged field", func(t *testing.T) {
		r := strictReg([]wiregen.Option{wiregen.WithRequireJSONTags(true)}, wiregen.TypeRef[strict.Tagged]())
		if err := generateErr(t, r); err != nil {
			t.Errorf("Generate: %v", err)
		}
	})
	t.Run("a later false turns the option off", func(t *testing.T) {
		r := strictReg([]wiregen.Option{wiregen.WithRequireJSONTags(true), wiregen.WithRequireJSONTags(false)}, wiregen.TypeRef[strict.T]())
		if err := generateErr(t, r); err != nil {
			t.Errorf("Generate with the option turned off: %v", err)
		}
	})
}

// encoding/json writes a type with a marshaler through it, so a registered
// type with one is refused, and a method with the wrong signature is no
// marshaler.
func TestStrictMarshalers(t *testing.T) {
	t.Run("a registered type with a marshaler is refused", func(t *testing.T) {
		err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.HoldsMarshalers](),
			wiregen.TypeRef[strict.JSONObj](), wiregen.TypeRef[strict.TextObj](), wiregen.TypeRef[strict.Stamped]()))
		wantRefusals(t, err, "HoldsMarshalers.O", "HoldsMarshalers.T")
		for _, want := range []string{
			strictPkg + ".JSONObj: is registered, but implements json.Marshaler",
			strictPkg + ".TextObj: is registered, but implements encoding.TextMarshaler",
			strictPkg + ".Stamped: is registered, but implements json.Marshaler",
		} {
			if err != nil && !strings.Contains(err.Error(), want) {
				t.Errorf("error lacks %q:\n%v", want, err)
			}
		}
	})
	t.Run("a wrong-signature MarshalText is no marshaler", func(t *testing.T) {
		err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.Codecs]()))
		wantRefusals(t, err, "Codecs.Raw", "Codecs.ByKey")
		if err != nil && (strings.Contains(err.Error(), "Codecs.ID") || strings.Contains(err.Error(), "Codecs.Name") || strings.Contains(err.Error(), "Codecs.Item")) {
			t.Errorf("a text-marshaled array, a plain string or a struct with no marshaler is refused:\n%v", err)
		}
	})
	t.Run("a text-marshaled array and a plain string pass", func(t *testing.T) {
		out := mustGen(t, strictReg(nil, wiregen.TypeRef[strict.TextArray]()).typesFile)
		for _, want := range []string{"id: string;", "name: string;"} {
			if !strings.Contains(out, want) {
				t.Errorf("types lack %q:\n%s", want, out)
			}
		}
		var got map[string]any
		if err := json.Unmarshal(must(json.Marshal(strict.TextArray{Name: "n"})), &got); err != nil {
			t.Fatal(err)
		}
		if _, ok := got["id"].(string); !ok || got["name"] != "n" {
			t.Errorf("encoding/json wrote %v, want both as strings", got)
		}
	})
}

// A field whose type writes itself through MarshalJSON has no shape wiregen
// can read, so it is refused naming the field; the types encoding/json
// writes specially and wiregen maps itself still generate.
func TestMarshalerRefused(t *testing.T) {
	t.Run("an unregistered json.Marshaler field is refused", func(t *testing.T) {
		err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.HoldsJSON]()))
		wantRefusals(t, err, "HoldsJSON.O")
		if err != nil && !strings.Contains(err.Error(), strictPkg+".JSONObj implements json.Marshaler") {
			t.Errorf("refusal does not name the marshaler:\n%v", err)
		}
		if err != nil && strings.Contains(err.Error(), "Mappings") {
			t.Errorf("refusal names Mappings, which no longer exists:\n%v", err)
		}
	})
	t.Run("a registered json.Marshaler type names no Mappings", func(t *testing.T) {
		err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.JSONObj]()))
		if err == nil || !strings.Contains(err.Error(), strictPkg+".JSONObj: is registered, but implements json.Marshaler") {
			t.Fatalf("want the registered marshaler refused, got %v", err)
		}
		if strings.Contains(err.Error(), "Mappings") {
			t.Errorf("refusal names Mappings, which no longer exists:\n%v", err)
		}
	})
	t.Run("time.Time and json.RawMessage generate", func(t *testing.T) {
		out := mustGen(t, strictReg(nil, wiregen.TypeRef[strict.Builtins]()).typesFile)
		for _, want := range []string{"at: string;", "raw: unknown;"} {
			if !strings.Contains(out, want) {
				t.Errorf("types file lacks %q:\n%s", want, out)
			}
		}
	})
}

// The ,string option applies where encoding/json applies it, a boolean,
// number or string under at most one pointer with no marshaler, and is
// refused elsewhere, where encoding/json ignores it. A signed integer keeps
// its Range, which the binder checks on the number the text carries.
func TestStrictQuoted(t *testing.T) {
	err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.Quoted]()))
	wantRefusals(t, err, "Quoted.Values", "Quoted.PP", "Quoted.Lvl")
	if err != nil {
		for _, ok := range []string{"Quoted.N:", "Quoted.P:", "Quoted.F:", "Quoted.D:"} {
			if strings.Contains(err.Error(), ok) {
				t.Errorf("%s is refused, but encoding/json quotes it:\n%v", ok, err)
			}
		}
	}
}

// A tag name every encoding/json reads alike names the field, punctuation
// included; one the versions read differently is refused.
func TestTagNames(t *testing.T) {
	out := mustGen(t, strictReg(nil, wiregen.TypeRef[strict.Named]()).typesFile)
	for _, want := range []string{`"a-b.c:d": string;`, `"a b": string;`, "plain: string;"} {
		if !strings.Contains(out, want) {
			t.Errorf("types lack %s:\n%s", want, out)
		}
	}
	var got map[string]any
	if err := json.Unmarshal(must(json.Marshal(strict.Named{})), &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a-b.c:d", "a b", "plain"} {
		if _, ok := got[key]; !ok {
			t.Errorf("encoding/json writes no key %q: %v", key, got)
		}
	}
	err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.BadNames]()))
	wantRefusals(t, err, "BadNames.Escaped", "BadNames.Quote", "BadNames.Euro")
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// An enum's members are what encoding/json writes only when no other
// marshaler takes over: a string enum has none, an integer enum only its
// MarshalText.
func TestStrictEnumCodecs(t *testing.T) {
	for name, ref := range map[string]wiregen.EnumRef{
		"a string enum with MarshalText":   wiregen.StringEnum[strict.Loud](),
		"an integer enum with MarshalJSON": wiregen.TextEnum[strict.Coded](),
	} {
		t.Run(name, func(t *testing.T) {
			r := strictReg(nil, wiregen.TypeRef[strict.Tagged]())
			r.Enums = []wiregen.EnumRef{ref}
			err := generateErr(t, r)
			if err == nil || !strings.Contains(err.Error(), "but it implements") {
				t.Errorf("Generate = %v, want the enum refused for its marshaler", err)
			}
		})
	}
}

// Generate reads the methods the default Go 1.27 encoding/json writes
// through: an AppendText type is a string, and a MarshalJSONTo type writes
// a form of its own, refused like a MarshalJSON one.
func TestStrictReadsTheJSONV2Writers(t *testing.T) {
	err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.V2Methods]()))
	wantRefusals(t, err, "V2Methods.Streamed")
	if err != nil && !strings.Contains(err.Error(), "MarshalerTo") {
		t.Errorf("the MarshalJSONTo refusal does not name the method:\n%v", err)
	}
	if err != nil && strings.Contains(err.Error(), "V2Methods.Appended") {
		t.Errorf("the AppendText field is refused:\n%v", err)
	}
	dir := t.TempDir()
	if err := strictReg(nil, wiregen.TypeRef[strict.HoldsAppended]()).generate(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	ts, err := os.ReadFile(filepath.Join(dir, "types.gen.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ts), "appended: string") {
		t.Errorf("types.gen.ts does not plan the AppendText field as a string:\n%s", ts)
	}
}

// A request type reads in the form it writes, which the client sends: a
// type that writes its plain shape or its text but reads through
// UnmarshalJSON is refused where a request carries it, and only there.
func TestStrictRefusesAReaderOfAnotherForm(t *testing.T) {
	write := withRows(t, newTestRegistry(), httpwire.Endpoint{Name: "write.readers", Method: "POST", Path: "/api/readers", Request: typ[strict.HoldsOtherReaders]()})
	wantRefusals(t, generateErr(t, write), "ReadsJSON", "HoldsOtherReaders.Text")
	read := withRows(t, newTestRegistry(), httpwire.Endpoint{Name: "read.readers", Method: "GET", Path: "/api/readers", Response: typ[strict.HoldsOtherReaders]()})
	if err := read.generate(t.Context(), t.TempDir()); err != nil {
		t.Errorf("an answer carrying them is refused: %v", err)
	}
}

// A stream method is read through an alias of its jsontext parameter, as
// Go's method sets read it.
func TestStrictReadsAStreamMethodThroughAnAlias(t *testing.T) {
	err := generateErr(t, strictReg(nil, wiregen.TypeRef[strict.HoldsAliasStreamed]()))
	wantRefusals(t, err, "HoldsAliasStreamed.Streamed")
	if err != nil && !strings.Contains(err.Error(), "MarshalerTo") {
		t.Errorf("the MarshalJSONTo refusal does not name the method:\n%v", err)
	}
}
