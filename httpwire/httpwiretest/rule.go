package httpwiretest

import (
	"cmp"
	"encoding"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// Rule holds a rule of the app to what its findings say they rest on. It runs
// rule on sent, and again with one field at a time as it is stored and as it
// is when nobody has filled it in. It fails t where a finding that names
// fields goes or comes with a field it does not name: such a finding would
// pass as a mere warning after that field was changed. It runs rule with
// every field empty as well, since a check does, so a rule that cannot bear
// that panics here. It fails t also where the rule makes a mistake, such as a
// field the body does not have. stored is nil for something new.
func Rule[T any](t testing.TB, stored *T, sent T, rule func(*httpwire.Findings, T)) {
	t.Helper()
	var none T
	found(t, stored, none, rule)
	from := []reflect.Value{reflect.ValueOf(none)}
	if stored != nil {
		found(t, stored, *stored, rule)
		from = append(from, reflect.ValueOf(*stored))
	}
	base := found(t, stored, sent, rule)
	for _, f := range leaves(reflect.TypeFor[T](), "", nil) {
		for _, v := range from {
			other, changed := with(sent, f, v)
			if !changed {
				continue
			}
			for of, restsOn := range apart(base, found(t, stored, other, rule)) {
				if len(restsOn) > 0 && !slices.ContainsFunc(restsOn, func(at string) bool { return meet(at, f.path) }) {
					t.Errorf("httpwiretest: Rule: the finding %s rests on %q and hangs on %s too: name it, or name nothing", of, restsOn, f.path)
				}
			}
		}
	}
}

// with is sent with the field f as v has it, and whether that changes it.
func with[T any](sent T, f leaf, v reflect.Value) (other T, changed bool) {
	was, is := v, reflect.ValueOf(&sent).Elem()
	for _, i := range f.index {
		if is.Kind() == reflect.Pointer {
			if is.IsNil() {
				return sent, false
			}
			own := reflect.New(is.Type().Elem())
			own.Elem().Set(is.Elem())
			is.Set(own)
			is = own.Elem()
			if was.IsNil() {
				was = reflect.New(was.Type().Elem())
			}
			was = was.Elem()
		}
		was, is = was.Field(i), is.Field(i)
	}
	if !was.CanInterface() || !is.CanSet() || reflect.DeepEqual(was.Interface(), is.Interface()) {
		return sent, false
	}
	is.Set(was)
	return sent, true
}

// leaf is a field of a rule's value by its path in the JSON: a member that is
// no struct of its own, a list or a map as one. A struct behind a pointer or in a
// Null is one, and so is each member of it.
type leaf struct {
	path  string
	index []int
}

func leaves(t reflect.Type, under string, index []int, met ...reflect.Type) (all []leaf) {
	if t.Kind() != reflect.Struct || slices.Contains(met, t) {
		return nil
	}
	met = append(slices.Clone(met), t)
	for i := range t.NumField() {
		f := t.Field(i)
		path, taken := pathOf(&f, under)
		if !taken {
			continue
		}
		at := append(slices.Clone(index), i)
		of, inside := opened(f.Type)
		var inner []leaf
		if !ownForm(of) {
			inner = leaves(of, path, append(slices.Clone(at), inside...), met...)
		}
		all = append(all, inner...)
		if f.IsExported() && (len(inner) == 0 || of != f.Type && path != under) {
			all = append(all, leaf{path, at})
		}
	}
	return all
}

// pathOf is the path of field f of a struct at under, that of the struct for an
// embedded one, and whether JSON carries f.
func pathOf(f *reflect.StructField, under string) (path string, taken bool) {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	switch {
	case name == "-" || !f.IsExported() && !f.Anonymous:
		return "", false
	case f.Anonymous && name == "":
		return under, true
	case under == "":
		return cmp.Or(name, f.Name), true
	}
	return under + "." + cmp.Or(name, f.Name), true
}

// opened is what a pointer or a Null of type t holds, and the steps there.
func opened(t reflect.Type) (of reflect.Type, inside []int) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if v := wirelink.NullOf(t); v != nil && t.Field(0).Type == v {
		return v, []int{0}
	}
	return t, nil
}

