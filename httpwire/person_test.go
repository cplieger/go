package httpwire_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

var sharedStepUp = &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again"}

// personName64 is a name at the 64-byte bound of the reason that carries it.
var personName64 = strings.Repeat("p", 64)

// personGuard admits the Principal header's principal: "key" as a key,
// refused on a PersonOnly row with person_required, and any other as a
// session carrying the header in its own value, for Person: a fresh
// session and the socket are persons, a stale session needs a step-up.
type personGuard struct {
	fixtureGuard
	inner **httpwire.Error // when set, receives the refusal a delegating Person got
}

func (personGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	p := r.Header.Get("Principal")
	switch {
	case p == "key" && a.PersonOnly:
		return httpwire.Refuse(httpwire.KeyPrincipal("k:x", nil), &httpwire.Error{Code: "person_required", Message: "an API key cannot do this"}, "")
	case p == "key":
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal("k:x", nil), "key")
	}
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:x", hintA, p), "session")
}

func (g personGuard) Person(ctx context.Context, action string) error {
	switch p, _ := httpwire.PrincipalOf(ctx).Ext().(string); p {
	case "fresh session", "socket":
		return nil
	case "stale session":
		return &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again"}
	case "shared stale":
		return sharedStepUp
	case "waiting session":
		return &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again", RetryAfter: 2 * time.Second}
	case "stray code":
		return &httpwire.Error{Code: "job_running", Message: "busy"}
	case "stray quiet code":
		return &httpwire.Error{Code: "auth_forbidden", Message: "no"}
	case "unplaced code":
		return &httpwire.Error{Code: "method_not_allowed", Message: "no"}
	case "unplaced quiet code":
		return &httpwire.Error{Code: "not_found", Message: "no"}
	case "binder code":
		return &httpwire.Error{Code: "wire_mismatch", Message: "reload"}
	case "unknown outcome":
		return &httpwire.Error{Code: "outcome_unknown", Message: "it may have run"}
	case "bare failure":
		return &httpwire.Error{Code: "internal_error", Message: "dial db.internal failed"}
	case "typed nil":
		return errors.Join((*httpwire.Error)(nil), &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again"})
	case "field stale":
		return &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again", Fields: []errcode.Field{{Path: "key", Code: "not_found"}}}
	case "delegating":
		// Person asks RequirePerson for another action, then recodes the
		// refusal the binder issued for it and returns that.
		if action != "secret_retarget" {
			return &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again"}
		}
		err := httpwire.RequirePerson(ctx, "person_setting")
		if e, ok := errors.AsType[*httpwire.Error](err); ok && e != nil {
			g.keep(e)
			e.Code, e.Message = "job_running", "edited"
		}
		return err
	case "delegating person":
		// Person answers person_required for person_setting and, for
		// secret_retarget, the refusal RequirePerson issued for that.
		if action != "secret_retarget" {
			return &httpwire.Error{Code: "person_required", Message: "a person must do this"}
		}
		err := httpwire.RequirePerson(ctx, "person_setting")
		if e, ok := errors.AsType[*httpwire.Error](err); ok {
			g.keep(e)
		}
		return err
	}
	return errors.New("the guard could not read the principal")
}

func (g personGuard) keep(e *httpwire.Error) {
	if g.inner != nil {
		*g.inner = e
	}
}

// personTable holds a Raw row and a JSON row whose handlers decide a
// person action inside, and a whole-row PersonOnly row.
func personTable(t *testing.T) *httpwire.Table {
	t.Helper()
	keyed := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "operate"}
	return &httpwire.Table{
		Schemes: append(fixtureSchemes(), keyScheme),
		Prefix:  "/api", Catalog: fixtureCatalog(t),
		Endpoints: []httpwire.Endpoint{
			{
				Name: "archive.export", Method: http.MethodPost, Path: "/archive/export", Summary: "Export an archive", Description: "Export an archive.",
				Kind: httpwire.Raw, ContentTypes: []string{"application/zip"}, Access: keyed, PersonActions: []string{"accounts_archive"},
			},
			{
				Name: "settings.change", Method: http.MethodPost, Path: "/settings/change", Summary: "Save settings", Description: "Save settings.",
				Access: keyed, PersonActions: []string{"secret_retarget", "person_setting", personName64},
			},
			{
				Name: "keys.rotate", Method: http.MethodPost, Path: "/keys/rotate", Summary: "Rotate a key", Description: "Rotate a key.",
				Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn}, PersonActions: []string{"key_rotate"},
			},
		},
	}
}

type personCase struct {
	api     *httpwire.API
	action  string
	got     []error
	rewrite func(error) error
	// with, when set, is the deciding handlers' whole error.
	with    func(ctx context.Context) error
	entries int // keys.rotate's, whose handler decides nothing
}

func (pc *personCase) decide(ctx context.Context) error {
	if pc.with != nil {
		return pc.with(ctx)
	}
	err := httpwire.RequirePerson(ctx, pc.action)
	pc.got = append(pc.got, err)
	if pc.rewrite != nil {
		return pc.rewrite(err)
	}
	return err
}

func newPersonCase(t *testing.T, opts ...httpwire.Option) *personCase {
	t.Helper()
	return newPersonCaseOf(t, nil, opts...)
}

