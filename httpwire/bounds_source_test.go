package httpwire_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"net/textproto"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// TestDocumentBoundsComeFromGoMethods holds each bound, enum and oneOf a test
// table's document states on a row's own types to one of the type's
// methods, so the Go type alone can check every request and answer.
func TestDocumentBoundsComeFromGoMethods(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile("testdata/openapi/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name, tc := range map[string]struct {
		tb  *httpwire.Table
		doc []byte
	}{
		"fixture":     {fixtureTable(t), apiDoc(t)},
		"decode":      {decodeTable(), decodeDoc(t)},
		"headers":     {headerTable(t), headerDoc(t)},
		"page":        {pageTable(t), pageDoc(t)},
		"ifmatch":     {ifMatchTable(), ifMatchDoc(t)},
		"conditional": {conditionalTable(), conditionalDoc(t)},
		"prefix":      {prefixTable(), prefixDoc(t)},
		"person":      {personTable(t), read("person.json")},
		"requestkind": {requestKindTable(t), read("requestkind.json")},
		"keyed":       {keyedTable(t), read("keyed.json")},
		"transport":   {transportTable(t), read("transport.json")},
		"document":    {documentTable("/api"), documentDoc("/api")},
	} {
		t.Run(name, func(t *testing.T) {
			for _, p := range unbackedBounds(t, tc.tb, tc.doc) {
				t.Error(p)
			}
		})
	}
}

// boundWalker pairs a document's schemas with the Go types they describe.
type boundWalker struct {
	schemas  map[string]any
	seen     map[string]bool
	problems []string
}

func unbackedBounds(t *testing.T, tb *httpwire.Table, doc []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var d map[string]any
	if err := dec.Decode(&d); err != nil {
		t.Fatal(err)
	}
	w := &boundWalker{seen: map[string]bool{}}
	if c, ok := d["components"].(map[string]any); ok {
		w.schemas, _ = c["schemas"].(map[string]any)
	}
	ops := map[string]map[string]any{}
	paths, _ := d["paths"].(map[string]any)
	for _, item := range paths {
		for _, op := range item.(map[string]any) {
			if op, ok := op.(map[string]any); ok {
				if id, ok := op["operationId"].(string); ok {
					ops[id] = op
				}
			}
		}
	}
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		op := ops[ep.Name]
		if op == nil {
			continue
		}
		params, _ := op["parameters"].([]any)
		for _, p := range params {
			p := p.(map[string]any)
			name, _ := p["name"].(string)
			var ft reflect.Type
			switch p["in"] {
			case "path":
				ft = wireField(ep.Params, "json", name)
			case "query":
				ft = wireField(ep.Query, "json", name)
			case "header":
				ft = wireField(ep.Headers, "header", textproto.CanonicalMIMEHeaderKey(name))
			}
			if ft != nil {
				w.walk(ft, p["schema"], fmt.Sprintf("%s %s %s", ep.Name, p["in"], name))
			}
		}
		if body := jsonSchema(op["requestBody"]); body != nil && ep.Request != nil {
			w.walk(ep.Request, body, ep.Name+" requestBody")
		}
		responses, _ := op["responses"].(map[string]any)
		for st, r := range responses {
			s := jsonSchema(r)
			if s == nil || st[0] != '2' {
				continue
			}
			rt := ep.Response
			for _, sc := range ep.Successes {
				if strconv.Itoa(sc.Status) == st {
					rt = sc.Response
				}
			}
			if rt != nil {
				w.walk(rt, s, ep.Name+" response "+st)
			}
		}
	}
	return w.problems
}

