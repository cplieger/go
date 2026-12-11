package httpwire_test

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// TestHandlerInvalidBody pins ballot 11182 (option A): a row that lists
// invalid_body in its own Codes answers it from its handler with field
// errors, a fixed field code or one of the row's own codes; a row that does
// not list it answers internal_error, logged, since the code is otherwise
// the binder's typed-stage refusal.
func TestHandlerInvalidBody(t *testing.T) {
	refused := &httpwire.Error{Code: "invalid_body", Fields: []errcode.Field{
		{Path: "name", Code: errcode.FieldRequired},
		{Path: "name", Code: "auth_bad_request"},
	}}
	for name, tc := range map[string]struct {
		listed bool
		status int
		code   errcode.Code
		fields []string
	}{
		"a row listing it":         {true, http.StatusBadRequest, "invalid_body", []string{"name=auth_bad_request", "name=required"}},
		"a row that does not list": {false, http.StatusInternalServerError, "internal_error", nil},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			row(c.tb, "settings.save").Codes = []errcode.Code{"auth_bad_request"}
			if tc.listed {
				row(c.tb, "settings.save").Codes = append(row(c.tb, "settings.save").Codes, "invalid_body")
			}
			c.binds["settings.save"] = httpwire.Bind("settings.save", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
				return httpwire.None{}, refused
			})
			rec := answer(c.mustBuild(t), request(http.MethodPatch, "/api/settings", `{"name":"x"}`, "If-Match", fixtureIfMatch))
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || !slices.Equal(fieldCodes(env), tc.fields) {
				t.Errorf("answered %d %s %v, want %d %s %v", rec.Code, env.Code, fieldCodes(env), tc.status, tc.code, tc.fields)
			}
			if tc.listed && env.Remediation != "Fix the fields the error names, then send the request again." {
				t.Errorf("remediation %q, want ballot 11182's key-neutral sentence", env.Remediation)
			}
			if logged := sink.has("ERROR"); logged == tc.listed {
				t.Errorf("an ERROR line logged = %v, want %v: %v", logged, !tc.listed, sink.all())
			}
		})
	}
}

// TestRemediationsHoldForEveryRow pins the sweep ballot 11182 asked for: a
// library code's remediation says nothing that is false for a row answering
// it. invalid_body and bad_query reach unkeyed and GET rows, so neither names
// a key; a header refusal carries no field (owner reply 11016), so
// bad_header's names none.
func TestRemediationsHoldForEveryRow(t *testing.T) {
	for code, want := range map[errcode.Code]string{
		"invalid_body": "Fix the fields the error names, then send the request again.",
		"bad_header":   "Fix the request headers, then send the request again.",
	} {
		if got, _ := fixtureCatalog(t).Lookup(code); got.Remediation != want {
			t.Errorf("%s remediation = %q, want %q", code, got.Remediation, want)
		}
	}
}
