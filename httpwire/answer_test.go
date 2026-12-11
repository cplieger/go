package httpwire_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

func TestJSONRowAnswersItsPrimaryStatus(t *testing.T) {
	api := newCase(t).mustBuild(t)
	for name, tc := range map[string]struct {
		method, path, body string
		header             []string
		status             int
		want               string
	}{
		"a 200 read":                  {http.MethodGet, "/api/jobs", "", nil, http.StatusOK, "[{\"id\":\"a\"}]\n"},
		"a declared 202":              {http.MethodPost, "/api/jobs", `{"kind":"x"}`, []string{"Idempotency-Key", testKey("k"), "Wire-Version", httpwire.WireVersion(apiDoc(t))}, http.StatusAccepted, "{\"id\":\"new\"}\n"},
		"a row with no Response, 204": {http.MethodPatch, "/api/settings", `{"name":"x"}`, []string{"If-Match", fixtureIfMatch}, http.StatusNoContent, ""},
	} {
		t.Run(name, func(t *testing.T) {
			rec := answer(api, request(tc.method, tc.path, tc.body, tc.header...))
			if rec.Code != tc.status || rec.Body.String() != tc.want {
				t.Errorf("answer = %d %q, want %d %q", rec.Code, rec.Body.String(), tc.status, tc.want)
			}
			if tc.want != "" && rec.Header().Get("Content-Type") != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", rec.Header().Get("Content-Type"))
			}
		})
	}
}

// statusAPI binds events.wait (200 with a nudge, or 204) to answer s.
func statusAPI(t *testing.T, s httpwire.Status[nudge]) (*httpwire.API, *logSink) {
	t.Helper()
	c := newCase(t)
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
		return s, nil
	})
	return c.mustBuild(t), sink
}

func TestStatusAnswersADeclaredStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		answer httpwire.Status[nudge]
		status int
		want   string
	}{
		"the primary with its body":    {httpwire.Answer(http.StatusOK, nudge{At: 7}), http.StatusOK, "{\"at\":7}\n"},
		"a zero Code is the primary":   {httpwire.Status[nudge]{Body: nudge{At: 8}}, http.StatusOK, "{\"at\":8}\n"},
		"a bodiless extra writes none": {httpwire.Answer(http.StatusNoContent, nudge{At: 9}), http.StatusNoContent, ""},
	} {
		t.Run(name, func(t *testing.T) {
			api, sink := statusAPI(t, tc.answer)
			rec := serve(api, http.MethodGet, "/api/events/wait", "")
			if rec.Code != tc.status || rec.Body.String() != tc.want {
				t.Errorf("answer = %d %q, want %d %q", rec.Code, rec.Body.String(), tc.status, tc.want)
			}
			if lines := sink.all(); len(lines) != 0 {
				t.Errorf("a declared status logged %v", lines)
			}
		})
	}
}

func TestUndeclaredSuccessStatusIsInternalError(t *testing.T) {
	for _, code := range []int{http.StatusCreated, http.StatusAccepted, http.StatusNotFound, 99} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			api, sink := statusAPI(t, httpwire.Answer(code, nudge{At: 7}))
			rec := serve(api, http.MethodGet, "/api/events/wait", "")
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", rec.Code)
			}
			if env := envelopeOf(t, rec); env.Code != "internal_error" || env.Message != "internal error" {
				t.Errorf("envelope = %+v, want internal_error", env)
			}
			if strings.Contains(rec.Body.String(), `"at"`) {
				t.Errorf("the body reached the wire: %q", rec.Body.String())
			}
			if !sink.has("ERROR", "row=events.wait", fmt.Sprintf("status=%d", code)) {
				t.Errorf("no ERROR line naming the row and the status: %v", sink.all())
			}
		})
	}
}

