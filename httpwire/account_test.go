package httpwire_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// The expected-account check (replay-record "No effect", "The
// expected-account check"; client contract "The expected account"): after
// the Guard and before the key rate, the hold, the wire check and any
// claim, a present Account-Expect is compared with the principal's hint,
// and a session principal's write must send one.
func TestTheExpectedAccountCheck(t *testing.T) {
	other := `"b3RoZXJvdGhlcm90aGVyb3"`
	for name, c := range map[string]struct {
		row      string
		header   []string
		mismatch bool
		hint     string // the Account-Hint a mismatch carries
	}{
		"a session's write without one":            {"settings.save", []string{hNoExp, "1"}, true, driveHint},
		"a session's Keyed write without one":      {"jobs.start", []string{hNoExp, "1"}, true, driveHint},
		"a session's read without one":             {"jobs.list", []string{hNoExp, "1"}, false, ""},
		"a session's write naming its hint":        {"settings.save", nil, false, ""},
		"a session's write naming another":         {"settings.save", []string{"Account-Expect", other}, true, driveHint},
		"a session's read naming another":          {"jobs.list", []string{"Account-Expect", other}, true, driveHint},
		"a session's read naming signed out":       {"jobs.list", []string{"Account-Expect", `""`}, true, driveHint},
		"an unquoted value":                        {"jobs.list", []string{"Account-Expect", driveHint}, true, driveHint},
		"two field lines":                          {"jobs.list", []string{"Account-Expect", `"` + driveHint + `"`, "Account-Expect", `"` + driveHint + `"`}, true, driveHint},
		"a sessionless write without one":          {"settings.save", []string{hHint, "anon", hNoExp, "1"}, false, ""},
		"a sessionless write naming signed out":    {"settings.save", []string{hHint, "anon", "Account-Expect", `""`}, false, ""},
		"a sessionless write naming an account":    {"settings.save", []string{hHint, "anon", "Account-Expect", other}, true, ""},
		"before the wire check":                    {"settings.save", []string{"Account-Expect", other, "Wire-Version", "other"}, true, driveHint},
		"before the hold":                          {"events.wait", []string{"Account-Expect", other, hHold, "held_limit"}, true, driveHint},
		"before the key rate and the Keyed binder": {"jobs.start", []string{"Account-Expect", other, hKey, "k1", "Idempotency-Key", "bad"}, true, driveHint},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDrive(t)
			tg := driveTargets[c.row]
			rec := answer(f, request(tg.method, tg.path, tg.body, append(append([]string{}, tg.header...), c.header...)...))
			if !c.mismatch {
				if rec.Code >= 400 {
					t.Fatalf("answered %d %s, want the row's answer", rec.Code, rec.Body)
				}
				return
			}
			if rec.Code != http.StatusConflict || codeOf(t, rec) != "account_mismatch" {
				t.Fatalf("answered %d %s, want 409 account_mismatch", rec.Code, rec.Body)
			}
			if got := rec.Header().Values("Account-Hint"); len(got) != 1 || got[0] != `"`+c.hint+`"` {
				t.Errorf("Account-Hint = %q, want %q", got, `"`+c.hint+`"`)
			}
			if lookups, loads := f.store.counts(); lookups+loads != 0 {
				t.Errorf("the store was read %d times, want none", lookups+loads)
			}
		})
	}
}

// A Guard answering a session with no hint is a library fault, answered
// internal_not_run ("The hint comes from the Guard").
func TestASessionWithNoHintIsInternalNotRun(t *testing.T) {
	f := newDrive(t)
	rec := answer(f, request(http.MethodGet, "/api/jobs", "", hHint, "empty"))
	if rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_not_run" {
		t.Errorf("answered %d %s, want 500 internal_not_run", rec.Code, rec.Body)
	}
}

// Account-Expect is the chain's to read, so no row declares it.
func TestDeriveRefusesAccountExpectAsADeclaredHeader(t *testing.T) {
	type expectHeaders struct {
		Expect sessionToken `header:"Account-Expect"`
	}
	tb := fixtureTable(t)
	row(tb, "jobs.list").Headers = reflect.TypeFor[expectHeaders]()
	_, err := httpwire.Derive(tb, guardCodes)
	if err == nil || !strings.Contains(err.Error(), `Headers field "Account-Expect" names a header httpwire or the platform owns`) {
		t.Errorf("Derive = %v, want a refusal naming Account-Expect as owned", err)
	}
}

// A hint is exactly 22 bytes of canonical base64url: one with a CR or LF
// inside, which strict decoding skips, is refused.
func TestAHintWithALineBreakIsRefused(t *testing.T) {
	for _, hint := range []string{newHint[:11] + "\n" + newHint[11:], newHint[:11] + "\r" + newHint[11:]} {
		c := newCase(t)
		c.opts["guard"] = httpwire.WithGuard(hintGuard{hint: hint})
		if rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/jobs", "")); codeOf(t, rec) != "internal_not_run" {
			t.Errorf("a guard answering hint %q gave %d %s, want internal_not_run", hint, rec.Code, rec.Body)
		}
	}
}
