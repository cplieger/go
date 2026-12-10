package httpwire_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

func bound(n int64) *int64 { return new(n) }

func TestOutOfRange(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
		of   httpwire.RangeUnit
		lo   int64
		hi   int64
	}{
		{"items", `{"path":"n","code":"range","message":"1 to 8 items","range":{"min":1,"max":8,"of":"items"}}`, httpwire.RangeItems, 1, 8},
		{"value", `{"path":"n","code":"range","message":"an integer from -3 to 9","range":{"min":-3,"max":9,"of":"value"}}`, httpwire.RangeValue, -3, 9},
		{"characters", `{"path":"n","code":"range","message":"0 to 40 characters","range":{"min":0,"max":40,"of":"characters"}}`, httpwire.RangeCharacters, 0, 40},
		{"bytes", `{"path":"n","code":"range","message":"0 to 64 bytes","range":{"min":0,"max":64,"of":"bytes"}}`, httpwire.RangeBytes, 0, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(httpwire.OutOfRange("n", tc.lo, tc.hi, tc.of))
			if err != nil || string(b) != tc.want {
				t.Errorf("encoded %s (%v), want %s", b, err, tc.want)
			}
		})
	}
	t.Run("a field error with no range leaves the member out", func(t *testing.T) {
		b, _ := json.Marshal(httpwire.FieldError{Path: "a", Code: httpwire.FieldCodeRequired, Message: "required"})
		if string(b) != `{"path":"a","code":"required","message":"required"}` {
			t.Errorf("encoded %s", b)
		}
	})
}

// TestBinderFillsRange reads each bound from the type's own bound method:
// page.go Limit 1 to 200, decode_test.go itemKind Bytes 0 to 16, shortCode
// Bytes 2 to 4, itemNum Range 1 to 100, tags Count 1 to 3, bigNum Range 0 to
// 2^53 (past the safe integer, so its max is left out), decode_list_test.go
// heldPaths Count 1 to 3 and pairTags Count 2 to 3.
func TestBinderFillsRange(t *testing.T) {
	t.Run("a page limit over its range", func(t *testing.T) {
		s := newPageStore(t, 0)
		rec := s.get("/api/items?limit=500", sessionA)
		env := envelopeOf(t, rec)
		want := httpwire.FieldError{
			Path: "limit", Code: "range", Message: "an integer from 1 to 200",
			Range: &httpwire.FieldRange{Min: bound(1), Max: bound(200), Of: httpwire.RangeValue},
		}
		if rec.Code != http.StatusBadRequest || len(env.Fields) != 1 || !fieldEqual(env.Fields[0], want) {
			t.Errorf("answered %d %s", rec.Code, rec.Body)
		}
	})
	body := func(kind, tags, n, size string) string {
		return `{"name":"a","kind":"` + kind + `","tags":` + tags + `,"n":` + n + `,"copies":"1","size":` + size +
			`,"shape":{"type":"circle","radius":1}}`
	}
	for name, tc := range map[string]struct {
		body string
		path string
		want httpwire.FieldRange
	}{
		"a string over its Bytes": {
			body(strings.Repeat("k", 17), `["a"]`, "1", "1"), "kind",
			httpwire.FieldRange{Min: bound(0), Max: bound(16), Of: httpwire.RangeBytes},
		},
		"a string under its Bytes": {
			`{"name":"a","kind":"k","tags":["a"],"n":1,"copies":"1","size":1,"code":"a","shape":{"type":"circle","radius":1}}`, "code",
			httpwire.FieldRange{Min: bound(2), Max: bound(4), Of: httpwire.RangeBytes},
		},
		"an integer below Range": {
			body("k", `["a"]`, "0", "1"), "n",
			httpwire.FieldRange{Min: bound(1), Max: bound(100), Of: httpwire.RangeValue},
		},
		"a list over Count": {
			body("k", `["a","b","c","d"]`, "1", "1"), "tags",
			httpwire.FieldRange{Min: bound(1), Max: bound(3), Of: httpwire.RangeItems},
		},
		"a bound past the safe integer": {
			body("k", `["a"]`, "1", "9007199254740993"), "size",
			httpwire.FieldRange{Min: bound(0), Of: httpwire.RangeValue},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodPost, "/api/items", tc.body)
			env := envelopeOf(t, rec)
			for _, f := range env.Fields {
				if f.Path == tc.path {
					if f.Code != "range" || f.Range == nil || !rangeEqual(*f.Range, tc.want) {
						t.Errorf("field %+v range %+v, want range %+v", f, f.Range, tc.want)
					}
					return
				}
			}
			t.Errorf("answered %d %s, no field %q", rec.Code, rec.Body, tc.path)
		})
	}
	for name, tc := range map[string]struct {
		query, path string
		want        httpwire.FieldRange
	}{
		"a query list over its Count":            {"path=a&path=b&path=c&path=d", "path[3]", httpwire.FieldRange{Min: bound(1), Max: bound(3), Of: httpwire.RangeItems}},
		"an optional query list under its Count": {"path=ab&tag=t", "tag", httpwire.FieldRange{Min: bound(2), Max: bound(3), Of: httpwire.RangeItems}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodGet, "/api/holders?"+tc.query, "")
			env := envelopeOf(t, rec)
			if len(env.Fields) != 1 || env.Fields[0].Path != tc.path || env.Fields[0].Range == nil || !rangeEqual(*env.Fields[0].Range, tc.want) {
				t.Errorf("answered %d %s, want one field %q with range %+v", rec.Code, rec.Body, tc.path, tc.want)
			}
		})
	}
	t.Run("the Go type alone refuses a string under its Bytes", func(t *testing.T) {
		got := httpwire.CheckBodyAs(reflect.TypeFor[itemBody](), []byte(withItem(t, "code", `"a"`)))
		want := httpwire.FieldRange{Min: bound(2), Max: bound(4), Of: httpwire.RangeBytes}
		if len(got) != 1 || got[0].Path != "code" || got[0].Range == nil || !rangeEqual(*got[0].Range, want) {
			t.Errorf("CheckBodyAs = %+v, want code=range %+v", got, want)
		}
	})

	t.Run("a refusal that is not range carries none", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		rec := serve(d.api, http.MethodGet, "/api/items?limit=05", "")
		env := envelopeOf(t, rec)
		if len(env.Fields) != 1 || env.Fields[0].Code != "malformed" || env.Fields[0].Range != nil {
			t.Errorf("answered %d %s", rec.Code, rec.Body)
		}
	})
}