// jsonSchema is the application/json schema of a request body or response.
func jsonSchema(v any) any {
	m, _ := v.(map[string]any)
	content, _ := m["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	return media["schema"]
}

// wireField is the type of struct t's field whose tag key names name,
// looking through embedded structs; nil when there is none.
func wireField(t reflect.Type, key, name string) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	for f := range t.Fields() {
		tag, _, _ := strings.Cut(f.Tag.Get(key), ",")
		if key == "header" {
			tag = textproto.CanonicalMIMEHeaderKey(tag)
		}
		switch {
		case f.Anonymous && tag == "" && f.Type.Kind() == reflect.Struct:
			if ft := wireField(f.Type, key, name); ft != nil {
				return ft
			}
		case f.IsExported() && cmp.Or(tag, f.Name) == name:
			return f.Type
		}
	}
	return nil
}

func (w *boundWalker) walk(t reflect.Type, v any, at string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	s, _ := v.(map[string]any)
	if ref, ok := s["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if key := t.String() + " " + name; !w.seen[key] {
			w.seen[key] = true
			w.walk(t, w.schemas[name], at+" "+name)
		}
		return
	}
	if _, union := s["oneOf"]; union && !reflect.Zero(t).MethodByName("Cases").IsValid() {
		w.fail(at, "a oneOf on %s, which has no Cases method", t)
	}
	for _, k := range []string{"anyOf", "oneOf"} {
		alts, _ := s[k].([]any)
		for _, alt := range alts {
			w.walk(t, alt, at)
		}
	}
	w.check(t, s, at)
	switch t.Kind() {
	case reflect.Struct:
		props, _ := s["properties"].(map[string]any)
		bounds := libraryBounds(t)
		for name, p := range props {
			if b, ok := bounds[name]; ok {
				w.libraryBound(t, b, p, at+"."+name)
				continue
			}
			if ft := wireField(t, "json", name); ft != nil {
				w.walk(ft, p, at+"."+name)
			}
		}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() != reflect.Uint8 && s["items"] != nil {
			w.walk(t.Elem(), s["items"], at+"[]")
		}
	case reflect.Map:
		if s["additionalProperties"] != nil {
			w.walk(t.Elem(), s["additionalProperties"], at+"{}")
		}
	default:
		// A scalar has no member schemas to walk.
	}
}

// libraryBounds is Bounds of t and of each struct t embeds, whose members
// encoding/json writes as t's own.
func libraryBounds(t reflect.Type) map[string]httpwire.IntBound {
	out, _ := httpwire.Bounds(t)
	for f := range t.Fields() {
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			for name, b := range libraryBounds(f.Type) {
				if _, own := out[name]; !own {
					if out == nil {
						out = map[string]httpwire.IntBound{}
					}
					out[name] = b
				}
			}
		}
	}
	return out
}

// libraryBound holds a library member's integer bound to Bounds.
func (w *boundWalker) libraryBound(t reflect.Type, b httpwire.IntBound, v any, at string) {
	s, _ := v.(map[string]any)
	if lo, ok := docInt(s, "minimum"); ok && lo != b.Min {
		w.fail(at, "minimum %d, but Bounds(%s) says %d", lo, t, b.Min)
	}
	if hi, ok := docInt(s, "maximum"); ok && hi != b.Max {
		w.fail(at, "maximum %d, but Bounds(%s) says %d", hi, t, b.Max)
	}
}

