package wiregen

// The marshal oracle checks the engine's resolved field model against
// encoding/json's output for a zero and a populated instance of each fixture:
// I1 every marshaled key is a resolved field; I2 every required field is
// present in both; I3 a field that marshals null is one the response schema
// marks nullable and the decoder reads; I4 each present value's JSON kind
// matches its resolved TS shape.

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/jsonshape"
	"github.com/cplieger/go/wiregen/v3/testdata/basic"
	"github.com/cplieger/go/wiregen/v3/testdata/edges"
)

// oracleSpecimens are the fixture types the oracle registers and checks. Each
// entry is a pointer to a zero value; the reflect side derives both the
// Type registration and the populated instance from it.
var oracleSpecimens = []any{
	// basic
	&basic.Address{},
	&basic.User{},
	&basic.Notification{},
	&basic.HasUnexported{},
	&basic.HasBytes{},
	&basic.HasOmitzero{},
	&basic.HasJSONString{},
	&basic.HasTime{},
	&basic.HasRaw{},
	&basic.HasMap{},
	&basic.Base{},
	&basic.WithEmbedding{},
	// edges
	&edges.TreeNode{},
	&edges.CycleA{},
	&edges.CycleB{},
	&edges.SelfSlice{},
	&edges.SelfMap{},
	&edges.DashComma{},
	&edges.FieldNamedType{},
	&edges.ReservedFields{},
	&edges.DeepA{},
	&edges.DeepB{},
	&edges.DeepC{},
	&edges.Inner{},
	&edges.PtrSlicePtr{},
	&edges.AllKinds{},
	&edges.SliceOfSlice{},
	&edges.MapOfSlice{},
	&edges.SliceOfMap{},
	&edges.EmptyStruct{},
	&edges.AllOptional{},
	&edges.Ambiguous{},
	&edges.Diamond{},
	&edges.DirectWins{},
	&edges.MapVal{},
	&edges.MapOfStructs{},
	&edges.NestedOptPtr{},
	&edges.HasOptEnum{},
	&edges.HasPrivateEmbed{},
	&edges.HasEmbedPtr{},
	&edges.TieAcrossSubtrees{},
	&edges.DeepDiamond{},
	&edges.TaggedPrivateEmbed{},
}

// oracleEnums are the enums the specimens reach.
func oracleEnums() []EnumRef {
	return []EnumRef{StringEnum[basic.Status](), StringEnum[edges.MyEnum]()}
}

func TestMarshalOracle(t *testing.T) {
	reg := &Registry{Enums: oracleEnums()}
	for _, s := range oracleSpecimens {
		st := reflect.TypeOf(s).Elem()
		reg.Types = append(reg.Types, Type{PkgPath: st.PkgPath(), Name: st.Name()})
	}
	engine, err := newASTEngine(t.Context(), mustGenerator(t, reg))
	if err != nil {
		t.Fatalf("newASTEngine: %v", err)
	}

	for _, s := range oracleSpecimens {
		st := reflect.TypeOf(s).Elem()
		t.Run(st.Name(), func(t *testing.T) {
			ti := engine.byType[Type{PkgPath: st.PkgPath(), Name: st.Name()}]
			if ti == nil {
				t.Fatalf("engine resolved no typeInfo for %s", st.Name())
			}
			fields := make(map[string]*fieldInfo, len(ti.Fields))
			for i := range ti.Fields {
				fields[ti.Fields[i].WireName] = &ti.Fields[i]
			}

			zeroJSON := marshalToMap(t, s)
			filled := reflect.New(st)
			fillValue(filled.Elem(), 4)
			fullJSON := marshalToMap(t, filled.Interface())

			for _, m := range []struct {
				name string
				got  map[string]any
			}{{"zero", zeroJSON}, {"populated", fullJSON}} {
				for key := range m.got {
					if _, ok := fields[key]; !ok {
						t.Errorf("I1: %s marshal emits key %q that the engine did not resolve", m.name, key)
					}
				}
			}
			for wn, fi := range fields {
				if !fi.optional() {
					if _, ok := zeroJSON[wn]; !ok {
						t.Errorf("I2: required field %q absent from zero-value marshal (the engine should find it omittable)", wn)
					}
					if _, ok := fullJSON[wn]; !ok {
						t.Errorf("I2: required field %q absent from populated marshal", wn)
					}
				}
			}
			for wn, fi := range fields {
				for _, m := range []struct {
					name string
					got  map[string]any
				}{{"zero", zeroJSON}, {"populated", fullJSON}} {
					v, ok := m.got[wn]
					if !ok {
						continue
					}
					if v == nil {
						if fi.Kind != kindRaw && !fi.nullOut() {
							t.Errorf("I3: field %q marshals null in %s instance, but the response schema says it never is", wn, m.name)
						}
						if fi.Kind != kindRaw && !fi.optional() && !fi.nilValue() {
							t.Errorf("I3: field %q marshals null in %s instance, which its decoder refuses", wn, m.name)
						}
						continue
					}
					checkJSONShape(t, m.name, wn, fi, v)
				}
			}
		})
	}
}