// TestRangeOnlyOnRangeCode holds the writer to the field item's range: a
// range only on code range, its bounds safe integers (envelope.go
// maxSafeInteger) in order, its unit one of the four.
func TestRangeOnlyOnRangeCode(t *testing.T) {
	good := &httpwire.FieldRange{Min: bound(1), Max: bound(8), Of: httpwire.RangeItems}
	for name, tc := range map[string]struct {
		field httpwire.FieldError
		kept  bool
	}{
		"a range on range":        {httpwire.FieldError{Path: "a", Code: "range", Message: "m", Range: good}, true},
		"a min alone":             {httpwire.FieldError{Path: "a", Code: "range", Message: "m", Range: &httpwire.FieldRange{Min: bound(-9007199254740991), Of: httpwire.RangeValue}}, true},
		"a range on required":     {httpwire.FieldError{Path: "a", Code: "required", Message: "m", Range: good}, false},
		"min over max":            {httpwire.FieldError{Path: "a", Code: "range", Message: "m", Range: &httpwire.FieldRange{Min: bound(9), Max: bound(8), Of: httpwire.RangeItems}}, false},
		"a bound past 2^53-1":     {httpwire.FieldError{Path: "a", Code: "range", Message: "m", Range: &httpwire.FieldRange{Max: bound(1 << 53), Of: httpwire.RangeValue}}, false},
		"a bound below -(2^53-1)": {httpwire.FieldError{Path: "a", Code: "range", Message: "m", Range: &httpwire.FieldRange{Min: bound(-(1 << 53)), Of: httpwire.RangeValue}}, false},
		"an unknown unit":         {httpwire.FieldError{Path: "a", Code: "range", Message: "m", Range: &httpwire.FieldRange{Max: bound(8), Of: "lines"}}, false},
		"an empty unit":           {httpwire.FieldError{Path: "a", Code: "range", Message: "m", Range: &httpwire.FieldRange{Max: bound(8)}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })
			rec := httptest.NewRecorder()
			newCatalog(t).WriteError(rec, requestWithID(t, "req-1"), &httpwire.Error{Code: "bad_body", Message: "x", Fields: []httpwire.FieldError{tc.field}})
			env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
			if err != nil {
				t.Fatalf("the writer wrote a body its own decoder refuses: %v: %s", err, rec.Body)
			}
			if len(env.Fields) != 1 || env.Fields[0].Path != "a" || env.Fields[0].Code != tc.field.Code {
				t.Fatalf("fields %+v", env.Fields)
			}
			logged := strings.Contains(buf.String(), "level=ERROR")
			if got := env.Fields[0].Range != nil; got != tc.kept || logged == tc.kept {
				t.Errorf("range kept %v, ERROR logged %v; want kept %v (%s)", got, logged, tc.kept, buf.String())
			}
			if tc.kept && !rangeEqual(*env.Fields[0].Range, *tc.field.Range) {
				t.Errorf("range %+v, want %+v", env.Fields[0].Range, tc.field.Range)
			}
		})
	}
}

// TestRangeUnitValues: RangeUnit lists its units in Values, the enum a
// document and a generated client read for a range's "of".
func TestRangeUnitValues(t *testing.T) {
	want := []string{"value", "characters", "bytes", "items"}
	if got := httpwire.RangeValue.Values(); !slices.Equal(got, want) {
		t.Errorf("Values() = %q, want %q", got, want)
	}
}