// A row declaring one status may answer Status[T] to send Location and
// ETag (RFC 9110 section 15.3.2): neither header is tied to Successes.
func TestASingleStatusRowSendsLocation(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		answer httpwire.Status[job]
	}{
		"a 201 with its body":   {http.StatusCreated, httpwire.Status[job]{Body: job{ID: "new"}, Location: "/api/jobs/new", ETag: `"r1"`}},
		"a 201 naming its code": {http.StatusCreated, httpwire.Status[job]{Code: http.StatusCreated, Body: job{ID: "new"}, Location: "/api/jobs/new"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			ep := row(c.tb, "jobs.start")
			ep.Keyed, ep.Window, ep.Result = false, 0, ""
			ep.Status = tc.status
			c.binds["jobs.start"] = httpwire.Bind("jobs.start", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.Status[job], error) {
				return tc.answer, nil
			})
			rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Wire-Version", httpwire.WireVersion(apiDoc(t))))
			if rec.Code != tc.status || rec.Header().Get("Location") != tc.answer.Location || rec.Header().Get("ETag") != tc.answer.ETag {
				t.Errorf("answered %d Location %q ETag %q, want %d with the answer's", rec.Code, rec.Header().Get("Location"), rec.Header().Get("ETag"), tc.status)
			}
		})
	}
}

func TestASingleBodilessStatusRowSendsLocation(t *testing.T) {
	c := newCase(t)
	ep := row(c.tb, "jobs.start")
	ep.Keyed, ep.Window, ep.Result, ep.Response = false, 0, "", nil
	c.binds["jobs.start"] = httpwire.Bind("jobs.start", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.Status[httpwire.None], error) {
		return httpwire.Status[httpwire.None]{Location: "/api/jobs/new", ETag: `"r1"`}, nil
	})
	rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Wire-Version", httpwire.WireVersion(apiDoc(t))))
	if rec.Code != http.StatusAccepted || rec.Header().Get("Location") != "/api/jobs/new" || rec.Header().Get("ETag") != `"r1"` {
		t.Errorf("answered %d Location %q ETag %q, want 202 with both", rec.Code, rec.Header().Get("Location"), rec.Header().Get("ETag"))
	}
}

// On an unkeyed row a JSON answer's
// Location (RFC 9110 section 10.2.2, a path on this origin) and ETag
// (section 8.8.3) go out on any declared status, and a value breaking
// either rule answers internal_error with neither header.
func TestStatusCarriesLocationAndETag(t *testing.T) {
	const loc, tag = "/api/jobs/new", `"r7"`
	for name, tc := range map[string]struct {
		answer         httpwire.Status[job]
		status         int
		location, etag string
		refused        bool
	}{
		"a 201 sends both (section 15.3.2)":            {answer: httpwire.Status[job]{Code: http.StatusCreated, Body: job{ID: "new"}, Location: loc, ETag: tag}, status: http.StatusCreated, location: loc, etag: tag},
		"a 200 sends its Location":                     {answer: httpwire.Status[job]{Code: http.StatusOK, Body: job{ID: "new"}, Location: loc}, status: http.StatusOK, location: loc},
		"a bodiless status sends them too":             {answer: httpwire.Status[job]{Code: http.StatusNoContent, Location: loc, ETag: tag}, status: http.StatusNoContent, location: loc, etag: tag},
		"a weak ETag is an entity-tag":                 {answer: httpwire.Status[job]{Code: http.StatusCreated, ETag: `W/"r7"`}, status: http.StatusCreated, etag: `W/"r7"`},
		"a network-path reference is another origin":   {answer: httpwire.Status[job]{Code: http.StatusCreated, Location: "//evil.example"}, refused: true},
		"a tab is removed before the check":            {answer: httpwire.Status[job]{Code: http.StatusCreated, Location: "/\t/evil.example"}, refused: true},
		"a backslash reads as a slash":                 {answer: httpwire.Status[job]{Code: http.StatusCreated, Location: `/\evil.example`}, refused: true},
		"an absolute URL is not a path":                {answer: httpwire.Status[job]{Code: http.StatusCreated, Location: "https://evil.example/jobs"}, refused: true},
		"a relative path is not path-absolute":         {answer: httpwire.Status[job]{Code: http.StatusCreated, Location: "jobs/new"}, refused: true},
		"a line break is no field value (section 5.5)": {answer: httpwire.Status[job]{Code: http.StatusCreated, Location: "/jobs\r\nSet-Cookie: a=b"}, refused: true},
		"an unquoted ETag":                             {answer: httpwire.Status[job]{Code: http.StatusCreated, ETag: "r7"}, refused: true},
		"an ETag byte outside etagc":                   {answer: httpwire.Status[job]{Code: http.StatusCreated, ETag: `"r 7"`}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			ep := row(c.tb, "jobs.start")
			ep.Keyed, ep.Window, ep.Result = false, 0, ""
			ep.Status = http.StatusCreated
			ep.Successes = []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[job]()}, {Status: http.StatusNoContent}}
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			c.binds["jobs.start"] = httpwire.Bind("jobs.start", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (httpwire.Status[job], error) {
				return tc.answer, nil
			})
			rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Wire-Version", httpwire.WireVersion(apiDoc(t))))
			if tc.refused {
				if rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_error" {
					t.Errorf("answer %d %q, want internal_error", rec.Code, rec.Body.String())
				}
				if !sink.has("ERROR", "row=jobs.start") {
					t.Errorf("no ERROR line naming the row: %v", sink.all())
				}
			} else if rec.Code != tc.status {
				t.Errorf("answer %d %q, want %d", rec.Code, rec.Body.String(), tc.status)
			}
			if got := rec.Header().Get("Location"); got != tc.location {
				t.Errorf("Location = %q, want %q", got, tc.location)
			}
			if got := rec.Header().Get("ETag"); got != tc.etag {
				t.Errorf("ETag = %q, want %q", got, tc.etag)
			}
		})
	}
}