// TestSelectionIsTheBinders holds the engine's members of each specimen to
// the binder's, which httpwire selects from the same rule: the same names,
// and each left out of a request or an answer exactly when httpwire lets it.
// The marshal oracle above holds both to what encoding/json writes.
func TestSelectionIsTheBinders(t *testing.T) {
	specimens := append(slices.Clone(oracleSpecimens), &edges.QuotedNumber{})
	reg := &Registry{Enums: oracleEnums()}
	for _, s := range specimens {
		st := reflect.TypeOf(s).Elem()
		reg.Types = append(reg.Types, Type{PkgPath: st.PkgPath(), Name: st.Name()})
	}
	engine, err := newASTEngine(t.Context(), mustGenerator(t, reg))
	if err != nil {
		t.Fatalf("newASTEngine: %v", err)
	}
	for _, s := range specimens {
		st := reflect.TypeOf(s).Elem()
		t.Run(st.Name(), func(t *testing.T) {
			ti := engine.byType[Type{PkgPath: st.PkgPath(), Name: st.Name()}]
			if ti == nil {
				t.Fatalf("engine resolved no typeInfo for %s", st.Name())
			}
			members := jsonshape.Members(st)
			fields := map[string]*fieldInfo{}
			for i := range ti.Fields {
				fields[ti.Fields[i].WireName] = &ti.Fields[i]
			}
			if got, want := slices.Sorted(maps.Keys(fields)), slices.Sorted(maps.Keys(members)); !slices.Equal(got, want) {
				t.Fatalf("members %v, the binder's %v", got, want)
			}
			for name, m := range members {
				f := fields[name]
				if f.optionalIn() != httpwire.RequestMemberOptional(m) || f.optional() != m.MayOmitOnWrite() {
					t.Errorf("%s: a request may leave it out: %v, an answer: %v; httpwire: %v, %v", name, f.optionalIn(), f.optional(), httpwire.RequestMemberOptional(m), m.MayOmitOnWrite())
				}
				if quoted := f.Kind == kindQuoted; quoted != m.QuotedOn(jsonshape.SideWrite) {
					t.Errorf("%s: quoted %v; httpwire: %v", name, quoted, m.QuotedOn(jsonshape.SideWrite))
				}
			}
		})
	}
}