// newPersonCaseOf is newPersonCase on personTable after edit, which may
// change only what the API document does not hold.
func newPersonCaseOf(t *testing.T, edit func(*httpwire.Table), opts ...httpwire.Option) *personCase {
	t.Helper()
	doc, err := os.ReadFile("testdata/openapi/person.json")
	if err != nil {
		t.Fatal(err)
	}
	pc := &personCase{}
	tb := personTable(t)
	if edit != nil {
		edit(tb)
	}
	inRow := func(ctx context.Context, _ httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
		return httpwire.None{}, pc.decide(ctx)
	}
	pc.api, err = httpwire.New(described(tb), []httpwire.Binding{
		bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if e, ok := errors.AsType[*httpwire.Error](pc.decide(r.Context())); ok {
				tb.Catalog.WriteError(w, r, e)
				return
			}
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write([]byte("PK"))
		})),
		httpwire.Bind("settings.change", inRow),
		httpwire.Bind("keys.rotate", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
			pc.entries++
			return httpwire.None{}, nil
		}),
	}, append([]httpwire.Option{
		httpwire.WithSchema(doc), httpwire.WithGuard(personGuard{}),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:x" }),
		httpwire.WithKeyRate(fixtureLimiter(t)),
	}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return pc
}

func TestRequirePersonRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		principal, path, action string
		status                  int
		code                    errcode.Code
		reason                  string
		log                     string // the ERROR line's text, "" for none
	}{
		"a key":                                          {"key", "/api/settings/change", "secret_retarget", 403, "person_required", "secret_retarget", ""},
		"a key, the row's own name":                      {"key", "/api/settings/change", "person_setting", 403, "person_required", "person_setting", ""},
		"a key, a 64-byte name":                          {"key", "/api/settings/change", personName64, 403, "person_required", personName64, ""},
		"a key on a Raw row":                             {"key", "/api/archive/export", "accounts_archive", 403, "person_required", "accounts_archive", ""},
		"a session past the window":                      {"stale session", "/api/settings/change", "secret_retarget", 403, "auth_recent_auth_required", "", ""},
		"a stepped-up session":                           {"fresh session", "/api/settings/change", "secret_retarget", 204, "", "", ""},
		"the admin socket's peer":                        {"socket", "/api/settings/change", "secret_retarget", 204, "", "", ""},
		"a stepped-up session, Raw row":                  {"fresh session", "/api/archive/export", "accounts_archive", 200, "", "", ""},
		"an action the row lacks":                        {"fresh session", "/api/settings/change", "admin_account", 500, "internal_error", "", "httpwire.person.action_undeclared"},
		"PersonOnly row, recent":                         {"fresh session", "/api/keys/rotate", "key_rotate", 204, "", "", ""},
		"PersonOnly row, past window":                    {"stale session", "/api/keys/rotate", "key_rotate", 403, "auth_recent_auth_required", "", ""},
		"PersonOnly row, a key":                          {"key", "/api/keys/rotate", "key_rotate", 403, "person_required", "", ""},
		"a guard error":                                  {"nobody", "/api/settings/change", "secret_retarget", 500, "internal_error", "", "httpwire.person.error_unmatched"},
		"a guard code off the union":                     {"stray code", "/api/settings/change", "secret_retarget", 500, "internal_error", "", "httpwire.person.code_undeclared"},
		"a guard code only the binder answers":           {"binder code", "/api/settings/change", "secret_retarget", 500, "internal_error", "", "httpwire.person.code_reserved"},
		"PersonOnly row, a code only the binder answers": {"binder code", "/api/keys/rotate", "key_rotate", 500, "internal_not_run", "", "httpwire.person.code_reserved"},
		// Before the handler, a Person answer the binder cannot write as
		// given says nothing ran only for a NoEffect code.
		"PersonOnly row, an effectful code off the union": {"stray code", "/api/keys/rotate", "key_rotate", 500, "internal_error", "", "httpwire.person.code_undeclared"},
		"PersonOnly row, a NoEffect code off the union":   {"stray quiet code", "/api/keys/rotate", "key_rotate", 500, "internal_not_run", "", "httpwire.person.code_undeclared"},
		"PersonOnly row, an effectful code not PreLookup": {"unplaced code", "/api/keys/rotate", "key_rotate", 500, "internal_error", "", "httpwire.refusal.code_unflagged"},
		"PersonOnly row, a NoEffect code not PreLookup":   {"unplaced quiet code", "/api/keys/rotate", "key_rotate", 500, "internal_not_run", "", "httpwire.refusal.code_unflagged"},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &logSink{}
			pc := newPersonCase(t, httpwire.WithLogger(slog.New(sink)))
			pc.action = tc.action
			rec := answer(pc.api, request(http.MethodPost, tc.path, "", "Principal", tc.principal))
			if rec.Code != tc.status {
				t.Fatalf("answered %d %q, want %d", rec.Code, rec.Body.String(), tc.status)
			}
			if tc.code != "" {
				if env := envelopeOf(t, rec); env.Code != tc.code || env.Reason != tc.reason {
					t.Errorf("answered %q reason %q, want %q reason %q", env.Code, env.Reason, tc.code, tc.reason)
				}
			}
			if tc.path == "/api/keys/rotate" {
				// The binder decides a PersonOnly row's listed actions through
				// PersonGuard.Person before entry, so the handler never runs on
				// a refusal.
				if want := btoi(tc.code == ""); pc.entries != want || len(pc.got) != 0 {
					t.Errorf("the row ran %d times and RequirePerson %d, want %d and none", pc.entries, len(pc.got), want)
				}
				wantLogged(t, sink, tc.log)
				return
			}
			if len(pc.got) != 1 {
				t.Fatalf("RequirePerson ran %d times, want once", len(pc.got))
			}
			if err := pc.got[0]; (err == nil) != (tc.code == "") || err != nil && reflect.TypeOf(err) != reflect.TypeFor[*httpwire.Error]() {
				t.Errorf("RequirePerson = %#v, want nil or an *Error", err)
			}
			wantLogged(t, sink, tc.log)
		})
	}
}

