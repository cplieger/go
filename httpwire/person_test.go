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

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

var sharedStepUp = &httpwire.Error{Code: "auth_recent_auth_required", Message: "sign in again"}

// personName64 is a name at the 64-byte bound of the reason that carries it.
var personName64 = strings.Repeat("p", 64)

// personGuard admits the Principal header's principal: "key" as a key,
// refused on a PersonOnly row with person_required, and any other as a
// session carrying the header in its own value, for Person: a fresh
// session and the socket are persons, a stale session needs a step-up.
type personGuard struct{ fixtureGuard }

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

func (personGuard) Person(ctx context.Context, action string) error {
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
			e.Code, e.Message = "job_running", "edited"
		}
		return err
	case "delegating person":
		// Person answers person_required for person_setting and, for
		// secret_retarget, the refusal RequirePerson issued for that.
		if action != "secret_retarget" {
			return &httpwire.Error{Code: "person_required", Message: "a person must do this"}
		}
		return httpwire.RequirePerson(ctx, "person_setting")
	}
	return errors.New("the guard could not read the principal")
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
		"an action the row lacks":                        {"fresh session", "/api/settings/change", "admin_account", 500, "internal_error", "", "does not list in PersonActions"},
		"PersonOnly row, recent":                         {"fresh session", "/api/keys/rotate", "key_rotate", 204, "", "", ""},
		"PersonOnly row, past window":                    {"stale session", "/api/keys/rotate", "key_rotate", 403, "auth_recent_auth_required", "", ""},
		"PersonOnly row, a key":                          {"key", "/api/keys/rotate", "key_rotate", 403, "person_required", "", ""},
		"a guard error":                                  {"nobody", "/api/settings/change", "secret_retarget", 500, "internal_error", "", "with no non-nil first *Error"},
		"a guard code off the union":                     {"stray code", "/api/settings/change", "secret_retarget", 500, "internal_error", "", "outside its row's union"},
		"a guard code only the binder answers":           {"binder code", "/api/settings/change", "secret_retarget", 500, "internal_error", "", "only the binder answers"},
		"PersonOnly row, a code only the binder answers": {"binder code", "/api/keys/rotate", "key_rotate", 500, "internal_not_run", "", "only the binder answers"},
		// Before the handler, a Person answer the binder cannot write as
		// given says nothing ran only for a NoEffect code.
		"PersonOnly row, an effectful code off the union": {"stray code", "/api/keys/rotate", "key_rotate", 500, "internal_error", "", "outside its row's union"},
		"PersonOnly row, a NoEffect code off the union":   {"stray quiet code", "/api/keys/rotate", "key_rotate", 500, "internal_not_run", "", "outside its row's union"},
		"PersonOnly row, an effectful code not PreLookup": {"unplaced code", "/api/keys/rotate", "key_rotate", 500, "internal_error", "", "does not flag PreLookup"},
		"PersonOnly row, a NoEffect code not PreLookup":   {"unplaced quiet code", "/api/keys/rotate", "key_rotate", 500, "internal_not_run", "", "does not flag PreLookup"},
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
	for name, tc := range map[string]struct{ principal, action string }{
		"an action the row lacks":              {"fresh session", "admin_account"},
		"a guard error":                        {"nobody", "secret_retarget"},
		"a guard error with a typed nil first": {"typed nil", "secret_retarget"},
		"a guard code off the union":           {"stray code", "secret_retarget"},
		"a guard code only the binder answers": {"binder code", "secret_retarget"},
	} {
		t.Run(name, func(t *testing.T) {
			pc := newPersonCase(t, httpwire.WithLogger(slog.New(&logSink{})))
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
		})
	}
}

// A Person answer that is a refusal the binder issued for the request is
// sent as that refusal, whatever the guard set on it, with the reason of
// the action it was issued for.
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
			pc := newPersonCase(t, httpwire.WithLogger(slog.New(sink)))
			pc.action = "secret_retarget"
			rec := answer(pc.api, request(http.MethodPost, "/api/settings/change", "", "Principal", tc.principal))
			if env := envelopeOf(t, rec); rec.Code != tc.status || env.Code != tc.code || env.Reason != tc.reason || env.Message != tc.message {
				t.Errorf("answered %d %s, want %d %s reason %q message %q", rec.Code, rec.Body, tc.status, tc.code, tc.reason, tc.message)
			}
			if sink.has("ERROR") {
				t.Errorf("logged %q, want no ERROR line", sink.all())
			}
		})
	}
}

// A PersonOnly row's Person refusal, written before the row's decode, may
// hold a field whose code is in the row's union.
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

// An owner's Answer returning RequirePerson's refusal is judged by the
// answer the binder issued: with the entry's code it answers the binder's
// copy, whatever the Answer set on it, its Code included, and with another
// code it answers internal_error, logged, though the Answer recoded it to
// the entry's.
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
		"an issued code of the entry":           {"stale session", code, http.StatusForbidden, code, "sign in again", false},
		"an issued code of the entry, recoded":  {"stale session", "job_running", http.StatusForbidden, code, "sign in again", false},
		"an issued code another than the entry": {"key", code, http.StatusInternalServerError, "internal_error", "", true},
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
			if logged := log.has("ERROR", "returned another code", "person_required"); logged != tc.log {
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
	if !sink.has("ERROR", "RequirePerson") {
		t.Errorf("no ERROR line: %q", sink.all())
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
	if !strings.Contains(d, "never by an API key") {
		t.Errorf("PersonOnlyDescription = %q, want it to say no API key reaches the row", d)
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// wantLogged checks sink holds an ERROR line holding want, or none for "".
func wantLogged(t *testing.T, sink *logSink, want string) {
	t.Helper()
	if want == "" && sink.has("ERROR") || want != "" && !sink.has("ERROR", want) {
		t.Errorf("ERROR lines %q, want one holding %q (none for \"\")", sink.all(), want)
	}
}