// Generate refuses the embed option, whether or not it gives a member, and
// a ",string" option a marshaler ignores; in a request, it refuses a
// ",string" option an unmarshaler ignores and a tagged embedded pointer to
// an unexported struct, which encoding/json cannot allocate to decode.
func TestTheSelectionRefusesWhatEncodingJSONReadsTwoWays(t *testing.T) {
	reg := &Registry{}
	for _, st := range []reflect.Type{
		reflect.TypeFor[edges.EmbedOption](), reflect.TypeFor[edges.EmbedNamedPtr](), reflect.TypeFor[edges.EmbedHidden](),
		reflect.TypeFor[edges.QuotedCodecs](), reflect.TypeFor[edges.TaggedPrivatePtr](),
	} {
		reg.Types = append(reg.Types, Type{PkgPath: st.PkgPath(), Name: st.Name()})
	}
	_, err := newASTEngine(t.Context(), mustGenerator(t, reg))
	for _, want := range []string{
		"EmbedOption.Child: has the json embed option", "EmbedNamedPtr.Child: has the json embed option",
		"EmbedHidden.Child: has the json embed option",
		"QuotedCodecs.Word: the ,string option", "QuotedCodecs.Ptr: the ,string option",
	} {
		if err == nil || !strings.Contains(err.Error(), "edges."+want) {
			t.Errorf("newASTEngine = %v, want a refusal of %s", err, want)
		}
	}
	if err != nil && strings.Count(err.Error(), "EmbedOption.Child: ") != 1 {
		t.Errorf("newASTEngine = %v, want EmbedOption.Child refused once", err)
	}
	if err != nil && strings.Contains(err.Error(), "TaggedPrivatePtr") {
		t.Errorf("newASTEngine = %v, want TaggedPrivatePtr refused only where a request carries it", err)
	}
	priv := reflect.TypeFor[edges.TaggedPrivatePtr]()
	privKey := Type{PkgPath: priv.PkgPath(), Name: priv.Name()}
	privEngine, err := newASTEngine(t.Context(), mustGenerator(t, &Registry{Types: []Type{privKey}}))
	if err != nil {
		t.Fatalf("newASTEngine: %v", err)
	}
	if pf := privEngine.byType[privKey].Fields; len(pf) != 1 || !slices.ContainsFunc(pf[0].InRefusals, func(r string) bool { return strings.Contains(r, "cannot allocate") }) {
		t.Errorf("fields %+v, want a request refusal naming the allocation", pf)
	}
	st := reflect.TypeFor[edges.QuotedReads]()
	key := Type{PkgPath: st.PkgPath(), Name: st.Name()}
	engine, err := newASTEngine(t.Context(), mustGenerator(t, &Registry{Types: []Type{key}}))
	if err != nil {
		t.Fatalf("newASTEngine: %v", err)
	}
	f := engine.byType[key].Fields
	if len(f) != 1 || f[0].Kind != kindQuoted || len(f[0].Refusals) != 0 ||
		!slices.ContainsFunc(f[0].InRefusals, func(r string) bool { return strings.Contains(r, "one side only") }) {
		t.Errorf("fields %+v, want a quoted read with one request refusal naming the one-sided option", f)
	}
}

// checkJSONShape asserts one present non-null marshaled value has the JSON
// kind the resolved field shape promises the TS consumer.
func checkJSONShape(t *testing.T, instance, wn string, fi *fieldInfo, v any) {
	t.Helper()
	kind := func(want string, ok bool) {
		if !ok {
			t.Errorf("I4: field %q (%s instance) resolved as %s but marshals as %T (%v)", wn, instance, want, v, v)
		}
	}
	switch fi.Kind {
	case kindRaw:
		// any JSON value
	case kindSlice:
		_, ok := v.([]any)
		kind("array ("+fi.TSType+")", ok)
	case kindMap, kindStruct:
		_, ok := v.(map[string]any)
		kind("object ("+fi.TSType+")", ok)
	case kindNumber, kindInt, kindUint:
		_, ok := v.(float64)
		kind("number", ok)
	case kindBool:
		_, ok := v.(bool)
		kind("boolean", ok)
	default:
		_, ok := v.(string)
		kind("string ("+fi.TSType+")", ok)
	}
}

// marshalToMap round-trips v through encoding/json into a generic map — the
// exact representation a TS client's JSON.parse hands the generated decoders.
func marshalToMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", v, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("json.Unmarshal(%T): %v", v, err)
	}
	return m
}

// fillValue populates v with deterministic non-zero data so a marshal of the
// result emits every emittable field. depth bounds recursive expansion
// (cyclic fixtures like TreeNode/CycleA stop at nil pointers, which marshal
// per their omitempty/optionality like any other nil).
func fillValue(v reflect.Value, depth int) {
	if depth <= 0 || !v.CanSet() {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		fillValue(v.Elem(), depth-1)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Unix(1700000000, 0).UTC()))
			return
		}
		for _, fv := range v.Fields() {
			fillValue(fv, depth-1)
		}
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() {
			v.Set(reflect.ValueOf(json.RawMessage(`{"k":1}`)))
			return
		}
		if v.Type().Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte("xy"))
			return
		}
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fillValue(s.Index(0), depth-1)
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		key := reflect.New(v.Type().Key()).Elem()
		fillValue(key, depth-1)
		val := reflect.New(v.Type().Elem()).Elem()
		fillValue(val, depth-1)
		m.SetMapIndex(key, val)
		v.Set(m)
	case reflect.Interface:
		v.Set(reflect.ValueOf("x"))
	default:
		// remaining kinds (chan/func/complex/...) never appear in wire fixtures
	}
}
