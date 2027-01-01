package httpwire_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// incompleteError is lifecycle's setup error shape: a type whose facts the
// answer's detail carries.
type incompleteError struct{ Missing []string }

func (e *incompleteError) Error() string { return "setup incomplete: " + strings.Join(e.Missing, ",") }

type incompleteDetail struct {
	Missing []string `json:"missing"`
}

// untilError is callwire's refusal shape: a pause with its end.
type untilError struct{ Until time.Time }

func (*untilError) Error() string { return "paused" }

// kindError wraps a sentinel whose code it keeps, with a fact of its own:
// sealed's RetireRefusalError shape, answered through the sentinel's entry.
type kindError struct {
	err  error
	Kind string
}

func (e *kindError) Error() string { return e.Kind + ": " + e.err.Error() }
func (e *kindError) Unwrap() error { return e.err }

var errNeedsAdmin = errors.New("needs an admin")

// ownerSpecs are the codes the owner tests answer, beside the fixture's.
func ownerSpecs() map[errcode.Code]httpwire.Spec {
	return map[errcode.Code]httpwire.Spec{
		"setup_incomplete": {Status: http.StatusConflict, Remediation: "Finish setup.", Detail: reflect.TypeFor[incompleteDetail]()},
		"call_paused":      {Status: http.StatusTooManyRequests, Remediation: "Wait.", RetryAfter: time.Second},
	}
}

// typedOwner is an owner named "setup" holding codes, with Types holding
// every Type entry's type and the through types, and Sentinels every Err
// entry's sentinel.
func typedOwner(codes []httpwire.OwnerCode, through ...reflect.Type) *httpwire.Owner {
	o := &httpwire.Owner{Name: "setup", Codes: codes, Sentinels: map[string]error{}, Types: map[string]reflect.Type{}, Through: map[string]string{}}
	for _, oc := range codes {
		if oc.Type != nil {
			o.Types[oc.Type.Elem().Name()] = oc.Type
		}
		if oc.Err != nil {
			o.Sentinels["Err"+strings.ReplaceAll(oc.Err.Error(), " ", "")] = oc.Err
		}
	}
	for _, t := range through {
		o.Types[t.Elem().Name()] = t
		o.Through[t.Elem().Name()] = "answered through the sentinel it wraps"
	}
	return o
}

// ownerAPI binds job.get to answer err, listing codes, with rowOwner on the
// row and tableOwner on the table when set.
func ownerAPI(t *testing.T, err error, codes []errcode.Code, rowOwner, tableOwner *httpwire.Owner) (*httpwire.API, *logSink) {
	t.Helper()
	c := newCase(t)
	c.tb.Catalog = fixtureCatalog(t, ownerSpecs())
	ep := row(c.tb, "job.get")
	ep.Codes = codes
	if rowOwner != nil {
		ep.Owners = append(ep.Owners, rowOwner)
	}
	if tableOwner != nil {
		c.tb.Owners = []*httpwire.Owner{tableOwner}
	}
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		return job{}, err
	})
	return c.mustBuild(t), sink
}

var (
	incompleteType = reflect.TypeFor[*incompleteError]()
	untilType      = reflect.TypeFor[*untilError]()
	kindType       = reflect.TypeFor[*kindError]()
)