var (
	errJobsDown = errors.New("jobs down")
	errUnmapped = errors.New("disk read /var/lib/app/secret.db failed")
)

// errorAPI binds jobs.get to answer err, with a second owner whose code is
// a 503.
func errorAPI(t *testing.T, err error) (*httpwire.API, *logSink) {
	t.Helper()
	c := newCase(t)
	c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"jobs_down": {Status: http.StatusServiceUnavailable, Remediation: "Retry later."}})
	down := &httpwire.Owner{
		Name:      "runner",
		Codes:     []httpwire.OwnerCode{{Err: errJobsDown, Code: "jobs_down"}},
		Sentinels: map[string]error{"ErrJobsDown": errJobsDown},
	}
	ep := row(c.tb, "jobs.get")
	ep.Owners = append(ep.Owners, down)
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		return job{ID: "x"}, err
	})
	return c.mustBuild(t), sink
}

func TestMapErrorAnswersHandlerErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		err     error
		status  int
		code    errcode.Code
		message string
	}{
		"an Error in the union":         {&httpwire.Error{Code: "job_missing", Message: "no job abc"}, http.StatusNotFound, "job_missing", "no job abc"},
		"a wrapped Error":               {fmt.Errorf("load: %w", &httpwire.Error{Code: "job_missing", Message: "gone"}), http.StatusNotFound, "job_missing", "gone"},
		"a sentinel, with its own text": {fmt.Errorf("read /var/lib/app/jobs/abc: %w", errJobMissing), http.StatusNotFound, "job_missing", "job missing"},
		"a second sentinel on one code": {errRunMissing, http.StatusNotFound, "job_missing", "run missing"},
		"a later owner's sentinel":      {fmt.Errorf("run: %w", errJobsDown), http.StatusServiceUnavailable, "jobs_down", "jobs down"},
		"two owners' sentinels at once": {errors.Join(errJobsDown, errJobMissing), http.StatusNotFound, "job_missing", "job missing"},
	} {
		t.Run(name, func(t *testing.T) {
			api, _ := errorAPI(t, tc.err)
			rec := serve(api, http.MethodGet, "/api/jobs/abc", "")
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || env.Message != tc.message {
				t.Errorf("answer = %d %s %q, want %d %s %q", rec.Code, env.Code, env.Message, tc.status, tc.code, tc.message)
			}
			if strings.Contains(rec.Body.String(), "/var/lib") {
				t.Errorf("the wrapped text reached the wire: %q", rec.Body.String())
			}
		})
	}
}

