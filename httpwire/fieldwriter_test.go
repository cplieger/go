package httpwire_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// fieldSpecs are the codes the field writer tests answer, beside the
// fixture's: the handler's own refusal and a domain code a field may carry.
func fieldSpecs() map[errcode.Code]httpwire.Spec {
	return map[errcode.Code]httpwire.Spec{
		"settings_invalid":    {Status: http.StatusBadRequest, Remediation: "Fix the settings the error names."},
		"auth_username_taken": {Status: http.StatusConflict, Remediation: "Choose another user name."},
	}
}

// fieldAPI binds jobs.get, whose union holds both fieldSpecs codes, to
// answer settings_invalid with fields.
func fieldAPI(t *testing.T, fields []errcode.Field) (*httpwire.API, *logSink) {
	t.Helper()
	c := newCase(t)
	c.tb.Catalog = fixtureCatalog(t, fieldSpecs())
	ep := row(c.tb, "jobs.get")
	ep.Codes = append(ep.Codes, "settings_invalid", "auth_username_taken")
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		return job{}, &httpwire.Error{Code: "settings_invalid", Fields: fields}
	})
	return c.mustBuild(t), sink
}

// The writer holds each field to errcode's rules and writes its message:
// one fixed sentence per field code, the remediation of a row-union code
// (vote 10464 A′; design note K10b-3 "Writer rules" and its message table).
// A field errcode refuses, one over 4096 bytes of path, or one whose code is
// neither answers internal_error, logged with the row and the field's index,
// never its path.
func TestWriterFields(t *testing.T) {
	lo, hi := int64(1), int64(8)
	long := strings.Repeat("a", 4097)
	for name, tc := range map[string]struct {
		fields  []errcode.Field
		want    []httpwire.EnvelopeField // nil answers internal_error
		problem []string                 // the ERROR line's parts
	}{
		"a fixed code": {
			fields: []errcode.Field{{Path: "theme", Code: errcode.FieldRequired}},
			want:   []httpwire.EnvelopeField{{Path: "theme", Code: "required", Message: "The field is required."}},
		},
		"every fixed code's sentence": {
			fields: []errcode.Field{
				{Path: "a", Code: errcode.FieldMalformed},
				{Path: "b", Code: errcode.FieldUnknown},
				{Path: "c", Code: errcode.FieldEnum},
				{Path: "d", Code: errcode.FieldUnion},
				{Path: "e", Code: errcode.FieldPattern},
				{Path: "f[x]", Code: errcode.FieldDuplicate},
			},
			want: []httpwire.EnvelopeField{
				{Path: "a", Code: "malformed", Message: "The value is not in a form this field takes."},
				{Path: "b", Code: "unknown", Message: "The request takes no field at this path."},
				{Path: "c", Code: "enum", Message: "The value is not one of the field's allowed values."},
				{Path: "d", Code: "union", Message: "The value names no case of the union, or a member of another case."},
				{Path: "e", Code: "pattern", Message: "The value does not match the field's pattern."},
				{Path: "f[x]", Code: "duplicate", Message: "The list names this item twice."},
			},
		},
		"a range with its bounds": {
			fields: []errcode.Field{{Path: "tags", Code: errcode.FieldRange, Range: &errcode.Range{Min: &lo, Max: &hi, Of: errcode.RangeItems}}},
			want: []httpwire.EnvelopeField{{
				Path: "tags", Code: "range", Message: "The value is outside the field's range.",
				Range: &httpwire.EnvelopeRange{Min: &lo, Max: &hi, Of: errcode.RangeItems},
			}},
		},
		"a row-union code, worded by its remediation": {
			fields: []errcode.Field{{Path: "user_name", Code: "auth_username_taken"}},
			want:   []httpwire.EnvelopeField{{Path: "user_name", Code: "auth_username_taken", Message: "Choose another user name."}},
		},
		"a path out of errcode's grammar": {
			fields:  []errcode.Field{{Path: "user-name", Code: errcode.FieldRequired}},
			problem: []string{"breaks errcode's rules", "row=jobs.get", "code=settings_invalid", "field=0", "problem=invalid"},
		},
		"a path over 4096 bytes": {
			fields:  []errcode.Field{{Path: "theme", Code: errcode.FieldRequired}, {Path: long, Code: errcode.FieldRequired}},
			problem: []string{"breaks errcode's rules", "row=jobs.get", "field=1", "problem=path over 4096 bytes"},
		},
		"a range on another code": {
			fields:  []errcode.Field{{Path: "theme", Code: errcode.FieldRequired, Range: &errcode.Range{Of: errcode.RangeValue}}},
			problem: []string{"breaks errcode's rules", "row=jobs.get", "field=0", "problem=invalid"},
		},
		"a code outside the row's union": {
			fields:  []errcode.Field{{Path: "theme", Code: "job_busy"}},
			problem: []string{"neither a field code nor in the row's union", "row=jobs.get", "code=settings_invalid", "field=0", "field_code=job_busy"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			api, sink := fieldAPI(t, tc.fields)
			rec := serve(api, http.MethodGet, "/api/jobs/abc", "")
			env := envelopeOf(t, rec)
			if tc.want == nil {
				if rec.Code != http.StatusInternalServerError || env.Code != "internal_error" || len(env.Fields) != 0 {
					t.Errorf("answer %d %s %v, want 500 internal_error with no fields", rec.Code, env.Code, env.Fields)
				}
				if !sink.has("ERROR", tc.problem...) {
					t.Errorf("no ERROR line holding %v: %q", tc.problem, sink.all())
				}
				for _, f := range tc.fields {
					if strings.Contains(strings.Join(sink.all(), "\n"), f.Path) {
						t.Errorf("a log line holds the path %.20q", f.Path)
					}
				}
				return
			}
			if rec.Code != http.StatusBadRequest || env.Code != "settings_invalid" || !slices.EqualFunc(env.Fields, tc.want, fieldEqual) {
				t.Errorf("answer %d %s %+v, want 400 settings_invalid %+v", rec.Code, env.Code, env.Fields, tc.want)
			}
		})
	}
}

// Outside an API no row has a union, so only a fixed field code is written.
func TestWriterFieldsOutsideAnAPI(t *testing.T) {
	c := fixtureCatalog(t, fieldSpecs())
	for name, tc := range map[string]struct {
		code errcode.Code
		want errcode.Code
	}{
		"a fixed code":         {errcode.FieldRequired, "settings_invalid"},
		"a catalog row's code": {"auth_username_taken", "internal_error"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c.WriteError(rec, nil, &httpwire.Error{Code: "settings_invalid", Fields: []errcode.Field{{Path: "theme", Code: tc.code}}})
			if env := envelopeOf(t, rec); env.Code != tc.want {
				t.Errorf("answered %s, want %s", env.Code, tc.want)
			}
		})
	}
}