// An OwnerCode matches a sentinel with errors.Is or a type with errors.As
// and answers its Answer's Error, built from the matched error and the
// time: another code or a nil
// Answer result answers internal_error, logged with the row, the owner and
// the entry's code, and a detail of another type than the code's answers
// internal_error, logged with the code; a nil Answer on a Type entry answers the bare code, never
// the type's own text.
func TestOwnerCodeType(t *testing.T) {
	until := time.Now().Add(30 * time.Second)
	for name, tc := range map[string]struct {
		owner      *httpwire.Owner
		err        error
		status     int
		code       errcode.Code
		detail     string
		retryAfter string
		log        []string
	}{
		"a type whose Answer builds its detail": {
			owner: typedOwner([]httpwire.OwnerCode{{Type: incompleteType, Code: "setup_incomplete", Answer: func(err error, _ time.Time) *httpwire.Error {
				return &httpwire.Error{Code: "setup_incomplete", Detail: incompleteDetail{Missing: err.(*incompleteError).Missing}}
			}}}),
			err: fmt.Errorf("boot: %w", &incompleteError{Missing: []string{"admin"}}), status: http.StatusConflict, code: "setup_incomplete", detail: `{"missing":["admin"]}`,
		},
		"an Answer returning another code": {
			owner: typedOwner([]httpwire.OwnerCode{{Type: incompleteType, Code: "setup_incomplete", Answer: func(error, time.Time) *httpwire.Error {
				return &httpwire.Error{Code: "job_missing"}
			}}}),
			err: &incompleteError{}, status: http.StatusInternalServerError, code: "internal_error",
			log: []string{"ERROR", "httpwire.owner.code_changed", "row=job.get", "owner=setup", "code=setup_incomplete"},
		},
		"an Answer with another detail type": {
			owner: typedOwner([]httpwire.OwnerCode{{Type: incompleteType, Code: "setup_incomplete", Answer: func(error, time.Time) *httpwire.Error {
				return &httpwire.Error{Code: "setup_incomplete", Detail: otherDetail{Queue: "q"}}
			}}}),
			err: &incompleteError{}, status: http.StatusInternalServerError, code: "internal_error",
			log: []string{"ERROR", "httpwire.refusal.detail_invalid", "code=setup_incomplete"},
		},
		"an Answer returning nil": {
			owner: typedOwner([]httpwire.OwnerCode{{Type: incompleteType, Code: "setup_incomplete", Answer: func(error, time.Time) *httpwire.Error { return nil }}}),
			err:   &incompleteError{}, status: http.StatusInternalServerError, code: "internal_error",
			log: []string{"ERROR", "httpwire.owner.answer_nil", "row=job.get", "owner=setup", "code=setup_incomplete"},
		},
		"an Answer turning an Until fact into a retry delay": {
			owner: typedOwner([]httpwire.OwnerCode{{Type: untilType, Code: "call_paused", Answer: func(err error, now time.Time) *httpwire.Error {
				return &httpwire.Error{Code: "call_paused", RetryAfter: err.(*untilError).Until.Sub(now)}
			}}}),
			err: &untilError{Until: until}, status: http.StatusTooManyRequests, code: "call_paused", retryAfter: "30",
		},
		"a Type entry with no Answer answers the bare code": {
			owner: typedOwner([]httpwire.OwnerCode{{Type: incompleteType, Code: "setup_incomplete"}}),
			err:   &incompleteError{Missing: []string{"/var/lib/app"}}, status: http.StatusConflict, code: "setup_incomplete",
		},
		"an Err entry's Answer reads a through type's facts": {
			owner: typedOwner([]httpwire.OwnerCode{{Err: errNeedsAdmin, Code: "setup_incomplete", Answer: func(err error, _ time.Time) *httpwire.Error {
				k, _ := errors.AsType[*kindError](err)
				return &httpwire.Error{Code: "setup_incomplete", Detail: incompleteDetail{Missing: []string{k.Kind}}}
			}}}, kindType),
			err: &kindError{err: errNeedsAdmin, Kind: "owner"}, status: http.StatusConflict, code: "setup_incomplete", detail: `{"missing":["owner"]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			api, sink := ownerAPI(t, tc.err, nil, tc.owner, nil)
			rec := serve(api, http.MethodGet, "/api/jobs/abc", "")
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || string(env.Detail) != tc.detail {
				t.Errorf("answer = %d %s detail %s, want %d %s detail %s", rec.Code, env.Code, env.Detail, tc.status, tc.code, tc.detail)
			}
			if got := rec.Header().Get("Retry-After"); got != tc.retryAfter {
				t.Errorf("Retry-After %q, want %q", got, tc.retryAfter)
			}
			if strings.Contains(rec.Body.String(), "/var/lib") || strings.Contains(rec.Body.String(), "setup incomplete") {
				t.Errorf("the type's own text reached the wire: %q", rec.Body.String())
			}
			if tc.log != nil && !sink.has(tc.log[0], tc.log[1:]...) {
				t.Errorf("no line holding %v: %v", tc.log, sink.all())
			}
		})
	}
}

// A table-level owner is tried on every row after the row's own owners, and
// answers only a code already in that row's union: outside it the error answers internal_error, logged with its type
// and the code it matched.
func TestTableOwners(t *testing.T) {
	setup := func(code errcode.Code) *httpwire.Owner {
		return typedOwner([]httpwire.OwnerCode{{Type: incompleteType, Code: code, Answer: func(err error, _ time.Time) *httpwire.Error {
			return &httpwire.Error{Code: code, Detail: incompleteDetail{Missing: err.(*incompleteError).Missing}}
		}}})
	}
	rowOwn := typedOwner([]httpwire.OwnerCode{{Type: incompleteType, Code: "job_running"}})
	rowOwn.Name = "row"
	for name, tc := range map[string]struct {
		codes    []errcode.Code
		rowOwner *httpwire.Owner
		status   int
		code     errcode.Code
		detail   string
		log      []string
	}{
		"its code in the row's union answers with its detail": {
			codes: []errcode.Code{"setup_incomplete"}, status: http.StatusConflict, code: "setup_incomplete", detail: `{"missing":["admin"]}`,
		},
		"its code outside the row's union answers internal_error": {
			status: http.StatusInternalServerError, code: "internal_error",
			log: []string{"ERROR", "row=job.get", "error_type=*httpwire_test.incompleteError", "table_code=setup_incomplete"},
		},
		"the row's own owner wins": {
			codes: []errcode.Code{"setup_incomplete"}, rowOwner: rowOwn, status: http.StatusConflict, code: "job_running",
		},
	} {
		t.Run(name, func(t *testing.T) {
			api, sink := ownerAPI(t, &incompleteError{Missing: []string{"admin"}}, tc.codes, tc.rowOwner, setup("setup_incomplete"))
			rec := serve(api, http.MethodGet, "/api/jobs/abc", "")
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || string(env.Detail) != tc.detail {
				t.Errorf("answer = %d %s detail %s, want %d %s detail %s", rec.Code, env.Code, env.Detail, tc.status, tc.code, tc.detail)
			}
			if tc.log != nil && !sink.has(tc.log[0], tc.log[1:]...) {
				t.Errorf("no line holding %v: %v", tc.log, sink.all())
			}
		})
	}
}

// A person reads the sentence and not which package has it. What the handler wraps around it
// stays inside.
func TestAnOwnersAnswerBeginsWithItsSentence(t *testing.T) {
	for text, want := range map[string]string{
		"notes: there is no such note": "there is no such note",
		"there is no such note":        "there is no such note",
		"Paused: wait a moment":        "Paused: wait a moment",
		"the disk: it is full":         "the disk: it is full",
	} {
		sentinel := errors.New(text)
		own := typedOwner([]httpwire.OwnerCode{{Err: sentinel, Code: "job_running"}})
		api, _ := ownerAPI(t, fmt.Errorf("open /data/notes.db: %w", sentinel), nil, own, nil)
		if env := envelopeOf(t, serve(api, http.MethodGet, "/api/jobs/abc", "")); env.Code != "job_running" || env.Message != want {
			t.Errorf("%q is answered as %s %q, want %q", text, env.Code, env.Message, want)
		}
	}
}

// throttleGuard is the fixture guard also refusing with app_counting, a
// throttle that counts the request, on every row but Public.
type throttleGuard struct{ fixtureGuard }

func (throttleGuard) Codes(a httpwire.Access) []errcode.Code {
	if a.Class == httpwire.Public {
		return nil
	}
	return append(guardCodes(a), "app_counting")
}

// An unkeyed write's handler answers a PreLookup code its row's owner maps
// as the catalog writes it, its default wait included. A row that holds
// the code only through its guard answers internal_error, logged, once its
// handler returns it.
func TestAnOwnerMapsAGuardCodeOnAWrite(t *testing.T) {
	errThrottled := errors.New("throttled")
	for name, tc := range map[string]struct {
		code   errcode.Code
		retry  string
		status int
		ms     int64
		mapped bool
	}{
		"mapped by the row's owner":   {"app_counting", "2", http.StatusTooManyRequests, 2000, true},
		"held only through the guard": {"internal_error", "", http.StatusInternalServerError, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"app_counting": {Status: http.StatusTooManyRequests, Remediation: "Wait.", PreLookup: true, RetryAfter: 2 * time.Second}})
			c.opts["guard"] = httpwire.WithGuard(throttleGuard{})
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			var returned error = &httpwire.Error{Code: "app_counting", Message: "slow down"}
			if tc.mapped {
				row(c.tb, "settings.save").Owners = []*httpwire.Owner{{
					Name:      "throttle",
					Codes:     []httpwire.OwnerCode{{Err: errThrottled, Code: "app_counting"}},
					Sentinels: map[string]error{"ErrThrottled": errThrottled},
				}}
				returned = errThrottled
			}
			c.binds["settings.save"] = httpwire.Bind("settings.save", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
				return httpwire.None{}, returned
			})
			rec := answer(c.mustBuild(t), request(http.MethodPut, "/api/settings", `{"name":"x"}`, "If-Match", fixtureIfMatch))
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || rec.Header().Get("Retry-After") != tc.retry || env.RetryAfterMS != tc.ms {
				t.Errorf("answered %d %s, Retry-After %q, retry_after_ms %d; want %d %s, %q, %d", rec.Code, env.Code, rec.Header().Get("Retry-After"), env.RetryAfterMS, tc.status, tc.code, tc.retry, tc.ms)
			}
			if logged := sink.has("ERROR", "httpwire.handler.code_reserved"); logged == tc.mapped {
				t.Errorf("the post-entry line logged = %v, want %v: %v", logged, !tc.mapped, sink.all())
			}
		})
	}
}