func TestMapErrorLogsA5xxOwnerCodeAtWarn(t *testing.T) {
	api, sink := errorAPI(t, errJobsDown)
	serve(api, http.MethodGet, "/api/jobs/abc", "")
	if !sink.has("WARN", "row=jobs.get", "code=jobs_down") {
		t.Errorf("no WARN line naming the row and the code: %v", sink.all())
	}
	api, sink = errorAPI(t, errJobMissing)
	serve(api, http.MethodGet, "/api/jobs/abc", "")
	if lines := sink.all(); len(lines) != 0 {
		t.Errorf("a 4xx owner code logged %v", lines)
	}
}

func TestMapErrorAnswersInternalErrorForAWiringBug(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want []string
	}{
		"an Error outside the union":    {&httpwire.Error{Code: "job_busy", Message: "busy"}, []string{"row=jobs.get", "code=job_busy"}},
		"an Error with an empty code":   {&httpwire.Error{Message: "what"}, []string{"row=jobs.get"}},
		"an error matching no owner":    {errUnmapped, []string{"row=jobs.get", "error_type=*errors.errorString"}},
		"a nil Error pointer":           {(*httpwire.Error)(nil), []string{"row=jobs.get"}},
		"an owner sentinel kept inside": {errLocked, []string{"row=jobs.get"}},
	} {
		t.Run(name, func(t *testing.T) {
			api, sink := errorAPI(t, tc.err)
			rec := serve(api, http.MethodGet, "/api/jobs/abc", "")
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusInternalServerError || env.Code != "internal_error" || env.Message != "internal error" {
				t.Errorf("answer = %d %s %q, want 500 internal_error", rec.Code, env.Code, env.Message)
			}
			if strings.Contains(rec.Body.String(), "secret.db") || strings.Contains(rec.Body.String(), "busy") {
				t.Errorf("the error's text reached the wire: %q", rec.Body.String())
			}
			if !sink.has("ERROR", tc.want...) {
				t.Errorf("no ERROR line holding %v: %v", tc.want, sink.all())
			}
		})
	}
}

func TestMapErrorLogsALeftClientAtDebug(t *testing.T) {
	api, sink := errorAPI(t, context.Canceled)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/jobs/abc", nil))
	if !sink.has("DEBUG", "row=jobs.get") {
		t.Errorf("no DEBUG line for a client that left: %v", sink.all())
	}
	if sink.has("ERROR") || sink.has("WARN") {
		t.Errorf("a client that left logged above DEBUG: %v", sink.all())
	}
}

func TestBinderLinesGoToTheDefaultLoggerWhenWritten(t *testing.T) {
	c := newCase(t)
	c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		return job{}, errUnmapped
	})
	api := c.mustBuild(t)
	sink := &logSink{}
	prev := slog.Default()
	slog.SetDefault(slog.New(sink))
	t.Cleanup(func() { slog.SetDefault(prev) })
	serve(api, http.MethodGet, "/api/jobs/abc", "")
	if !sink.has("ERROR", "row=jobs.get") {
		t.Errorf("a default logger set after New heard nothing: %v", sink.all())
	}
}

// wrappedStatus embeds a Status: it is a plain body, never a status pick.
type wrappedStatus struct {
	httpwire.Status[nudge]
}

func TestATypeEmbeddingStatusIsAPlainBody(t *testing.T) {
	c := newCase(t)
	row(c.tb, "jobs.get").Response = reflect.TypeFor[wrappedStatus]()
	c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (wrappedStatus, error) {
		return wrappedStatus{httpwire.Answer(http.StatusCreated, nudge{At: 3})}, nil
	})
	rec := serve(c.mustBuild(t), http.MethodGet, "/api/jobs/abc", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"Body\":{\"at\":3},\"Location\":\"\",\"ETag\":\"\",\"Code\":201}\n" {
		t.Errorf("answer = %d %q, want the primary 200 with the whole value", rec.Code, rec.Body.String())
	}
}