// keyMayGuard is personGuard for an app whose keys can have the right to an action.
type keyMayGuard struct {
	personGuard
	asked *[]string
	may   bool
}

func (g keyMayGuard) KeyMay(ctx context.Context, action string) bool {
	*g.asked = append(*g.asked, action)
	return g.may && httpwire.PrincipalOf(ctx).Kind() == httpwire.ShapeKey
}

// Somebody has given a key the right to an action. The guard knows that, and is asked for it
// where the row takes keys at all and its handler says that a key may have the right.
func TestAGuardLetsAKeyTakeAnAction(t *testing.T) {
	for name, tc := range map[string]struct {
		principal, path, action string
		may                     bool
		status                  int
		code                    errcode.Code
		reason                  string
		asked, strict           bool // strict is by RequirePerson
		without                 bool // the guard has no KeyMay
		message                 string
	}{
		"a key with the right":      {principal: "key", path: "/api/settings/change", action: "secret_retarget", may: true, status: 204, asked: true},
		"a key with the right, Raw": {principal: "key", path: "/api/archive/export", action: "accounts_archive", may: true, status: 200, asked: true},
		"a key without it":          {principal: "key", path: "/api/settings/change", action: "secret_retarget", status: 403, code: "person_required", reason: "secret_retarget", asked: true, message: "this action needs a signed-in session, or an API key with the right for it"},
		"an action for a person":    {principal: "key", path: "/api/settings/change", action: "secret_retarget", may: true, strict: true, status: 403, code: "person_required", reason: "secret_retarget", message: "this action needs a signed-in session"},
		"a guard without KeyMay":    {principal: "key", path: "/api/settings/change", action: "secret_retarget", without: true, status: 403, code: "person_required", reason: "secret_retarget", message: "this action needs a signed-in session"},
		"an action the row lacks":   {principal: "key", path: "/api/settings/change", action: "admin_account", may: true, status: 500, code: "internal_error"},
		"a session goes by Person":  {principal: "stale session", path: "/api/settings/change", action: "secret_retarget", may: true, status: 403, code: "auth_recent_auth_required"},
		"a PersonOnly row":          {principal: "key", path: "/api/keys/rotate", action: "key_rotate", may: true, status: 403, code: "person_required"},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			var guard httpwire.Guard = keyMayGuard{asked: &asked, may: tc.may}
			if tc.without {
				guard = personGuard{}
			}
			pc := newPersonCase(t, httpwire.WithLogger(slog.New(slog.DiscardHandler)), httpwire.WithGuard(guard))
			if pc.action = tc.action; !tc.strict {
				pc.with = func(ctx context.Context) error { return httpwire.RequirePersonOrKey(ctx, tc.action) }
			}
			rec := answer(pc.api, request(http.MethodPost, tc.path, "", "Principal", tc.principal))
			if rec.Code != tc.status {
				t.Fatalf("answered %d %q, want %d", rec.Code, rec.Body.String(), tc.status)
			}
			if tc.code != "" {
				if env := envelopeOf(t, rec); env.Code != tc.code || env.Reason != tc.reason || tc.message != "" && env.Message != tc.message {
					t.Errorf("answered %q reason %q %q, want %q reason %q %q", env.Code, env.Reason, env.Message, tc.code, tc.reason, tc.message)
				}
			}
			if want := map[bool][]string{true: {tc.action}}[tc.asked]; !slices.Equal(asked, want) {
				t.Errorf("KeyMay was asked for %q, want %q", asked, want)
			}
			if pc.entries != 0 {
				t.Error("the PersonOnly row ran for a key")
			}
		})
	}
}

