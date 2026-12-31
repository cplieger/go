package httpwire_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// keptFields is every KeptAnswer field, each header field naming the
// header it holds: the allow-list a replay writes back.
var keptFields = map[string]string{
	"Expires": "", "ContentType": "Content-Type", "ETag": "ETag", "Location": "Location", "Code": "", "RunID": "",
	"Body": "", "RetryAfter": "Retry-After", "Status": "", "Fingerprint": "", "Credential": "",
}

// binderHeaders are the headers the binder writes on every answer, a
// replay's included, beside what the answer kept.
var binderHeaders = []string{"Account-Hint", "Cache-Control", "Content-Length", "Wire-Version", "X-Content-Type-Options", "X-Request-Id"}

// scopedQuick makes jobs.quick a Scoped row under the scope "jobs" that
// keyScheme's bearer token admits, for a session or a key.
func scopedQuick(tb *httpwire.Table) {
	tb.Schemes = append(tb.Schemes, keyScheme)
	row(tb, "jobs.quick").Access = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"key"}, Scope: "jobs"}
}

// A key that was used before an update that changed the form of a record runs
// nothing a second time, and the answer does not claim to know how it went.
func TestAKeyOutlivesTheFormOfItsRecord(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	if rec := kf.quickJob(testKey("a")); rec.Code != http.StatusOK {
		t.Fatalf("the first run: %d %s", rec.Code, rec.Body)
	}
	defer func(was []string) { *httpwire.Revisions = was }(*httpwire.Revisions)
	*httpwire.Revisions = append([]string{"made-up-3"}, *httpwire.Revisions...)
	if rec := kf.quickJob(testKey("a")); rec.Code != http.StatusBadGateway || codeOf(t, rec) != httpwire.CodeOutcomeUnknown || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("the key after the update: %d %s after %d runs, want outcome_unknown and no second run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
	}
	for range 2 {
		if rec := kf.quickJob(testKey("b")); rec.Code != http.StatusOK || kf.runsOf("jobs.quick") != 2 {
			t.Errorf("a new key and its resend: %d %s after %d runs, want one run more", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
		}
	}
}

// One case per clause of the security standard's rule 3.15 (access
// docs/app-security-standard.md): a kept answer replays only to a retry
// that passes admission, from the same kind of credential, credential and
// fingerprint; it keeps allow-listed headers only; a ShownOnce row keeps
// nothing; and an in-flight duplicate never runs twice.
func TestKeyedReplayRule(t *testing.T) {
	refused := func(t *testing.T, kf *keyedFixture, rec *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if rec.Code != status || string(codeOf(t, rec)) != code || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("the resend answered %d %s after %d runs, want %d %s and the first run only", rec.Code, rec.Body, kf.runsOf("jobs.quick"), status, code)
		}
	}
	for name, check := range map[string]func(*testing.T){
		"a replay only after the guard, the row's class and scope, and the expected account": func(t *testing.T) {
			for name, tc := range map[string]struct {
				edit          func(*httpwire.Table)
				first, resend []string
				status        int
				code          string
			}{
				"the guard refuses":        {resend: []string{"Refuse", "yes"}, status: http.StatusUnauthorized, code: "auth_required"},
				"a key on a Session row":   {resend: []string{"Scheme", "key"}, status: http.StatusInternalServerError, code: "internal_not_run"},
				"a key without the scope":  {edit: scopedQuick, first: []string{"Scheme", "key"}, resend: []string{"Scheme", "key", "Without-Scope", "yes"}, status: http.StatusForbidden, code: "auth_forbidden"},
				"another expected account": {resend: []string{"Account-Expect", `"other"`}, status: http.StatusConflict, code: "account_mismatch"},
			} {
				t.Run(name, func(t *testing.T) {
					kf := newKeyed(t, httpwire.IdempotencyOptions{}, tc.edit)
					if rec := kf.quickJob(testKey("a"), tc.first...); rec.Code != http.StatusOK {
						t.Fatalf("the first run answered %d %s, want 200", rec.Code, rec.Body)
					}
					refused(t, kf, kf.quickJob(testKey("a"), tc.resend...), tc.status, tc.code)
				})
			}
		},
		"a session and a key share no replay": func(t *testing.T) {
			for name, tc := range map[string]struct {
				edit          func(*httpwire.Table)
				first, resend []string
			}{
				"one credential string": {
					edit:   scopedQuick,
					first:  []string{"Scheme", "key", "Kind", "session", "Credential", "u:7", "Account-Expect", fixtureExpect},
					resend: []string{"Scheme", "key", "Credential", "u:7"},
				},
				"two credential strings": {first: asCredential("session:7"), resend: asCredential("key:7")},
			} {
				t.Run(name, func(t *testing.T) {
					kf := newKeyed(t, httpwire.IdempotencyOptions{}, tc.edit)
					if rec := kf.quickJob(testKey("b"), tc.first...); rec.Code != http.StatusOK {
						t.Fatalf("the first run answered %d %s, want 200", rec.Code, rec.Body)
					}
					refused(t, kf, kf.quickJob(testKey("b"), tc.resend...), http.StatusConflict, "idempotency_credential_changed")
				})
			}
		},
		"another fingerprint under the key is refused": func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			kf.quickJob(testKey("c"))
			rec := kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"b","size":1}`, testKey("c"))
			refused(t, kf, rec, http.StatusUnprocessableEntity, "idempotency_key_reused")
		},
		"a kept answer holds allow-listed headers only": func(t *testing.T) {
			typ := reflect.TypeFor[httpwire.KeptAnswer]()
			for f := range typ.Fields() {
				if _, ok := keptFields[f.Name]; !ok || f.Type.Kind() == reflect.Map {
					t.Errorf("KeptAnswer.%s (%s) is outside the kept allow-list", f.Name, f.Type)
				}
			}
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			kf.location, kf.etag = "/api/users/ann", `"r1"`
			kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, keepRefusal(ctx, kf.commit, &httpwire.Error{Code: "queue_full", Message: "full", RetryAfter: 5 * time.Second})
			}
			replayed := map[string]bool{}
			for _, send := range []func() *httptest.ResponseRecorder{
				func() *httptest.ResponseRecorder {
					return kf.do(http.MethodPost, "/api/users/register", `{"name":"ann"}`, testKey("d"))
				},
				func() *httptest.ResponseRecorder { return kf.quickJob(testKey("e")) },
			} {
				send()
				for h := range send().Header() {
					replayed[h] = true
				}
			}
			for _, h := range binderHeaders {
				delete(replayed, http.CanonicalHeaderKey(h))
			}
			want := map[string]bool{}
			for _, h := range keptFields {
				if h != "" {
					want[http.CanonicalHeaderKey(h)] = true
				}
			}
			if !maps.Equal(replayed, want) {
				t.Errorf("the replays wrote back %v beside the binder's own headers, want the allow-list %v", slices.Sorted(maps.Keys(replayed)), slices.Sorted(maps.Keys(want)))
			}
			if n, m := kf.runsOf("users.register"), kf.runsOf("jobs.quick"); n != 1 || m != 1 {
				t.Errorf("users.register ran %d times and jobs.quick %d, want each once", n, m)
			}
		},
		"a ShownOnce row is never Keyed": func(t *testing.T) {
			tb := fixtureTable(t)
			row(tb, "jobs.start").ShownOnce = true
			if _, err := httpwire.Derive(described(tb), guardCodes); err == nil || !strings.Contains(err.Error(), `row "jobs.start"`) || !strings.Contains(err.Error(), "ShownOnce") {
				t.Errorf("Derive = %v, want a refusal naming the row and ShownOnce", err)
			}
		},
		"an in-flight duplicate answers idempotency_in_flight and never runs": func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
				release := make(chan struct{})
				kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
					<-release
					return jobAnswer{ID: "one"}, nil
				}
				var wg sync.WaitGroup
				var rec *httptest.ResponseRecorder
				wg.Go(func() { kf.quickJob(testKey("f")) })
				time.Sleep(time.Second)
				wg.Go(func() { rec = kf.quickJob(testKey("f")) })
				time.Sleep(time.Second)
				close(release)
				wg.Wait()
				refused(t, kf, rec, http.StatusConflict, "idempotency_in_flight")
			})
		},
	} {
		t.Run(name, check)
	}
}

// Every code a handler's refusal keeps is NoEffect and not PreLookup, and
// a Keyed row's handler answering one keeps it: a resend under the key
// replays it without a second run, never 502 outcome_unknown.
func TestAKeyedHandlersOwnCheckIsKept(t *testing.T) {
	c := newCatalog(t)
	for _, code := range httpwire.HandlerLibraryCodes {
		if spec, _ := c.Lookup(code); !spec.NoEffect || c.PreLookup(code) {
			t.Errorf("%q is kept from a handler, but NoEffect %v PreLookup %v", code, spec.NoEffect, c.PreLookup(code))
		}
	}
	declare := func(tb *httpwire.Table) {
		row(tb, "jobs.quick").Codes = append(row(tb, "jobs.quick").Codes, httpwire.CodeBadQuery, httpwire.CodeBadHeader)
	}
	for _, code := range []errcode.Code{httpwire.CodeNotFound, httpwire.CodeInvalidBody, httpwire.CodeBadQuery, httpwire.CodeBadHeader} {
		t.Run(string(code), func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, declare)
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, &httpwire.Error{Code: code, Message: "the handler's own check"}
			}
			for range 2 {
				if rec := kf.quickJob(testKey("own")); codeOf(t, rec) != code {
					t.Errorf("answered %d %s, want %s", rec.Code, rec.Body, code)
				}
			}
			if n := kf.runsOf("jobs.quick"); n != 1 {
				t.Errorf("the handler ran %d times over two sends, want once", n)
			}
		})
	}
}
