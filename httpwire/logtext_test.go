package httpwire_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// secretText stands for what a driver or encoder error can carry: a URL
// holding a password.
const secretText = "postgres://app:hunter2@db:5432/app"

// leakyJob refuses to encode with secretText in its error, as a value the
// encoder refuses can be quoted in the encoder's error.
type leakyJob struct{ ID string }

func (leakyJob) MarshalJSON() ([]byte, error) {
	return nil, errors.New("dial " + secretText + " failed")
}

// leakyDetail is a detail type whose encoding fails with secretText.
type leakyDetail struct{}

func (leakyDetail) MarshalJSON() ([]byte, error) {
	return nil, errors.New("dial " + secretText + " failed")
}

// The binder's log lines name an error by its Go type, never its text
// (access app-security-standard rule 10.2: logs hold no adapter's error
// text).
func TestBinderLogsNoErrorText(t *testing.T) {
	secret := errors.New("dial " + secretText + " failed")
	for name, tc := range map[string]struct {
		run  func(t *testing.T) []string
		want []string
	}{
		"a handler error matching no code": {func(t *testing.T) []string {
			api, sink := errorAPI(t, secret)
			serve(api, http.MethodGet, "/api/jobs/abc", "")
			return sink.all()
		}, []string{"ERROR", "row=jobs.get", "code=internal_error", "error_type=*errors.errorString"}},
		"a handler code outside the catalog": {func(t *testing.T) []string {
			api, sink := errorAPI(t, &httpwire.Error{Code: errcode.Code(secretText)})
			rec := serve(api, http.MethodGet, "/api/jobs/abc", "")
			return append(sink.all(), "response "+rec.Body.String())
		}, []string{"ERROR", "row=jobs.get", "outside its row's union", "code_bytes=34"}},
		"a JSON handler's panic with an error": {func(t *testing.T) []string {
			return panicLines(t, "jobs.get", http.MethodGet, "/api/jobs/abc", fmt.Errorf("query: %w", secret))
		}, []string{"ERROR", "row=jobs.get", "code=internal_error", "panic_type=*fmt.wrapError"}},
		"a Stream handler's string panic": {func(t *testing.T) []string {
			return panicLines(t, "live.stream", http.MethodGet, "/api/stream", "dial "+secretText)
		}, []string{"ERROR", "row=live.stream", "code=internal_error", "panic_type=string"}},
		"a Keyed handler's panic": {func(t *testing.T) []string {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) { panic(secret) }
			rec := kf.quickJob(testKey("p"))
			return append(kf.log.all(), "response "+rec.Body.String())
		}, []string{"ERROR", "row=jobs.quick", "panic_type=*errors.errorString"}},
		"a store's panicking lookup": {func(t *testing.T) []string {
			s := newMemStore()
			s.setHooks(func(context.Context, string) { panic(secret) }, nil)
			kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
			rec := kf.quickJob(testKey("s"))
			return append(kf.log.all(), "response "+rec.Body.String())
		}, []string{"ERROR", "row=jobs.quick", "during a lookup", "panic_type=*errors.errorString"}},
		"detail names that collide once cleaned": {func(t *testing.T) []string {
			return catalogLines(t, detailCatalog(t), &httpwire.Error{Code: "arr_raw", Message: "x", Detail: rawDetail{raw: `{"hunter2\n":1,"hunter2\r":2}`}})
		}, []string{"ERROR", "code=arr_raw", "problem="}},
		"a code with no catalog row": {func(t *testing.T) []string {
			return catalogLines(t, newCatalog(t), &httpwire.Error{Code: errcode.Code(secretText)})
		}, []string{"ERROR", "no catalog row", "code_bytes=34"}},
		"a reason outside the code grammar": {func(t *testing.T) []string {
			return catalogLines(t, newCatalog(t), &httpwire.Error{Code: "bad_query", Reason: secretText})
		}, []string{"ERROR", "code=bad_query", "reason_bytes=34"}},
		"an upstream service outside the code grammar": {func(t *testing.T) []string {
			return catalogLines(t, newCatalog(t), &httpwire.Error{Code: "bad_query", Upstream: &httpwire.Upstream{Service: secretText}})
		}, []string{"ERROR", "code=bad_query", "service_bytes=34"}},
		"a field breaking errcode's rules": {func(t *testing.T) []string {
			return catalogLines(t, newCatalog(t), &httpwire.Error{Code: "bad_query", Fields: []errcode.Field{
				{Path: "q", Code: errcode.FieldRequired},
				{Path: "custom[" + strings.ReplaceAll(secretText, "/", "") + "]", Code: errcode.FieldRange, Range: &errcode.Range{Of: secretText}},
			}})
		}, []string{"ERROR", "field=1", "problem=invalid"}},
		"a field code outside every union": {func(t *testing.T) []string {
			return catalogLines(t, newCatalog(t), &httpwire.Error{Code: "bad_query", Fields: []errcode.Field{
				{Path: "custom[" + strings.ReplaceAll(secretText, "/", "") + "]", Code: "hunter2"},
			}})
		}, []string{"ERROR", "field=0", "field_code_bytes=7"}},
		"an answer the encoder refuses": {func(t *testing.T) []string {
			c := newCase(t)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			row(c.tb, "jobs.get").Response = reflect.TypeFor[leakyJob]()
			c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (leakyJob, error) {
				return leakyJob{ID: "x"}, nil
			})
			serve(c.mustBuild(t), http.MethodGet, "/api/jobs/abc", "")
			return sink.all()
		}, []string{"ERROR", "row=jobs.get", "code=internal_error", "error_type=*json.MarshalerError"}},
		"a producer's error": {func(t *testing.T) []string {
			c := newCase(t)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(http.ResponseWriter, *http.Request) error { return secret })
			serveSession(c.mustBuild(t), http.MethodPost, "/api/archive", "")
			return sink.all()
		}, []string{"ERROR", "row=archive.export", "error_type=*errors.errorString"}},
		"a guard's Person error": {func(t *testing.T) []string {
			sink := &logSink{}
			pc := newPersonCase(t, httpwire.WithLogger(slog.New(sink)))
			pc.action = "secret_retarget"
			answer(pc.api, request(http.MethodPost, "/api/settings", "", "Principal", "nobody"))
			return sink.all()
		}, []string{"ERROR", "row=settings.save", "error_type=*errors.errorString"}},
		"a store's failed lookup": {func(t *testing.T) []string {
			kf := newKeyed(t, httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), holder: secret}}, nil)
			kf.quickJob(testKey("l"))
			return kf.log.all()
		}, []string{"ERROR", "row=jobs.quick", "error_type=*errors.errorString"}},
		"a store's failed Confirm": {func(t *testing.T) []string {
			kf := newKeyed(t, httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), confirm: secret}}, nil)
			kf.quickJob(testKey("c"))
			return kf.log.all()
		}, []string{"ERROR", "row=jobs.quick", "error_type=*errors.errorString"}},
		"a store's failed Load of a held key": {func(t *testing.T) []string {
			s := &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}
			kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
			kf.quickJob(testKey("h"))
			s.load = secret
			kf.quickJob(testKey("h"))
			return kf.log.all()
		}, []string{"ERROR", "held key", "error_type=*errors.errorString"}},
		"a store's failed sweep": {func(t *testing.T) []string {
			kf := newKeyed(t, httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), sweep: secret}}, nil)
			return kf.log.all()
		}, []string{"ERROR", "could not sweep", "error_type=*errors.errorString"}},
		"a detail that does not encode": {func(t *testing.T) []string {
			c := newCatalog(t, map[errcode.Code]httpwire.Spec{
				"arr_leaky": {Status: http.StatusConflict, Remediation: "Retry.", Detail: reflect.TypeFor[leakyDetail]()},
			})
			sink := &logSink{}
			prev := slog.Default()
			slog.SetDefault(slog.New(sink))
			t.Cleanup(func() { slog.SetDefault(prev) })
			c.WriteError(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), &httpwire.Error{Code: "arr_leaky", Message: "x", Detail: leakyDetail{}})
			return sink.all()
		}, []string{"ERROR", "code=arr_leaky", "*json.MarshalerError"}},
		"a body that does not decode": {func(t *testing.T) []string {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":98765432109876543210987}`, testKey("d"))
			return kf.log.all()
		}, []string{"DEBUG", "row=jobs.quick", "error_type=*json.UnmarshalTypeError"}},
	} {
		t.Run(name, func(t *testing.T) {
			lines := tc.run(t)
			for _, l := range lines {
				if strings.Contains(l, "hunter2") || strings.Contains(l, "98765432109876543210987") {
					t.Errorf("a log line holds the error's text: %q", l)
				}
			}
			found := false
			for _, l := range lines {
				if strings.HasPrefix(l, tc.want[0]+" ") && containsAll(l, tc.want[1:]) {
					found = true
				}
			}
			if !found {
				t.Errorf("no line holding %v: %q", tc.want, lines)
			}
		})
	}
}

// panicLines serves target on a row whose handler panics with v, and
// answers the log lines and, last, the response body.
func panicLines(t *testing.T, row, method, target string, v any) []string {
	t.Helper()
	c := newCase(t)
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds[row] = panicking(row, v)
	rec := serve(c.mustBuild(t), method, target, "")
	return append(sink.all(), "response "+rec.Body.String())
}

// catalogLines writes e through c, logging to a fresh sink, and answers
// the log lines and, last, the response body.
func catalogLines(t *testing.T, c *httpwire.Catalog, e *httpwire.Error) []string {
	t.Helper()
	sink := &logSink{}
	prev := slog.Default()
	slog.SetDefault(slog.New(sink))
	t.Cleanup(func() { slog.SetDefault(prev) })
	rec := httptest.NewRecorder()
	c.WriteError(rec, httptest.NewRequest(http.MethodGet, "/", nil), e)
	return append(sink.all(), "response "+rec.Body.String())
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
