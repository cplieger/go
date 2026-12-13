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
	public := func(tb *httpwire.Table) {
		ep := row(tb, "settings.save")
		ep.Access, ep.PersonActions = httpwire.Access{Class: httpwire.Public}, nil
	}
	for name, c := range map[string]struct {
		edit     func(*httpwire.Table)
		row      string
		header   []string
		mismatch bool
		hint     string // the Account-Hint a mismatch carries
	}{
		"a session's write without one":            {nil, "settings.save", []string{hNoExp, "1"}, true, driveHint},
		"a session's Keyed write without one":      {nil, "jobs.start", []string{hNoExp, "1"}, true, driveHint},
		"a session's read without one":             {nil, "jobs.list", []string{hNoExp, "1"}, false, ""},
		"a session's write naming its hint":        {nil, "settings.save", nil, false, ""},
		"a session's write naming another":         {nil, "settings.save", []string{"Account-Expect", other}, true, driveHint},
		"a session's read naming another":          {nil, "jobs.list", []string{"Account-Expect", other}, true, driveHint},
		"a session's read naming signed out":       {nil, "jobs.list", []string{"Account-Expect", `""`}, true, driveHint},
		"an unquoted value":                        {nil, "jobs.list", []string{"Account-Expect", driveHint}, true, driveHint},
		"two field lines":                          {nil, "jobs.list", []string{"Account-Expect", `"` + driveHint + `"`, "Account-Expect", `"` + driveHint + `"`}, true, driveHint},
		"a Public write without one":               {public, "settings.save", []string{hNoExp, "1"}, false, ""},
		"a Public write naming signed out":         {public, "settings.save", []string{"Account-Expect", `""`}, false, ""},
		"a Public write naming an account":         {public, "settings.save", []string{"Account-Expect", other}, false, ""},
		"before the wire check":                    {nil, "settings.save", []string{"Account-Expect", other, "Wire-Version", "other"}, true, driveHint},
		"before the hold":                          {nil, "events.wait", []string{"Account-Expect", other, hHold, "held_limit"}, true, driveHint},
		"before the key rate and the Keyed binder": {nil, "jobs.start", []string{"Account-Expect", other, hKey, "k1", hCred, "k:1", "Idempotency-Key", "bad"}, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDriveWith(t, c.edit)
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

// Account-Expect is the chain's to read, so no row declares it.
func TestDeriveRefusesAccountExpectAsADeclaredHeader(t *testing.T) {
	type expectHeaders struct {
		Expect sessionToken `header:"Account-Expect"`
	}
	tb := fixtureTable(t)
	row(tb, "jobs.list").Headers = reflect.TypeFor[expectHeaders]()
	_, err := httpwire.Derive(described(tb), guardCodes)
	if err == nil || !strings.Contains(err.Error(), `Headers field "Account-Expect" names a header httpwire or the platform owns`) {
		t.Errorf("Derive = %v, want a refusal naming Account-Expect as owned", err)
	}
}