func TestHeldRowAnswers200And204(t *testing.T) {
	for name, tc := range map[string]struct {
		answer      httpwire.Status[nudge]
		status      int
		body, ctype string
	}{
		"a nudge at 200":           {httpwire.Answer(http.StatusOK, nudge{At: 7}), http.StatusOK, "{\"at\":7}\n", "application/json"},
		"the wait's end at 204":    {httpwire.Answer(http.StatusNoContent, nudge{}), http.StatusNoContent, "", ""},
		"a 204 drops a given body": {httpwire.Answer(http.StatusNoContent, nudge{At: 9}), http.StatusNoContent, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			held := 0
			c.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) {
				held++
				return nil, nil
			})
			c.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
				return tc.answer, nil
			})
			api := c.mustBuild(t)
			httpwiretest.Contract(t, api, []httpwiretest.Case{{Row: "events.wait", Request: httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/events/wait", nil)}})
			held = 0
			rec := serve(api, http.MethodGet, "/api/events/wait", "")
			if rec.Code != tc.status || rec.Body.String() != tc.body || rec.Header().Get("Content-Type") != tc.ctype {
				t.Errorf("answer %d %q %q, want %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String(), tc.status, tc.ctype, tc.body)
			}
			if held != 1 {
				t.Errorf("held %d times, want once", held)
			}
			if rec.Header().Get("Wire-Version") != httpwire.WireVersion(apiDoc(t)) || rec.Header().Get(httpserver.HeaderRequestID) == "" {
				t.Errorf("headers %v, want Wire-Version and X-Request-Id", rec.Header())
			}
		})
	}
}

// settingsError is settingstore's refusal shape: a domain error wrapping
// errcode's field list, so the domain names no wire type.
type settingsError struct{ fields errcode.FieldErrors }

func (*settingsError) Error() string   { return "settings refused" }
func (e *settingsError) Unwrap() error { return e.fields }

// An OwnerCode whose Type is errcode.FieldErrors, or whose matched value
// wraps one, answers its code with those fields when its Answer is nil
// (vote 10464 A; design note K10b-3 "OwnerCode with errcode.FieldErrors"),
// each worded by the writer.
func TestOwnerFieldErrors(t *testing.T) {
	theme := errcode.FieldErrors{{Path: "theme", Code: errcode.FieldEnum}}
	specs := map[errcode.Code]httpwire.Spec{"settings_invalid": {Status: http.StatusBadRequest, Remediation: "Fix the settings."}}
	for name, typ := range map[string]reflect.Type{
		"errcode.FieldErrors itself": reflect.TypeFor[errcode.FieldErrors](),
		"a type wrapping it":         reflect.TypeFor[*settingsError](),
	} {
		t.Run(name, func(t *testing.T) {
			o := &httpwire.Owner{Name: "settings", Codes: []httpwire.OwnerCode{{Type: typ, Code: "settings_invalid"}}}
			c := newCase(t)
			c.tb.Catalog = fixtureCatalog(t, specs)
			ep := row(c.tb, "jobs.get")
			ep.Codes = append(ep.Codes, "settings_invalid")
			ep.Owners = append(ep.Owners, o)
			c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
				return job{}, fmt.Errorf("save: %w", &settingsError{fields: theme})
			})
			rec := serve(c.mustBuild(t), http.MethodGet, "/api/jobs/abc", "")
			env := envelopeOf(t, rec)
			want := []httpwire.EnvelopeField{{Path: "theme", Code: "enum", Message: "The value is not one of the field's allowed values."}}
			if rec.Code != http.StatusBadRequest || env.Code != "settings_invalid" || !slices.EqualFunc(env.Fields, want, fieldEqual) {
				t.Errorf("answer %d %s %+v, want 400 settings_invalid %+v", rec.Code, env.Code, env.Fields, want)
			}
		})
	}
}