// check holds the bound keywords of schema s to t's bound methods: an
// integer's minimum and maximum to Range or its kind, a string's byte bounds
// and maxLength (their coarse form, a code point being at least one byte) to
// Bytes, an array's item counts to Count. No method states a character
// minimum, so minLength is never backed.
func (w *boundWalker) check(t reflect.Type, s map[string]any, at string) {
	lo, loOK := docInt(s, "minimum")
	hi, hiOK := docInt(s, "maximum")
	if loOK || hiOK {
		klo, khi, isInt := intBounds(t)
		switch {
		case !isInt:
			w.fail(at, "an integer bound on %s, which is no integer type", t)
		case loOK && lo != klo, hiOK && hi != khi:
			w.fail(at, "minimum %d and maximum %d, but %s holds %d to %d", lo, hi, t, klo, khi)
		}
	}
	if n, ok := docInt(s, "minLength"); ok {
		w.fail(at, "minLength %d on %s, a character count no bound method states", n, t)
	}
	for _, k := range []string{"maxLength", "x-min-bytes", "x-max-bytes"} {
		n, ok := docInt(s, k)
		if !ok {
			continue
		}
		blo, bhi, has := pairMethod(t, "Bytes")
		switch {
		case !has:
			w.fail(at, "%s %d on %s, which has no Bytes method", k, n, t)
		case k == "x-min-bytes" && n != blo, k != "x-min-bytes" && n != bhi:
			w.fail(at, "%s %d, but %s's Bytes is %d to %d", k, n, t, blo, bhi)
		}
	}
	if enum, ok := s["enum"].([]any); ok {
		m := reflect.Zero(t).MethodByName("Values")
		switch {
		case !m.IsValid():
			w.fail(at, "an enum on %s, which has no Values method", t)
		case fmt.Sprint(enum) != fmt.Sprint(m.Call(nil)[0].Interface()):
			w.fail(at, "enum %v, but %s's Values is %v", enum, t, m.Call(nil)[0].Interface())
		}
	}
	w.stated(t, s, at, "string", "Bytes", "x-min-bytes", "x-max-bytes")
	w.stated(t, s, at, "array", "Count", "minItems", "maxItems")
	for _, k := range []string{"minItems", "maxItems"} {
		n, ok := docInt(s, k)
		if !ok {
			continue
		}
		clo, chi, has := pairMethod(t, "Count")
		switch {
		case !has:
			w.fail(at, "%s %d on %s, which has no Count method", k, n, t)
		case k == "minItems" && n != clo, k == "maxItems" && n != chi:
			w.fail(at, "%s %d, but %s's Count is %d to %d", k, n, t, clo, chi)
		}
	}
}

// stated fails a schema of type typ that leaves out a bound t's method
// declares: its upper end always, its lower end when above zero.
func (w *boundWalker) stated(t reflect.Type, s map[string]any, at, typ, method, minKey, maxKey string) {
	lo, _, has := pairMethod(t, method)
	if !has || s["type"] != typ {
		return
	}
	if _, ok := docInt(s, maxKey); !ok {
		w.fail(at, "%s's %s, but the schema states no %s", t, method, maxKey)
	}
	if _, ok := docInt(s, minKey); !ok && lo > 0 {
		w.fail(at, "%s's %s starts at %d, but the schema states no %s", t, method, lo, minKey)
	}
}

func (w *boundWalker) fail(at, format string, args ...any) {
	w.problems = append(w.problems, at+": "+fmt.Sprintf(format, args...))
}

func docInt(s map[string]any, k string) (int64, bool) {
	n, ok := s[k].(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil {
		return math.MaxInt64, true
	}
	return i, true
}

// intBounds is integer type t's Range, else the bounds of its kind within
// ±(2^53 - 1).
func intBounds(t reflect.Type) (lo, hi int64, ok bool) {
	if m := reflect.Zero(t).MethodByName("Range"); m.IsValid() {
		out := m.Call(nil)
		return out[0].Int(), out[1].Int(), true
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return max(int64(-1)<<(t.Bits()-1), -(1<<53 - 1)), min(int64(1)<<(t.Bits()-1)-1, 1<<53-1), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return 0, 1<<min(t.Bits(), 53) - 1, true
	default:
		return 0, 0, false
	}
}

// pairMethod calls t's value method name, which answers two ints.
func pairMethod(t reflect.Type, name string) (lo, hi int64, ok bool) {
	m := reflect.Zero(t).MethodByName(name)
	if !m.IsValid() || m.Type().NumIn() != 0 || m.Type().NumOut() != 2 {
		return 0, 0, false
	}
	out := m.Call(nil)
	return out[0].Int(), out[1].Int(), true
}
