package httpwire_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

func bound(n int64) *int64 { return new(n) }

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
		want := httpwire.EnvelopeField{
			Path: "limit", Code: "range", Message: "The value is outside the field's range.",
			Range: &httpwire.EnvelopeRange{Min: bound(1), Max: bound(200), Of: errcode.RangeValue},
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
		want httpwire.EnvelopeRange
	}{
		"a string over its Bytes": {
			body(strings.Repeat("k", 17), `["a"]`, "1", "1"), "kind",
			httpwire.EnvelopeRange{Min: bound(0), Max: bound(16), Of: errcode.RangeBytes},
		},
		"a string under its Bytes": {
			`{"name":"a","kind":"k","tags":["a"],"n":1,"copies":"1","size":1,"code":"a","shape":{"type":"circle","radius":1}}`, "code",
			httpwire.EnvelopeRange{Min: bound(2), Max: bound(4), Of: errcode.RangeBytes},
		},
		"an integer below Range": {
			body("k", `["a"]`, "0", "1"), "n",
			httpwire.EnvelopeRange{Min: bound(1), Max: bound(100), Of: errcode.RangeValue},
		},
		"a list over Count": {
			body("k", `["a","b","c","d"]`, "1", "1"), "tags",
			httpwire.EnvelopeRange{Min: bound(1), Max: bound(3), Of: errcode.RangeItems},
		},
		"a bound past the safe integer": {
			body("k", `["a"]`, "1", "9007199254740993"), "size",
			httpwire.EnvelopeRange{Min: bound(0), Of: errcode.RangeValue},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodPost, "/api/items/put", tc.body)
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
		want        httpwire.EnvelopeRange
	}{
		"a query list over its Count":            {"path=a&path=b&path=c&path=d", "path[3]", httpwire.EnvelopeRange{Min: bound(1), Max: bound(3), Of: errcode.RangeItems}},
		"an optional query list under its Count": {"path=ab&tag=t", "tag", httpwire.EnvelopeRange{Min: bound(2), Max: bound(3), Of: errcode.RangeItems}},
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
		want := errcode.Range{Min: bound(2), Max: bound(4), Of: errcode.RangeBytes}
		if len(got) != 1 || got[0].Path != "code" || got[0].Range == nil || !rangeEqual(httpwire.EnvelopeRange(*got[0].Range), httpwire.EnvelopeRange(want)) {
			t.Errorf("CheckBodyAs = %+v, want code=range %+v", got, want)
		}
	})

	t.Run("a refusal that is not range carries none", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		rec := serve(d.api, http.MethodGet, "/api/items/all?limit=05", "")
		env := envelopeOf(t, rec)
		if len(env.Fields) != 1 || env.Fields[0].Code != "malformed" || env.Fields[0].Range != nil {
			t.Errorf("answered %d %s", rec.Code, rec.Body)
		}
	})
}

// TestRangeOnlyOnRangeCode holds the writer to errcode's Range rules: a
// range only on code range, its bounds safe integers in order, its unit one
// of the four; any other answers internal_error.
func TestRangeOnlyOnRangeCode(t *testing.T) {
	good := &errcode.Range{Min: bound(1), Max: bound(8), Of: errcode.RangeItems}
	for name, tc := range map[string]struct {
		field errcode.Field
		kept  bool
	}{
		"a range on range":        {errcode.Field{Path: "a", Code: errcode.FieldRange, Range: good}, true},
		"a min alone":             {errcode.Field{Path: "a", Code: errcode.FieldRange, Range: &errcode.Range{Min: bound(-9007199254740991), Of: errcode.RangeValue}}, true},
		"a range on required":     {errcode.Field{Path: "a", Code: errcode.FieldRequired, Range: good}, false},
		"min over max":            {errcode.Field{Path: "a", Code: errcode.FieldRange, Range: &errcode.Range{Min: bound(9), Max: bound(8), Of: errcode.RangeItems}}, false},
		"a bound past 2^53-1":     {errcode.Field{Path: "a", Code: errcode.FieldRange, Range: &errcode.Range{Max: bound(1 << 53), Of: errcode.RangeValue}}, false},
		"a bound below -(2^53-1)": {errcode.Field{Path: "a", Code: errcode.FieldRange, Range: &errcode.Range{Min: bound(-(1 << 53)), Of: errcode.RangeValue}}, false},
		"an unknown unit":         {errcode.Field{Path: "a", Code: errcode.FieldRange, Range: &errcode.Range{Max: bound(8), Of: "lines"}}, false},
		"an empty unit":           {errcode.Field{Path: "a", Code: errcode.FieldRange, Range: &errcode.Range{Max: bound(8)}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })
			rec := httptest.NewRecorder()
			newCatalog(t).WriteError(rec, requestWithID(t, "req-1"), &httpwire.Error{Code: "bad_body", Message: "x", Fields: []errcode.Field{tc.field}})
			env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
			if err != nil {
				t.Fatalf("the writer wrote a body its own decoder refuses: %v: %s", err, rec.Body)
			}
			logged := strings.Contains(buf.String(), "level=ERROR")
			if !tc.kept {
				if env.Code != "internal_error" || !logged {
					t.Errorf("answered %s, ERROR logged %v; want internal_error, logged", env.Code, logged)
				}
				return
			}
			if env.Code != "bad_body" || len(env.Fields) != 1 || env.Fields[0].Range == nil || logged {
				t.Fatalf("answered %s %+v, ERROR logged %v; want bad_body with its range", env.Code, env.Fields, logged)
			}
			if !rangeEqual(*env.Fields[0].Range, httpwire.EnvelopeRange(*tc.field.Range)) {
				t.Errorf("range %+v, want %+v", env.Fields[0].Range, tc.field.Range)
			}
		})
	}
}
