package httpwire_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// newHint is the account a scripted sign-in leaves signed in.
const newHint = "bmV3aGludG5ld2hpbnRuZXdo"

// scripted answers the writer cases a handler's script names and reports
// whether it answered: "strip" fights the writer's three headers and
// flushes; "sign-in" names newHint through SetAccountHint beside a cookie;
// "self-hint" sets Account-Hint itself; "sign-in-panic" names newHint and
// a cookie, then panics.
func scripted(w http.ResponseWriter, r *http.Request, code string) bool {
	switch code {
	case "strip":
		stripHeaders(w.Header())
		_ = http.NewResponseController(w).Flush()
	case "sign-in", "self-hint", "sign-in-panic":
		if code == "self-hint" {
			w.Header().Set("Account-Hint", `"`+newHint+`"`)
		} else {
			httpwire.SetAccountHint(r.Context(), newHint)
		}
		w.Header().Set("Set-Cookie", "session=new; Path=/; HttpOnly")
		if code == "sign-in-panic" {
			panic("the sign-in failed to commit")
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	default:
		return false
	}
	return true
}

// stripHeaders is a handler or wrapper undoing the writer's headers and
// asking for a shared cache.
func stripHeaders(h http.Header) {
	h.Del("Wire-Version")
	h.Del("Account-Hint")
	h.Set("Cache-Control", "public, max-age=60")
	h.Set("X-Request-Id", "stripped")
}

// strippingWriter is a wrapper inside the API stripping the writer's
// headers as the answer starts.
type strippingWriter struct{ http.ResponseWriter }

func (s strippingWriter) WriteHeader(code int) {
	stripHeaders(s.Header())
	s.ResponseWriter.WriteHeader(code)
}

func (s strippingWriter) Write(p []byte) (int, error) {
	stripHeaders(s.Header())
	return s.ResponseWriter.Write(p)
}

// wantWriterHeaders checks the writer's three headers on an answer: this
// binary's Wire-Version, hint as Account-Hint ("-" for none) and no-store.
func wantWriterHeaders(t *testing.T, f *driveFixture, h http.Header, hint string) {
	t.Helper()
	if got := h.Values("Wire-Version"); len(got) != 1 || got[0] != f.version {
		t.Errorf("Wire-Version = %q, want [%s]", got, f.version)
	}
	got := h.Values("Account-Hint")
	switch {
	case hint == "-" && got != nil:
		t.Errorf("Account-Hint = %q, want none before the principal is resolved", got)
	case hint != "-" && (len(got) != 1 || got[0] != `"`+hint+`"`):
		t.Errorf("Account-Hint = %q, want [%q]", got, `"`+hint+`"`)
	}
	if got := h.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
		t.Errorf("Cache-Control = %q, want [no-store]", got)
	}
	if got := h.Values("X-Request-Id"); len(got) != 1 || got[0] == "stripped" {
		t.Errorf("X-Request-Id = %q, want the request's own", got)
	}
}

// The writer owns three headers (replay-record "What a replay keeps"): at
// the first final WriteHeader, implicit Write or Flush it sets, over any
// handler value, Wire-Version, the resolved principal's Account-Hint and
// no-store, on a JSON, Raw, Stream and mount row alike.
func TestTheWriterOwnsItsHeaders(t *testing.T) {
	for name, c := range map[string]struct {
		row    string
		header []string
	}{
		"a JSON row behind a stripping wrapper": {"events.wait", []string{hHold, "strip"}},
		"a Raw row":                             {"archive.export", []string{hHandler, "strip"}},
		"a Stream row":                          {"live.stream", []string{hHandler, "strip"}},
		"a mount row":                           {"auth.keys", []string{hMount, "strip"}},
		"a mount write":                         {"auth.keyCreate", []string{hMount, "strip"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDrive(t)
			tg := driveTargets[c.row]
			rec := answer(f, request(tg.method, tg.path, tg.body, append(slices.Clone(tg.header), c.header...)...))
			if rec.Code >= 400 {
				t.Fatalf("answered %d %s, want the row's answer", rec.Code, rec.Body)
			}
			wantWriterHeaders(t, f, rec.Header(), driveHint)
		})
	}
}