func TestARequirePersonRefusalAnswersAsTheBinderGaveIt(t *testing.T) {
	edit := func(err error) error {
		if e, ok := errors.AsType[*httpwire.Error](err); ok {
			e.Message, e.Reason, e.RetryAfter = "edited", "edited", time.Minute
		}
		return err
	}
	copyOf := func(err error) error {
		if e, ok := errors.AsType[*httpwire.Error](err); ok {
			return new(*e)
		}
		return err
	}
	recode := func(err error) error {
		if e, ok := errors.AsType[*httpwire.Error](err); ok {
			e.Code = "job_running"
		}
		return err
	}
	made := func(code errcode.Code) func(error) error {
		return func(error) error { return &httpwire.Error{Code: code, Message: "made by the handler"} }
	}
	for name, tc := range map[string]struct {
		principal string
		rewrite   func(error) error
		status    int
		code      errcode.Code
		reason    string
	}{
		"a key's refusal, edited":                  {"key", edit, 403, "person_required", "secret_retarget"},
		"a key's refusal, recoded off the union":   {"key", recode, 403, "person_required", "secret_retarget"},
		"a step-up refusal, recoded off the union": {"stale session", recode, 403, "auth_recent_auth_required", ""},
		"a step-up refusal, edited":                {"stale session", edit, 403, "auth_recent_auth_required", ""},
		"a step-up refusal with a wait, edited":    {"waiting session", edit, 403, "auth_recent_auth_required", ""},
		"a key's refusal, wrapped":                 {"key", func(err error) error { return fmt.Errorf("deciding: %w", edit(err)) }, 403, "person_required", "secret_retarget"},
		"a key's refusal, joined":                  {"key", func(err error) error { return errors.Join(errors.New("other"), edit(err)) }, 403, "person_required", "secret_retarget"},
		"a key's refusal, copied":                  {"key", copyOf, 500, "internal_error", ""},
		"a step-up refusal, copied":                {"stale session", copyOf, 500, "internal_error", ""},
		"a key's code, made after a refusal":       {"key", made("person_required"), 500, "internal_error", ""},
		"a step-up code, made after one":           {"stale session", made("auth_recent_auth_required"), 500, "internal_error", ""},
		"a key's code, made with none":             {"fresh session", made("person_required"), 500, "internal_error", ""},
	} {
		for kind, path := range map[string]string{"JSON": "/api/settings/change", "Raw": "/api/archive/export"} {
			t.Run(name+", "+kind, func(t *testing.T) {
				pc := newPersonCase(t, httpwire.WithLogger(slog.New(&logSink{})))
				pc.action, pc.rewrite = "secret_retarget", tc.rewrite
				if path == "/api/archive/export" {
					pc.action = "accounts_archive"
				}
				rec := answer(pc.api, request(http.MethodPost, path, "", "Principal", tc.principal))
				env := envelopeOf(t, rec)
				reason, message, wait, ms := tc.reason, "sign in again", []string(nil), 0
				switch {
				case reason != "":
					reason, message = pc.action, "this action needs a signed-in session"
				case tc.principal == "waiting session":
					wait, ms = []string{"2"}, 2000
				}
				if tc.status != http.StatusForbidden {
					message, wait, ms = env.Message, nil, 0
				}
				retry := rec.Header().Values("Retry-After")
				if rec.Code != tc.status || env.Code != tc.code || env.Reason != reason || env.Message != message || !slices.Equal(retry, wait) || int(env.RetryAfterMS) != ms {
					t.Errorf("answered %d %s (Retry-After %q), want %d %q reason %q message %q wait %q (%d ms) as the binder gave it", rec.Code, rec.Body, retry, tc.status, tc.code, reason, message, wait, ms)
				}
			})
		}
	}
}

// auditedPersons is personGuard with an auditor, which hears of what the guard did not decide.
type auditedPersons struct {
	personGuard
	heard *[]*httpwire.Error
}

func (g auditedPersons) Refused(_ *http.Request, _ string, e *httpwire.Error) {
	*g.heard = append(*g.heard, e)
}

// A save that is refused for what one of its fields does says which one.
func TestAPersonRefusalPointsAtItsFields(t *testing.T) {
	for name, tc := range map[string]struct {
		principal, action string
		code              errcode.Code
		reason            string
		fields            int
	}{
		"a key":                     {"key", "secret_retarget", "person_required", "secret_retarget", 2},
		"a session past the window": {"stale session", "secret_retarget", "auth_recent_auth_required", "", 2},
		"with a field of the guard": {"field stale", "secret_retarget", "auth_recent_auth_required", "", 3},
		"a person":                  {"fresh session", "secret_retarget", "", "", 0},
		"an action the row lacks":   {"fresh session", "admin_account", "internal_error", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			var heard []*httpwire.Error
			pc := newPersonCaseOf(t, func(tb *httpwire.Table) { tb.Endpoints[1].Codes = []errcode.Code{"not_found"} }, httpwire.WithLogger(slog.New(&logSink{})), httpwire.WithGuard(auditedPersons{heard: &heard}))
			pc.with = func(ctx context.Context) error {
				err := httpwire.RequirePerson(ctx, tc.action)
				if e, ok := errors.AsType[*httpwire.Error](err); ok {
					e.Code, e.Message = "job_running", "edited"
				}
				return httpwire.AtFields(ctx, fmt.Errorf("saving: %w", err), "value.days", "value.runs")
			}
			if tc.code == "" {
				pc.with = func(ctx context.Context) error {
					return httpwire.AtFields(ctx, httpwire.RequirePerson(ctx, tc.action), "value.days")
				}
			}
			rec := answer(pc.api, request(http.MethodPost, "/api/settings/change", "", "Principal", tc.principal))
			if tc.code == "" {
				if rec.Code != http.StatusNoContent {
					t.Errorf("answered %d %s, want 204", rec.Code, rec.Body)
				}
				return
			}
			env := envelopeOf(t, rec)
			if env.Code != tc.code || env.Reason != tc.reason || len(env.Fields) != tc.fields {
				t.Fatalf("answered %d %s, want %s reason %q and %d fields", rec.Code, rec.Body, tc.code, tc.reason, tc.fields)
			}
			if tc.fields == 0 {
				return
			}
			if want := btoi(tc.principal == "key"); len(heard) != want || want == 1 && len(heard[0].Fields) != tc.fields {
				t.Errorf("the auditor has heard %+v, want %d refusals, each with its fields", heard, want)
			}
			for i, path := range []string{"value.days", "value.runs"} {
				if f := env.Fields[tc.fields-2+i]; f.Path != path || f.Code != tc.code {
					t.Errorf("a field is %+v, want %s with %s", f, path, tc.code)
				}
			}
		})
	}

	own := errors.New("no refusal")
	if err := httpwire.AtFields(t.Context(), own, "value.days"); err != own { //nolint:errorlint // the same one
		t.Errorf("an error that is no refusal: %v", err)
	}
	refusal := &httpwire.Error{Code: "right_missing", Message: "no"}
	err := httpwire.AtFields(t.Context(), refusal, "value.days")
	if e, ok := errors.AsType[*httpwire.Error](err); !ok || len(e.Fields) != 1 || e.Fields[0] != (errcode.Field{Path: "value.days", Code: "right_missing"}) || len(refusal.Fields) != 0 {
		t.Errorf("a refusal of the app's own: %#v, and the one it was made of %#v", err, refusal)
	}
}

