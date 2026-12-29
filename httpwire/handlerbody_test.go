package httpwire_test

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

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
			rec := answer(c.mustBuild(t), request(http.MethodPut, "/api/settings", `{"name":"x"}`, "If-Match", fixtureIfMatch))
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || !slices.Equal(fieldCodes(env), tc.fields) {
				t.Errorf("answered %d %s %v, want %d %s %v", rec.Code, env.Code, fieldCodes(env), tc.status, tc.code, tc.fields)
			}
			if tc.listed && env.Remediation != "Fix the fields the error names, then send the request again." {
				t.Errorf("remediation %q, want the key-neutral sentence", env.Remediation)
			}
			if logged := sink.has("ERROR"); logged == tc.listed {
				t.Errorf("an ERROR line logged = %v, want %v: %v", logged, !tc.listed, sink.all())
			}
		})
	}
}

func TestTheDefaultCatalogsInvalidBodyAndBadHeaderRemediations(t *testing.T) {
	for code, want := range map[errcode.Code]string{
		"invalid_body": "Fix the fields the error names, then send the request again.",
		"bad_header":   "Fix the request headers, then send the request again.",
	} {
		if got, _ := fixtureCatalog(t).Lookup(code); got.Remediation != want {
			t.Errorf("%s remediation = %q, want %q", code, got.Remediation, want)
		}
	}
}