func ownForm(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(reflect.TypeFor[json.Unmarshaler]()) || p.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

// meet reports whether one of two paths leads to the other.
func meet(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	rest, ok := strings.CutPrefix(b, a)
	return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}

// apart is the findings that only one of a and b has.
func apart(a, b map[string][]string) map[string][]string {
	out := map[string][]string{}
	for of, restsOn := range a {
		if _, both := b[of]; !both {
			out[of] = restsOn
		}
	}
	for of, restsOn := range b {
		if _, both := a[of]; !both {
			out[of] = restsOn
		}
	}
	return out
}

// found is what each finding of a rule rests on, by its code, its field and
// the value it closes.
func found[T any](t testing.TB, stored *T, sent T, rule func(*httpwire.Findings, T)) map[string][]string {
	out := map[string][]string{}
	f := httpwire.FindingsOf(t.Context(), stored, sent, rule)
	if wrong := wirelink.Findings(f, func(of string, restsOn []string) { out[of] = restsOn }); wrong != "" {
		t.Errorf("httpwiretest: Rule: the rule cannot be used, and a request it meets so fails: %s", wrong)
	}
	return out
}

// Check sends save, a request to a row with a Check, to its check and then to
// the row itself, and fails t where the two do not agree on what is refused:
// each field with its code. save carries its own principal, and it lands where
// nothing stands against it.
func Check(t testing.TB, api *httpwire.API, save *http.Request) {
	t.Helper()
	c := newChecker(t, api)
	if !slices.ContainsFunc(c.order, func(ep *httpwire.Endpoint) bool { return ep.Check && c.reaches(ep, save) }) {
		t.Fatalf("httpwiretest: Check: %s %s reaches no row with a Check", save.Method, save.URL.Path)
		return
	}
	body, err := io.ReadAll(save.Body)
	if err != nil {
		t.Fatalf("httpwiretest: Check: %v", err)
		return
	}
	ask := withBody(save, body)
	ask.Method, ask.URL.Path, ask.RequestURI = http.MethodPost, save.URL.Path+"/check", ""
	if save.URL.RawPath != "" {
		ask.URL.RawPath = save.URL.RawPath + "/check"
	}
	ask.Header.Del("If-Match")
	ask.Header.Del("Idempotency-Key")
	said, did := httptest.NewRecorder(), httptest.NewRecorder()
	api.ServeHTTP(said, ask)
	api.ServeHTTP(did, withBody(save, body))
	refused, byRule := refusedBy(did)
	if also, _ := refusedBy(said); said.Code != http.StatusOK && answerCode(said) == answerCode(did) && maps.Equal(also, refused) {
		return
	}
	shut, err := shutBy(said)
	if err != nil || !agree(shut, refused, byRule) || len(refused) == 0 && did.Code >= http.StatusBadRequest {
		t.Errorf("httpwiretest: Check: the check answers %d %s, and the save %d %s, want the same fields refused", said.Code, clip(said.Body.Bytes()), did.Code, clip(did.Body.Bytes()))
	}
}

// agree reports whether a check shuts what its save refused. A save stops at
// what the types refuse, before its rule, so its check may then say more.
func agree(shut, refused map[string]errcode.Code, byRule bool) bool {
	for at, code := range refused {
		if shut[at] != code {
			return false
		}
	}
	return len(shut) == len(refused) || !byRule && len(refused) > 0
}

// shutBy is the code of each field that a check's answer refuses.
func shutBy(rec *httptest.ResponseRecorder) (map[string]errcode.Code, error) {
	var c httpwire.Checked
	if rec.Code != http.StatusOK {
		return nil, errNoCheck
	}
	err := json.Unmarshal(rec.Body.Bytes(), &c)
	out := map[string]errcode.Code{}
	for at, f := range c.Fields {
		if f.Code != "" {
			out[at] = f.Code
		}
	}
	return out, err
}

var errNoCheck = errors.New("the check refuses the request")

// refusedBy is the code of each field a save refused, none where it landed, and
// whether its rule did it.
func refusedBy(rec *httptest.ResponseRecorder) (fields map[string]errcode.Code, byRule bool) {
	fields = map[string]errcode.Code{}
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		return fields, false
	}
	for _, f := range env.Fields {
		fields[f.Path] = f.Code
	}
	return fields, env.Message == wirelink.BrokenRule
}
