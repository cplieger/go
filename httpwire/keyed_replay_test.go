package httpwire_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpwire"
)

// keptFields is every KeptAnswer field; the header fields among them are
// the allow-list a replay writes back.
var keptFields = map[string]bool{
	"Expires": false, "ContentType": true, "ETag": true, "Location": true, "Code": false, "RunID": false,
	"Body": false, "RetryAfter": true, "Status": false, "Fingerprint": false, "Credential": false,
}

// One case per clause of the security standard's rule 3.15 (access
// docs/app-security-standard.md): a kept answer replays only to a retry
// that passes admission, from the same credential and fingerprint; it
// keeps allow-listed headers only; a ShownOnce row keeps nothing; and an
// in-flight duplicate never runs twice.
func TestKeyedReplayRule(t *testing.T) {
	refused := func(t *testing.T, kf *keyedFixture, rec *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if rec.Code != status || string(codeOf(t, rec)) != code || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("the resend answered %d %s after %d runs, want %d %s and the first run only", rec.Code, rec.Body, kf.runsOf("jobs.quick"), status, code)
		}
	}
	for name, check := range map[string]func(*testing.T){
		"a replay only after the guard, the row's class and the expected account": func(t *testing.T) {
			for name, tc := range map[string]struct {
				header []string
				status int
				code   string
			}{
				"the guard refuses":        {[]string{"Refuse", "yes"}, http.StatusUnauthorized, "auth_required"},
				"a key on a Session row":   {[]string{"Scheme", "key"}, http.StatusInternalServerError, "internal_not_run"},
				"another expected account": {[]string{"Account-Expect", `"other"`}, http.StatusConflict, "account_mismatch"},
			} {
				t.Run(name, func(t *testing.T) {
					kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
					kf.quickJob(testKey("a"))
					refused(t, kf, kf.quickJob(testKey("a"), tc.header...), tc.status, tc.code)
				})
			}
		},
		"a session and a key of one user share no replay": func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			kf.quickJob(testKey("b"), asCredential("session:7")...)
			refused(t, kf, kf.quickJob(testKey("b"), asCredential("key:7")...), http.StatusConflict, "idempotency_credential_changed")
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