// Each refusal RequirePerson issues in a request answers as issued, the
// first as well as the last, and one behind another *Error is the
// handler's error, mapped by that first *Error.
func TestEveryRefusalARequestIssuedAnswersAsIssued(t *testing.T) {
	edited := func(err error) error {
		if e, ok := errors.AsType[*httpwire.Error](err); ok {
			e.Code, e.Reason = "job_running", "edited"
		}
		return err
	}
	for name, tc := range map[string]struct {
		path, first, second string
		pick                func(first, second error) error
		status              int
		code                errcode.Code
		reason              string
	}{
		"the first of two, JSON":  {"/api/settings/change", "secret_retarget", "person_setting", func(f, _ error) error { return f }, 403, "person_required", "secret_retarget"},
		"the second of two, JSON": {"/api/settings/change", "secret_retarget", "person_setting", func(_, s error) error { return s }, 403, "person_required", "person_setting"},
		"the first of two, Raw":   {"/api/archive/export", "accounts_archive", "admin_account", func(f, _ error) error { return f }, 403, "person_required", "accounts_archive"},
		"the second of two, Raw":  {"/api/archive/export", "accounts_archive", "admin_account", func(_, s error) error { return s }, 500, "internal_error", ""},
		"behind another *Error, JSON": {"/api/settings/change", "secret_retarget", "person_setting", func(f, _ error) error {
			return errors.Join(&httpwire.Error{Code: "not_found", Message: "no such setting"}, f)
		}, 404, "not_found", ""},
	} {
		t.Run(name, func(t *testing.T) {
			pc := newPersonCase(t, httpwire.WithLogger(slog.New(&logSink{})))
			pc.with = func(ctx context.Context) error {
				first := edited(httpwire.RequirePerson(ctx, tc.first))
				return tc.pick(first, edited(httpwire.RequirePerson(ctx, tc.second)))
			}
			rec := answer(pc.api, request(http.MethodPost, tc.path, "", "Principal", "key"))
			if env := envelopeOf(t, rec); rec.Code != tc.status || env.Code != tc.code || env.Reason != tc.reason {
				t.Errorf("answered %d %s, want %d %q reason %q", rec.Code, rec.Body, tc.status, tc.code, tc.reason)
			}
		})
	}
}

// Each internal_error RequirePerson answers in a request answers as it
// issued it, as its refusals do.
func TestRequirePersonsInternalErrorAnswersAsIssued(t *testing.T) {
	for name, tc := range map[string]struct{ principal, action, log string }{
		"an action the row lacks":              {"fresh session", "admin_account", "httpwire.person.action_undeclared"},
		"a guard error":                        {"nobody", "secret_retarget", "httpwire.person.error_unmatched"},
		"a guard error with a typed nil first": {"typed nil", "secret_retarget", "httpwire.person.error_unmatched"},
		"a guard code off the union":           {"stray code", "secret_retarget", "httpwire.person.code_undeclared"},
		"a guard code only the binder answers": {"binder code", "secret_retarget", "httpwire.person.code_reserved"},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &logSink{}
			pc := newPersonCase(t, httpwire.WithLogger(slog.New(sink)))
			pc.action = tc.action
			pc.rewrite = func(err error) error {
				e, ok := errors.AsType[*httpwire.Error](err)
				if !ok || e == nil || e.Code != "internal_error" {
					t.Errorf("RequirePerson answered %#v, want an internal_error *Error", err)
					return err
				}
				e.Code = "not_found"
				return err
			}
			rec := answer(pc.api, request(http.MethodPost, "/api/settings/change", "", "Principal", tc.principal))
			if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" {
				t.Errorf("answered %d %s, want 500 internal_error as RequirePerson issued it", rec.Code, rec.Body)
			}
			wantLogged(t, sink, tc.log)
		})
	}
}