// Every answer written after the principal is resolved carries its hint,
// a replay and a sessionless principal's "" included; one written before,
// such as the Guard's refusal, the floor's or the router's, carries none,
// whatever the app's middleware set.
func TestTheHintFollowsThePrincipal(t *testing.T) {
	start := driveTargets["jobs.start"]
	for name, c := range map[string]struct {
		method, path, body string
		header             []string
		hint               string
	}{
		"a read":                    {http.MethodGet, "/api/jobs", "", nil, driveHint},
		"a sessionless read":        {http.MethodGet, "/api/jobs", "", []string{hHint, "anon"}, ""},
		"a refusal after it":        {http.MethodGet, "/api/jobs", "", []string{"Idempotency-Key", testKey("k")}, driveHint},
		"a handler's refusal":       {http.MethodGet, "/api/jobs", "", []string{hHandler, "ErrJobMissing"}, driveHint},
		"a replay":                  {start.method, start.path, start.body, start.header, driveHint},
		"a public redirect":         {http.MethodGet, "/api/sso", "", nil, driveHint},
		"the guard's refusal":       {http.MethodGet, "/api/jobs", "", []string{hGuard, "auth_required"}, "-"},
		"the floor's refusal":       {http.MethodGet, "/api/jobs", "", []string{"Fixture-Version", "0"}, "-"},
		"the router's not_found":    {http.MethodGet, "/api/nope", "", nil, "-"},
		"the router's 405":          {http.MethodDelete, "/api/jobs", "", nil, "-"},
		"the hold's refusal":        {http.MethodGet, "/api/events/wait", "", []string{hHold, "held_limit"}, driveHint},
		"a cross-origin write":      {http.MethodPatch, "/api/settings", `{"name":"x"}`, []string{"If-Match", fixtureIfMatch, "Sec-Fetch-Site", "cross-site"}, "-"},
		"a mount's own refusal":     {http.MethodGet, "/api/auth/keys", "", []string{hMount, "auth_required"}, driveHint},
		"a mount's sessionless 204": {http.MethodGet, "/api/auth/keys", "", []string{hHint, "anon"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDrive(t)
			mw := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Account-Hint", `"bWlkZGxld2FyZW1pZGRsZXdh"`)
				f.ServeHTTP(w, r)
			})
			if name == "a replay" {
				answer(f, request(c.method, c.path, c.body, c.header...))
			}
			rec := answer(mw, request(c.method, c.path, c.body, c.header...))
			wantWriterHeaders(t, f, rec.Header(), c.hint)
		})
	}
}

// A SetsCredential handler names the account it leaves signed in through
// SetAccountHint; a hint it sets itself is replaced by the resolved one,
// and so is one named on a row that sets no credential, logged.
func TestSetAccountHint(t *testing.T) {
	sets := func(tb *httpwire.Table) { row(tb, "archive.export").SetsCredential = true }
	for name, c := range map[string]struct {
		edit   func(*httpwire.Table)
		script string
		hint   string
		status int
		logged bool
	}{
		"a sign-in":                      {sets, "sign-in", newHint, http.StatusOK, false},
		"a hint the handler sets itself": {sets, "self-hint", driveHint, http.StatusOK, false},
		"on a row setting no credential": {nil, "sign-in", driveHint, http.StatusOK, true},
		"a sign-in failing to commit":    {sets, "sign-in-panic", driveHint, http.StatusInternalServerError, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDriveWith(t, c.edit)
			tg := driveTargets["archive.export"]
			rec := answer(f, request(tg.method, tg.path, tg.body, hHandler, c.script))
			if rec.Code != c.status {
				t.Fatalf("answered %d %s, want %d", rec.Code, rec.Body, c.status)
			}
			wantWriterHeaders(t, f, rec.Header(), c.hint)
			if cookie := rec.Header().Get("Set-Cookie"); (c.status == http.StatusOK) != (cookie != "") {
				t.Errorf("Set-Cookie = %q on a %d", cookie, rec.Code)
			}
			if got := f.log.has("ERROR", "SetAccountHint on a row that sets no credential"); got != c.logged {
				t.Errorf("logged SetAccountHint at ERROR: %v, want %v; log %v", got, c.logged, f.log.all())
			}
		})
	}
}