// Before the handler, a Person answer of the binder's own code says that
// nothing ran only where no path of that code acted.
func TestAPersonAnswerThatMayHaveActedNeverSaysNothingRan(t *testing.T) {
	errUnknown := errors.New("unknown")
	sink := &logSink{}
	pc := newPersonCaseOf(t, func(tb *httpwire.Table) {
		row(tb, "keys.rotate").Owners = []*httpwire.Owner{{
			Name: "keys", Codes: []httpwire.OwnerCode{{Err: errUnknown, Code: "outcome_unknown"}}, Sentinels: map[string]error{"ErrUnknown": errUnknown},
		}}
	}, httpwire.WithLogger(slog.New(sink)))
	rec := answer(pc.api, request(http.MethodPost, "/api/keys/rotate", "", "Principal", "unknown outcome"))
	if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_error" || pc.entries != 0 {
		t.Errorf("answered %d %s after %d runs, want internal_error and no run", rec.Code, rec.Body, pc.entries)
	}
	wantLogged(t, sink, "httpwire.person.code_reserved")
}

// A guard's own internal_error is answered in httpwire's words, so what the
// guard wrote into it stays inside.
func TestAPersonsBareInternalErrorSaysHTTPWiresWords(t *testing.T) {
	for name, want := range map[string]struct {
		path    string
		code    errcode.Code
		message string
	}{
		"in the handler":     {"/api/settings/change", "internal_error", "internal error"},
		"before the handler": {"/api/keys/rotate", "internal_not_run", "the server failed before running the request"},
	} {
		t.Run(name, func(t *testing.T) {
			pc := newPersonCase(t)
			pc.action = "secret_retarget"
			rec := answer(pc.api, request(http.MethodPost, want.path, "", "Principal", "bare failure"))
			if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != want.code || env.Message != want.message {
				t.Errorf("answered %d %s, want %s in the words %q", rec.Code, rec.Body, want.code, want.message)
			}
		})
	}
}

func TestAPersonAnswerTheBinderIssuedIsSentAsIssued(t *testing.T) {
	for name, tc := range map[string]struct {
		principal       string
		status          int
		code            errcode.Code
		reason, message string
	}{
		"recoded by the guard":            {"delegating", http.StatusForbidden, "auth_recent_auth_required", "", "sign in again"},
		"issued for another action as is": {"delegating person", http.StatusForbidden, "person_required", "person_setting", "a person must do this"},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &logSink{}
			var inner *httpwire.Error
			pc := newPersonCase(t, httpwire.WithLogger(slog.New(sink)), httpwire.WithGuard(personGuard{inner: &inner}))
			pc.action = "secret_retarget"
			var handed httpwire.Error
			pc.rewrite = func(err error) error {
				if e, ok := errors.AsType[*httpwire.Error](err); ok && e != nil {
					handed = *e
					e.Code, e.Reason, e.Message = "not_found", "", "edited"
				}
				return err
			}
			rec := answer(pc.api, request(http.MethodPost, "/api/settings/change", "", "Principal", tc.principal))
			if env := envelopeOf(t, rec); rec.Code != tc.status || env.Code != tc.code || env.Reason != tc.reason || env.Message != tc.message {
				t.Errorf("answered %d %s, want %d %s reason %q message %q", rec.Code, rec.Body, tc.status, tc.code, tc.reason, tc.message)
			}
			if len(pc.got) != 1 {
				t.Fatalf("RequirePerson ran %d times, want once", len(pc.got))
			}
			if e, ok := errors.AsType[*httpwire.Error](pc.got[0]); !ok || e == inner || handed.Code != tc.code || handed.Reason != tc.reason || handed.Message != tc.message {
				t.Errorf("RequirePerson handed %#v, want a copy of its own with %s reason %q message %q, not the guard's %p", handed, tc.code, tc.reason, tc.message, inner)
			}
			if sink.has("ERROR") {
				t.Errorf("logged %q, want no ERROR line", sink.all())
			}
		})
	}
}

func TestAPersonOnlyRefusalTakesTheRowsFieldCodes(t *testing.T) {
	pc := newPersonCase(t, httpwire.WithLogger(slog.New(&logSink{})))
	rec := answer(pc.api, request(http.MethodPost, "/api/keys/rotate", "", "Principal", "field stale"))
	env := envelopeOf(t, rec)
	if rec.Code != http.StatusForbidden || env.Code != "auth_recent_auth_required" || len(env.Fields) != 1 || env.Fields[0].Path != "key" || env.Fields[0].Code != "not_found" {
		t.Errorf("answered %d %s, want 403 auth_recent_auth_required with the key field coded not_found", rec.Code, rec.Body)
	}
	if pc.entries != 0 {
		t.Errorf("%d handler entries, want none", pc.entries)
	}
}

// HeldRefusal is a domain error holding RequirePerson's refusal without
// wrapping it, so the row maps it through its owner.
type HeldRefusal struct{ Refusal error }

func (*HeldRefusal) Error() string { return "the person check refused" }

func TestAnOwnersAnswerOfAnIssuedRefusalIsJudgedAsIssued(t *testing.T) {
	const code = "auth_recent_auth_required"
	for name, tc := range map[string]struct {
		principal string
		recode    errcode.Code // the code the Answer sets on the refusal
		status    int
		code      errcode.Code
		message   string
		log       bool
	}{
		"an issued code of the entry (a control)": {"stale session", code, http.StatusForbidden, code, "sign in again", false},
		"an issued code of the entry, recoded":    {"stale session", "job_running", http.StatusForbidden, code, "sign in again", false},
		"an issued code another than the entry":   {"key", code, http.StatusInternalServerError, "internal_error", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			owner := typedOwner([]httpwire.OwnerCode{{Type: reflect.TypeFor[*HeldRefusal](), Code: code, Answer: func(err error, _ time.Time) *httpwire.Error {
				e, _ := errors.AsType[*httpwire.Error](err.(*HeldRefusal).Refusal)
				if e != nil {
					e.Code, e.Message = tc.recode, "edited"
				}
				return e
			}}})
			log := &logSink{}
			pc := newPersonCaseOf(t, func(tb *httpwire.Table) { tb.Owners = []*httpwire.Owner{owner} }, httpwire.WithLogger(slog.New(log)))
			pc.with = func(ctx context.Context) error {
				return &HeldRefusal{Refusal: httpwire.RequirePerson(ctx, "secret_retarget")}
			}
			rec := answer(pc.api, request(http.MethodPost, "/api/settings/change", "", "Principal", tc.principal))
			if env := envelopeOf(t, rec); rec.Code != tc.status || env.Code != tc.code || tc.message != "" && env.Message != tc.message {
				t.Errorf("answered %d %s, want %d %s %q", rec.Code, rec.Body, tc.status, tc.code, tc.message)
			}
			if logged := log.has("ERROR", "httpwire.owner.code_changed", "person_required"); logged != tc.log {
				t.Errorf("logged the other code %v, want %v: %q", logged, tc.log, log.all())
			}
		})
	}
}

func TestAGuardsSharedRefusalIsCopiedForEachRequest(t *testing.T) {
	pc := newPersonCase(t, httpwire.WithLogger(slog.New(&logSink{})))
	pc.action = "secret_retarget"
	pc.rewrite = func(err error) error {
		if e, ok := errors.AsType[*httpwire.Error](err); ok {
			e.Message = "edited"
		}
		return err
	}
	for i := range 2 {
		rec := answer(pc.api, request(http.MethodPost, "/api/settings/change", "", "Principal", "shared stale"))
		if env := envelopeOf(t, rec); rec.Code != http.StatusForbidden || env.Code != "auth_recent_auth_required" || env.Message != "sign in again" {
			t.Errorf("request %d answered %d %s, want the guard's refusal as it gave it", i+1, rec.Code, rec.Body)
		}
	}
	if sharedStepUp.Message != "sign in again" {
		t.Errorf("the guard's own refusal reads %q, edited through a call", sharedStepUp.Message)
	}
}

func TestAnIssuedRefusalsCodeEditedWhileARawRowWritesItIsNoRace(t *testing.T) {
	pc := newPersonCase(t, httpwire.WithLogger(slog.New(&logSink{})))
	pc.action = "accounts_archive"
	var wg sync.WaitGroup
	pc.rewrite = func(err error) error {
		if e, ok := errors.AsType[*httpwire.Error](err); ok {
			wg.Go(func() { e.Code = "job_running" })
		}
		return err
	}
	rec := answer(pc.api, request(http.MethodPost, "/api/archive/export", "", "Principal", "key"))
	wg.Wait()
	if env := envelopeOf(t, rec); rec.Code != http.StatusForbidden || env.Code != "person_required" || env.Message != "this action needs a signed-in session" {
		t.Errorf("answered %d %s, want the binder's person_required", rec.Code, rec.Body)
	}
}

func TestRequirePersonOutsideARequestIsInternalError(t *testing.T) {
	sink := &logSink{}
	old := slog.Default()
	slog.SetDefault(slog.New(sink))
	t.Cleanup(func() { slog.SetDefault(old) })
	err := httpwire.RequirePerson(t.Context(), "secret_retarget")
	if e, ok := errors.AsType[*httpwire.Error](err); !ok || e.Code != "internal_error" {
		t.Errorf("RequirePerson = %v, want internal_error", err)
	}
	if !sink.has("ERROR", "httpwire.person.scope_missing") {
		t.Errorf("no missing-scope ERROR line: %q", sink.all())
	}
}