// A SetsCredential row's write must name the account expected even when
// signed out ("" then), so a lost sign-in cannot be replayed into another
// account's screen.
func TestASetsCredentialWriteNamesItsAccount(t *testing.T) {
	sets := func(tb *httpwire.Table) { row(tb, "archive.export").SetsCredential = true }
	tg := driveTargets["archive.export"]
	for name, c := range map[string]struct {
		edit     func(*httpwire.Table)
		header   []string
		mismatch bool
	}{
		"signed out, naming none":         {sets, []string{hHint, "anon", hNoExp, "1"}, true},
		"signed out, naming signed out":   {sets, []string{hHint, "anon", "Account-Expect", `""`}, false},
		"a row setting none, naming none": {nil, []string{hHint, "anon", hNoExp, "1"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDriveWith(t, c.edit)
			rec := answer(f, request(tg.method, tg.path, tg.body, c.header...))
			if got := codeOf(t, rec) == "account_mismatch"; got != c.mismatch {
				t.Fatalf("answered %d %s, want account_mismatch %v", rec.Code, rec.Body, c.mismatch)
			}
			if c.mismatch {
				wantWriterHeaders(t, f, rec.Header(), "")
			}
		})
	}
}

// HEAD never sets a credential (replay-record "No effect"): a HEAD routed
// to a SetsCredential GET row answers method_not_allowed before its
// handler, and Allow leaves HEAD out.
func TestAHeadNeverSetsACredential(t *testing.T) {
	f := newDriveWith(t, func(tb *httpwire.Table) { row(tb, "auth.sso").SetsCredential = true })
	rec := answer(f, request(http.MethodHead, "/api/sso", ""))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Location") != "" {
		t.Fatalf("HEAD answered %d Location %q, want 405 before the handler", rec.Code, rec.Header().Get("Location"))
	}
	if got := rec.Header().Get("Allow"); got != "GET" {
		t.Errorf("Allow = %q, want GET", got)
	}
	if rec := answer(f, request(http.MethodGet, "/api/sso", "")); rec.Code != http.StatusFound {
		t.Errorf("GET answered %d, want the row's 302", rec.Code)
	}
	plain := newDrive(t)
	if rec := answer(plain, request(http.MethodHead, "/api/sso", "")); rec.Code != http.StatusFound {
		t.Errorf("HEAD to a row setting no credential answered %d, want 302", rec.Code)
	}
}

// Derive refuses SetsCredential where the row could not set the credential
// it names: on a Keyed row, whose replay could not set it again, and on a
// JSON row the binder serves, whose handler has no response writer.
func TestDeriveSetsCredential(t *testing.T) {
	for name, c := range map[string]struct {
		row  string
		want []string
	}{
		"a JSON read":          {"jobs.list", []string{`row "jobs.list": SetsCredential is set only on a Raw, Stream or Redirect row or a mount row`}},
		"a Keyed JSON write":   {"jobs.start", []string{`row "jobs.start": a Keyed row is not SetsCredential`, `row "jobs.start": SetsCredential is set only`}},
		"a Raw write":          {"archive.export", nil},
		"a Redirect read":      {"auth.sso", nil},
		"a mount's JSON write": {"auth.keyCreate", nil},
		"a Cacheable read":     {"poster", []string{`row "poster.get": Cacheable and SetsCredential exclude each other`}},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			if c.row == "poster" {
				tb = conditionalTable()
				tb.Endpoints[0].Cacheable = true
				c.row = "poster.get"
			}
			row(tb, c.row).SetsCredential = true
			_, err := httpwire.Derive(tb, guardCodes)
			if c.want == nil {
				if err != nil {
					t.Fatalf("Derive = %v, want no refusal", err)
				}
				return
			}
			for _, w := range c.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("Derive = %v, want a refusal containing %q", err, w)
				}
			}
		})
	}
}