// TestPersonOnlyDescriptionGeneric holds the shared reach sentence to one
// line naming no deployment or app, since every app's document carries it.
func TestPersonOnlyDescriptionGeneric(t *testing.T) {
	d := httpwire.PersonOnlyDescription
	if d == "" || strings.ContainsAny(d, "\r\n") || strings.Count(d, ".") != 1 || !strings.HasSuffix(d, ".") {
		t.Fatalf("PersonOnlyDescription = %q, want one sentence on one line", d)
	}
	for _, word := range []string{"fleet", "access", "grelot", "marotte", "manade", "subflux", "seadex", "knell", "animap", "plex", "homelab", "socket"} {
		if strings.Contains(strings.ToLower(d), word) {
			t.Errorf("PersonOnlyDescription names %q: %q", word, d)
		}
	}
	if !strings.Contains(d, "by an API key only where the row takes keys") {
		t.Errorf("PersonOnlyDescription = %q, want it to say when an API key reaches the action", d)
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// innerAdmitGuard is personGuard reading, in Admit, the principal and a
// person decision of the request's context.
type innerAdmitGuard struct {
	personGuard
	principal *httpwire.Principal
	decided   *error
}

func (g innerAdmitGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	*g.principal = httpwire.PrincipalOf(r.Context())
	*g.decided = httpwire.RequirePerson(r.Context(), "secret_retarget")
	return g.personGuard.Admit(r, row, a, holds)
}

func TestANestedAPIStartsWithoutTheOuterScope(t *testing.T) {
	var principal httpwire.Principal
	var ran any
	var decided error
	inner := newPersonCase(t, httpwire.WithGuard(innerAdmitGuard{principal: &principal, decided: &decided}))
	inner.with = func(ctx context.Context) error {
		ran = httpwire.PrincipalOf(ctx).Ext()
		return nil
	}
	outer := newPersonCase(t)
	outer.with = func(ctx context.Context) error {
		r := request(http.MethodPost, "/api/settings/change", "", "Principal", "socket")
		if rec := answer(inner.api, r.WithContext(ctx)); rec.Code != http.StatusNoContent {
			t.Errorf("the inner API answered %d %s, want 204", rec.Code, rec.Body)
		}
		return nil
	}
	if rec := answer(outer.api, request(http.MethodPost, "/api/settings/change", "", "Principal", "fresh session")); rec.Code != http.StatusNoContent {
		t.Fatalf("the outer API answered %d %s, want 204", rec.Code, rec.Body)
	}
	if e, ok := errors.AsType[*httpwire.Error](decided); principal != (httpwire.Principal{}) || !ok || e.Code != httpwire.CodeInternalError {
		t.Errorf("the inner Admit read the principal %v and RequirePerson %v, want none and internal_error", principal, decided)
	}
	if ran != "socket" {
		t.Errorf("the inner row ran as %v, want its own socket principal", ran)
	}
}

func TestANestedAPILogsToItsOwnLogger(t *testing.T) {
	for name, withLogger := range map[string]bool{"with WithLogger": true, "without WithLogger": false} {
		t.Run(name, func(t *testing.T) {
			outerSink, innerSink, defaultSink := &logSink{}, &logSink{}, &logSink{}
			old := slog.Default()
			slog.SetDefault(slog.New(defaultSink))
			t.Cleanup(func() { slog.SetDefault(old) })
			var principal httpwire.Principal
			var decided error
			opts := []httpwire.Option{httpwire.WithGuard(innerAdmitGuard{principal: &principal, decided: &decided})}
			if withLogger {
				opts = append(opts, httpwire.WithLogger(slog.New(innerSink)))
			}
			inner := newPersonCase(t, opts...)
			inner.with = func(context.Context) error { return nil }
			outer := newPersonCase(t, httpwire.WithLogger(slog.New(outerSink)))
			outer.with = func(ctx context.Context) error {
				r := request(http.MethodPost, "/api/settings/change", "", "Principal", "socket")
				answer(inner.api, r.WithContext(ctx))
				return nil
			}
			answer(outer.api, request(http.MethodPost, "/api/settings/change", "", "Principal", "fresh session"))
			line := "httpwire.person.scope_missing"
			for sink, holds := range map[*logSink]bool{outerSink: false, innerSink: withLogger, defaultSink: !withLogger} {
				if sink.has("ERROR", line) != holds {
					t.Errorf("outer %q, inner %q, default %q: want the inner Admit's missing-scope line only in the inner API's logger, slog.Default() without one", outerSink.all(), innerSink.all(), defaultSink.all())
					break
				}
			}
		})
	}
}

func TestANestedAPIStartsOutsideTheOuterKeyedRun(t *testing.T) {
	var outer, inner bool
	nested := newPersonCase(t)
	nested.with = func(ctx context.Context) error {
		_, inner = httpwire.Idempotency(ctx)
		return nil
	}
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		_, outer = httpwire.Idempotency(ctx)
		r := request(http.MethodPost, "/api/settings/change", "", "Principal", "socket")
		if rec := answer(nested.api, r.WithContext(ctx)); rec.Code != http.StatusNoContent {
			t.Errorf("the inner API answered %d %s, want 204", rec.Code, rec.Body)
		}
		return jobAnswer{ID: "j"}, nil
	}
	answer(kf.api, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("nested")))
	if !outer || inner {
		t.Errorf("Idempotency answered ok %t in the Keyed handler and %t in the API it dispatched to, want true and false", outer, inner)
	}
}

func wantLogged(t *testing.T, sink *logSink, want string) {
	t.Helper()
	if want == "" && sink.has("ERROR") || want != "" && !sink.has("ERROR", want) {
		t.Errorf("ERROR lines %q, want one holding %q (none for \"\")", sink.all(), want)
	}
}
