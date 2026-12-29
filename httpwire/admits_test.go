package httpwire_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

const (
	hintAda  = "AAAAAAAAAAAAAAAAAAAAAA"
	hintBert = "AQEBAQEBAQEBAQEBAQEBAQ"
)

// doorRow is a row of adapter door, a sign-in library.
func doorRow(name, method, path string, edit ...func(*httpwire.Endpoint)) httpwire.Endpoint {
	ep := httpwire.Endpoint{
		Name: name, Method: method, Path: path, Summary: "Sign in", Description: "Signs in.",
		Response: reflect.TypeFor[toast](), Access: session, Adapter: "door",
	}
	for _, e := range edit {
		e(&ep)
	}
	return ep
}

func signsIn(ep *httpwire.Endpoint) { ep.SetsCredential, ep.Access = true, public }

func redirects(ep *httpwire.Endpoint) {
	ep.Kind, ep.Response, ep.Access = httpwire.Redirect, nil, public
}

// doorUse lists adapter door, whose rows h answers and admits.
func doorUse(h http.HandlerFunc, rows ...httpwire.Endpoint) httpwire.AdapterUse {
	a := &httpwire.Adapter{Name: "door", Areas: []httpwire.Area{{Name: "door", Description: "Signing in and out."}}, Endpoints: rows}
	u := httpwire.AdapterUse{Adapter: a, Admits: true}
	for i := range rows {
		a.Bindings = append(a.Bindings, httpwire.BindHandler(rows[i].Name, h))
		u.Mount = append(u.Mount, rows[i].Name)
	}
	return u
}

// doorTable is one row of the app's, auth.sso, beside adapter door's.
func doorTable(t *testing.T, u httpwire.AdapterUse) *httpwire.Table {
	t.Helper()
	tb := fixtureTable(t)
	tb.Endpoints = []httpwire.Endpoint{*row(tb, "auth.sso"), *row(tb, "events.wait")}
	tb.Areas = slices.DeleteFunc(tb.Areas, func(a httpwire.Area) bool { return a.Name != "auth" && a.Name != "events" })
	tb.Sources, tb.Kinds = nil, nil
	tb.Adapters = []httpwire.AdapterUse{u}
	return tb
}

// countingGuard counts the questions the binder asks it.
type countingGuard struct {
	fixtureGuard
	asked *int
}

func (g countingGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	*g.asked++
	return g.fixtureGuard.Admit(r, row, a, holds)
}

func newDoor(t *testing.T, u httpwire.AdapterUse, more ...httpwire.Option) (api *httpwire.API, asked *int) {
	t.Helper()
	asked = new(int)
	opts := fixtureOptions(t)
	delete(opts, "feed")
	opts["guard"] = httpwire.WithGuard(countingGuard{asked: asked})
	all := []httpwire.Option{}
	for _, o := range opts {
		all = append(all, o)
	}
	fixture := fixtureBindings(nil)
	api, err := httpwire.New(doorTable(t, u), []httpwire.Binding{fixture["auth.sso"], fixture["events.wait"]}, append(all, more...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api, asked
}

func writeToast(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"t1"}`)
}

// A row its adapter admits gets the request whole, whoever sent it, and
// nobody the Guard admitted.
func TestAnAdaptersOwnDoorGetsTheRequestWhole(t *testing.T) {
	var got *http.Request
	var body []byte
	var kind httpwire.ShapeKind
	h := func(w http.ResponseWriter, r *http.Request) {
		got, kind = r, httpwire.PrincipalOf(r.Context()).Kind()
		body, _ = io.ReadAll(r.Body)
		writeToast(w, r)
	}
	big := `{"name":"` + strings.Repeat("x", 100<<10) + `"} {`
	api, asked := newDoor(t, doorUse(h, doorRow("door.revoke", http.MethodPost, "/door/{id}/revoke", func(ep *httpwire.Endpoint) {
		ep.Params = reflect.TypeFor[jobParams]()
	})))
	r := httptest.NewRequest(http.MethodPost, "/api/door/7/revoke?a=1&a=2", strings.NewReader(big))
	r.Header.Set("Cookie", "sid=one; other=two")
	r.Header.Set("Authorization", "Bearer k")
	r.Header.Set("Refuse", "1")
	r.Header.Set("Idempotency-Key", `"k"`)
	r.Header.Set("Account-Expect", `"`+hintAda+`"`)
	rec := answer(api, r)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"id":"t1"}` {
		t.Fatalf("answered %d %s, want the handler's answer", rec.Code, rec.Body)
	}
	if *asked != 0 {
		t.Errorf("the guard was asked %d times, want none", *asked)
	}
	if kind != 0 {
		t.Errorf("the handler ran as a principal of kind %d, want none", kind)
	}
	if string(body) != big || got.PathValue("id") != "7" || got.URL.RawQuery != "a=1&a=2" {
		t.Errorf("the handler read %d bytes, id %q, query %q, want what was sent", len(body), got.PathValue("id"), got.URL.RawQuery)
	}
	for name, want := range map[string]string{
		"Cookie": "sid=one; other=two", "Authorization": "Bearer k", "Idempotency-Key": `"k"`, "Account-Expect": `"` + hintAda + `"`,
	} {
		if got.Header.Get(name) != want {
			t.Errorf("the handler read %s %q, want %q", name, got.Header.Get(name), want)
		}
	}
	h2 := rec.Header()
	if h2.Get("Wire-Version") == "" || h2.Get("X-Request-Id") == "" || h2.Get("Cache-Control") != "no-store" || h2.Values("Account-Hint") != nil {
		t.Errorf("the answer's header is %v, want the binder's fields and no Account-Hint", h2)
	}
}

// The page of one person with the session of another is refused by the
// handler's one question, and the answer names the person signed in.
func TestExpectAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		method, hint string
		sent         string // Account-Expect's lines, split at "|"
		refused      bool
	}{
		"a write of a page signed out":         {http.MethodPost, hintBert, `""`, true},
		"a write that names the account twice": {http.MethodPost, hintBert, `"` + hintBert + `"|"` + hintBert + `"`, true},
		"a write of the page's own account":    {http.MethodPost, hintBert, `"` + hintBert + `"`, false},
		"a write of another account's page":    {http.MethodPost, hintBert, `"` + hintAda + `"`, true},
		"a write that names no account":        {http.MethodPost, hintBert, "", true},
		"a read that names no account":         {http.MethodGet, hintBert, "", false},
		"a read of another account's page":     {http.MethodGet, hintBert, `"` + hintAda + `"`, true},
		"a key's write that names no account":  {http.MethodPost, "", "", false},
		"a key's write that names an account":  {http.MethodPost, "", `"` + hintAda + `"`, true},
	} {
		t.Run(name, func(t *testing.T) {
			acted := false
			u := doorUse(nil, doorRow("door.act", tc.method, "/door/act", func(ep *httpwire.Endpoint) {
				ep.Codes = []errcode.Code{"account_mismatch"}
			}))
			catalog := fixtureCatalog(t)
			u.Adapter.Bindings[0] = httpwire.BindHandler("door.act", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if e := httpwire.ExpectAccount(r, tc.hint); e != nil {
					catalog.WriteError(w, r, e)
					return
				}
				acted = true
				writeToast(w, r)
			}))
			api, _ := newDoor(t, u)
			r := httptest.NewRequest(tc.method, "/api/door/act", nil)
			for line := range strings.SplitSeq(tc.sent, "|") {
				if line != "" {
					r.Header.Add("Account-Expect", line)
				}
			}
			rec := answer(api, r)
			if acted == tc.refused {
				t.Errorf("the handler acted: %v, want %v", acted, !tc.refused)
			}
			if tc.refused && (rec.Code != http.StatusConflict || codeOf(t, rec) != "account_mismatch") {
				t.Errorf("answered %d %s, want 409 account_mismatch", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Account-Hint"); got != `"`+tc.hint+`"` {
				t.Errorf("Account-Hint = %s, want %q", got, tc.hint)
			}
		})
	}
}

// Only a page too old is refused in front, and a browser that calls a row
// by itself is not asked for a page's version.
func TestOnlyAnOutdatedPageIsRefusedBeforeAnAdaptersDoor(t *testing.T) {
	ran := 0
	h := func(w http.ResponseWriter, r *http.Request) {
		ran++
		if r.Method == http.MethodPost {
			writeToast(w, r)
			return
		}
		http.Redirect(w, r, "/", http.StatusFound)
	}
	floor := httpwire.WithClientFloor(httpwire.ClientFloor{
		Below:    func(v string) bool { return v == "1.0.0" },
		Required: func(*http.Request) bool { return true },
		Message:  "install a newer client",
	})
	api, _ := newDoor(t, doorUse(h,
		doorRow("door.enter", http.MethodPost, "/door/enter", signsIn),
		doorRow("door.back", http.MethodGet, "/door/back", redirects, func(ep *httpwire.Endpoint) { ep.SetsCredential = true }),
		doorRow("door.change_password", http.MethodGet, "/.well-known/change-password", redirects),
	), floor)
	version := "1.0"
	for name, tc := range map[string]struct {
		method, path string
		header       []string
		code         errcode.Code
	}{
		"a write for this version":          {http.MethodPost, "/api/door/enter", []string{"Client-Version", "2.0.0", "Wire-Version", version}, ""},
		"a write that names no version":     {http.MethodPost, "/api/door/enter", []string{"Client-Version", "2.0.0"}, ""},
		"a browser that reads a known path": {http.MethodGet, "/.well-known/change-password", nil, ""},
		"a HEAD to a row that signs in":     {http.MethodHead, "/api/door/back", nil, "method_not_allowed"},
		"another method on a redirect row":  {http.MethodPost, "/api/door/back", nil, "upgrade_required"},
		"a write for another wire version":  {http.MethodPost, "/api/door/enter", []string{"Client-Version", "2.0.0", "Wire-Version", "other"}, "wire_mismatch"},
		"a client below the floor":          {http.MethodPost, "/api/door/enter", []string{"Client-Version", "1.0.0"}, "upgrade_required"},
		"a client with no version":          {http.MethodPost, "/api/door/enter", nil, "upgrade_required"},
		"a browser that follows a link":     {http.MethodGet, "/api/door/back", nil, ""},
		"a link of the app's own":           {http.MethodGet, "/api/sso", nil, ""},
		"a client below, on a redirect row": {http.MethodGet, "/api/door/back", []string{"Client-Version", "1.0.0"}, "upgrade_required"},
		"no row at all, with no version":    {http.MethodGet, "/api/door/none", nil, "upgrade_required"},
	} {
		t.Run(name, func(t *testing.T) {
			before := ran
			r := httptest.NewRequest(tc.method, tc.path, nil)
			for i := 0; i < len(tc.header); i += 2 {
				r.Header.Set(tc.header[i], tc.header[i+1])
			}
			rec := answer(api, r)
			if got := codeOf(t, rec); got != tc.code {
				t.Errorf("answered %d %q, want %q", rec.Code, got, tc.code)
			}
			ranNow, runs := ran-before, 0
			if tc.code == "" && tc.path != "/api/sso" {
				runs = 1
			}
			if ranNow != runs {
				t.Errorf("the door's handler ran %d times, want %d", ranNow, runs)
			}
			if tc.code == "" && tc.method == http.MethodGet && (rec.Code != http.StatusFound || rec.Header().Get("Location") == "") {
				t.Errorf("answered %d to %q, want the redirect", rec.Code, rec.Header().Get("Location"))
			}
		})
	}
}

// A door's sign-in names the new person on success alone: one that breaks
// off leaves no cookie and nobody named.
func TestAnAdaptersSignInIsWholeOrNothing(t *testing.T) {
	for name, breaks := range map[string]bool{"signs in": false, "panics after its cookie": true} {
		t.Run(name, func(t *testing.T) {
			api, _ := newDoor(t, doorUse(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Set-Cookie", "sid=new; Path=/; HttpOnly")
				httpwire.SetAccountHint(r.Context(), hintBert)
				writeToast(w, r)
				if breaks {
					panic("audit")
				}
			}, doorRow("door.enter", http.MethodPost, "/door/enter", signsIn)))
			rec := answer(api, httptest.NewRequest(http.MethodPost, "/api/door/enter", nil))
			status, cookie, hint := http.StatusOK, "sid=new; Path=/; HttpOnly", `"`+hintBert+`"`
			if breaks {
				status, cookie, hint = http.StatusInternalServerError, "", ""
			}
			if rec.Code != status || rec.Header().Get("Set-Cookie") != cookie || rec.Header().Get("Account-Hint") != hint {
				t.Errorf("answered %d with cookie %q and hint %q, want %d, %q, %q", rec.Code, rec.Header().Get("Set-Cookie"), rec.Header().Get("Account-Hint"), status, cookie, hint)
			}
		})
	}
}

// The way back from a provider redirects, sets its cookie and names the new
// person in one answer.
func TestAnAdaptersRedirectSignsIn(t *testing.T) {
	api, _ := newDoor(t, doorUse(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "sid=new; Path=/; HttpOnly")
		httpwire.SetAccountHint(r.Context(), hintBert)
		http.Redirect(w, r, "/home", http.StatusFound)
	}, doorRow("door.back", http.MethodGet, "/door/back", redirects, func(ep *httpwire.Endpoint) { ep.SetsCredential = true })))
	rec := answer(api, httptest.NewRequest(http.MethodGet, "/api/door/back", nil))
	h := rec.Header()
	if rec.Code != http.StatusFound || h.Get("Location") != "/home" || h.Get("Set-Cookie") != "sid=new; Path=/; HttpOnly" || h.Get("Account-Hint") != `"`+hintBert+`"` {
		t.Errorf("answered %d with %v, want 302 to /home with the cookie and the new account", rec.Code, h)
	}
}

// Whatever a door wrote before it broke off stays inside, on a row that
// signs nobody in too, and the answer names the person it had found.
func TestNothingOfABrokenDoorGoesOut(t *testing.T) {
	catalog := fixtureCatalog(t)
	api, _ := newDoor(t, doorUse(func(w http.ResponseWriter, r *http.Request) {
		_ = httpwire.ExpectAccount(r, hintBert)
		w.Header().Set("Set-Cookie", "sid=; Max-Age=0")
		catalog.WriteError(w, r, &httpwire.Error{Code: "auth_forbidden", Message: "no"})
		_ = http.NewResponseController(w).Flush()
		panic("audit")
	}, doorRow("door.act", http.MethodPost, "/door/act", func(ep *httpwire.Endpoint) { ep.Codes = []errcode.Code{"auth_forbidden", "account_mismatch"} })))
	rec := answer(api, httptest.NewRequest(http.MethodPost, "/api/door/act", nil))
	if rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_error" || rec.Header().Values("Set-Cookie") != nil {
		t.Errorf("answered %d %s with cookies %q, want 500 internal_error and none", rec.Code, rec.Body, rec.Header().Values("Set-Cookie"))
	}
	if got := rec.Header().Get("Account-Hint"); got != `"`+hintBert+`"` {
		t.Errorf("Account-Hint = %s, want the person the door had found", got)
	}
}

// A list with no cookie has no size limit, and an HTTP/1.0 client never reads
// a broken one as whole.
func TestAnAdaptersLongListGoesOut(t *testing.T) {
	long, breaks := strings.Repeat("x", 3<<20), false
	api, _ := newDoor(t, doorUse(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"`+long+`"}`)
		if breaks {
			panic("store")
		}
	}, doorRow("door.all", http.MethodGet, "/door/all")))
	if rec := answer(api, httptest.NewRequest(http.MethodGet, "/api/door/all", nil)); rec.Code != http.StatusOK || rec.Body.Len() != len(long)+len(`{"id":""}`) {
		t.Errorf("answered %d with %d bytes, want the whole list", rec.Code, rec.Body.Len())
	}
	long, breaks = "x", true
	r := httptest.NewRequest(http.MethodGet, "/api/door/all", nil)
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.0", 1, 0
	if rec := answer(api, r); rec.Code != http.StatusInternalServerError {
		t.Errorf("an HTTP/1.0 client read %d %s of a broken list, want 500", rec.Code, rec.Body)
	}
}

// A door answers each code its row lists, a 401 with its challenge and
// httpwire's own included.
func TestAnAdaptersDoorAnswersItsOwnCodes(t *testing.T) {
	catalog := fixtureCatalog(t)
	for code, status := range map[errcode.Code]int{
		"auth_required": http.StatusUnauthorized, "auth_forbidden": http.StatusForbidden,
		"rate_limited": http.StatusTooManyRequests, "bad_body": http.StatusBadRequest,
	} {
		t.Run(string(code), func(t *testing.T) {
			api, _ := newDoor(t, doorUse(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("WWW-Authenticate", `Cookie realm="door"`)
				w.Header().Set("Set-Cookie", "sid=; Max-Age=0")
				catalog.WriteError(w, r, &httpwire.Error{Code: code, Message: "no"})
			}, doorRow("door.act", http.MethodPost, "/door/act", func(ep *httpwire.Endpoint) { ep.Codes = []errcode.Code{code} })))
			rec := answer(api, httptest.NewRequest(http.MethodPost, "/api/door/act", nil))
			if rec.Code != status || codeOf(t, rec) != code {
				t.Errorf("answered %d %s, want %d %s", rec.Code, rec.Body, status, code)
			}
			if rec.Header().Get("WWW-Authenticate") == "" || rec.Header().Get("Set-Cookie") == "" {
				t.Errorf("the answer lost the door's challenge or cookie: %v", rec.Header())
			}
		})
	}
}

func TestDeriveHoldsAnAdmittedRowToItsAdaptersDoor(t *testing.T) {
	app := httpwire.BindProducer("auth.sso", func(http.ResponseWriter, *http.Request, httpwire.NoParts) error { return nil })
	for name, tc := range map[string]struct {
		edit func(*httpwire.Table, *httpwire.AdapterUse)
		want string // "" derives
	}{
		"as listed": {func(*httpwire.Table, *httpwire.AdapterUse) {}, ""},
		"an adapter that begins to admit by itself": {
			func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Admits = false },
			`adapter "door": its handlers decide themselves who may call its rows, and the table's Guard is not asked; set AdapterUse.Admits to agree`,
		},
		"an adapter that does not admit": {
			func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Endpoints[0].Kind, u.Adapter.Endpoints[0].Response = httpwire.Redirect, nil
				u.Adapter.Bindings[0] = httpwire.BindProducer("door.act", func(http.ResponseWriter, *http.Request, httpwire.NoParts) error { return nil })
			},
			`adapter "door": AdapterUse.Admits is set, and none of its rows is bound with BindHandler, so nobody would decide who may call them`,
		},
		"one row of two": {
			func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Endpoints = append(u.Adapter.Endpoints, doorRow("door.back", http.MethodGet, "/door/back", redirects))
				u.Adapter.Bindings = append(u.Adapter.Bindings, httpwire.BindProducer("door.back", func(http.ResponseWriter, *http.Request, httpwire.NoParts) error { return nil }))
				u.Mount = append(u.Mount, "door.back")
			},
			`adapter "door": BindHandler binds 1 of its 2 rows; an adapter admits all its rows itself or none`,
		},
		"codes of its own": {
			func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Specs = map[errcode.Code]httpwire.Spec{"door_shut": {Status: http.StatusConflict, Remediation: "Wait."}}
			},
			`adapter "door": Specs is set, and its handlers write refusals with a catalog built before Derive folds them in; give its codes to NewCatalog`,
		},
		"a Keyed row": {doorEdit(func(ep *httpwire.Endpoint) { ep.Keyed = true }), "Keyed is set, which the binder acts on"},
		"a Held row":  {doorEdit(func(ep *httpwire.Endpoint) { ep.Held = true }), "Held is set, which the binder acts on"},
		"a Socket row": {doorEdit(func(ep *httpwire.Endpoint) {
			ep.Kind, ep.Method, ep.Request, ep.Response = httpwire.Socket, http.MethodGet, nil, nil
		}), "Kind Socket is set, which the binder acts on"},
		"a Raw row": {doorEdit(func(ep *httpwire.Endpoint) {
			ep.Kind, ep.Response, ep.ContentTypes = httpwire.Raw, nil, []string{"text/plain"}
		}), "Kind Raw is set"},
		"a row under If-Match": {doorEdit(func(ep *httpwire.Endpoint) { ep.IfMatch = true }), "IfMatch is set"},
		"a person-only action": {doorEdit(func(ep *httpwire.Endpoint) { ep.PersonActions = []string{"sign_in_methods"} }), "PersonActions is set"},
		"a row with owners":    {doorEdit(func(ep *httpwire.Endpoint) { ep.Owners = []*httpwire.Owner{jobOwner()} }), "Owners is set"},
		"a header of the guard": {
			func(tb *httpwire.Table, _ *httpwire.AdapterUse) {
				tb.GuardHeaders = []httpwire.GuardHeader{{Name: "X-Acting-As", Description: "Who acts.", Uses: []httpwire.GuardHeaderUse{{Rows: []string{"door.act"}, Kind: httpwire.ShapeSession}}}}
			},
			`names "door.act", whose adapter admits it itself, so the guard never reads it`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := doorUse(writeToast, doorRow("door.act", http.MethodPost, "/door/act"))
			tb := doorTable(t, u)
			tc.edit(tb, &tb.Adapters[0])
			_, err := httpwire.Derive(tb, guardCodes)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Derive: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Derive = %v, want a refusal holding %q", err, tc.want)
			}
		})
	}
	t.Run("the app's own row", func(t *testing.T) {
		tb := fixtureTable(t)
		tb.Endpoints, tb.Schemes, tb.Sources, tb.Kinds, tb.ClientVersion = []httpwire.Endpoint{*row(tb, "auth.sso")}, nil, nil, nil, false
		tb.Areas = slices.DeleteFunc(tb.Areas, func(a httpwire.Area) bool { return a.Name != "auth" })
		if _, err := httpwire.New(tb, []httpwire.Binding{app}, httpwire.WithSchema([]byte("{}"))); err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err := httpwire.New(tb, []httpwire.Binding{httpwire.BindHandler("auth.sso", http.NotFoundHandler())}, httpwire.WithSchema([]byte("{}")))
		if err == nil || !strings.Contains(err.Error(), "BindHandler binds the rows of an adapter that admits them itself") {
			t.Errorf("New = %v, want BindHandler refused on the app's own row", err)
		}
	})
}

func doorEdit(f func(*httpwire.Endpoint)) func(*httpwire.Table, *httpwire.AdapterUse) {
	return func(_ *httpwire.Table, u *httpwire.AdapterUse) { f(&u.Adapter.Endpoints[0]) }
}

// An admitted row's union is what it lists and the binder's few in front,
// and a table of such rows alone needs no guard, key rate or cursor owner.
func TestATableOfAdmittedRowsNeedsNoGuard(t *testing.T) {
	key := httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "admin"}
	u := doorUse(writeToast, doorRow("door.list", http.MethodPost, "/door/list", func(ep *httpwire.Endpoint) {
		ep.Access, ep.Codes = key, []errcode.Code{"auth_required", "invalid_path"}
		ep.Request = reflect.TypeFor[otherBody]()
	}), doorRow("door.enter", http.MethodPost, "/door/enter", signsIn))
	tb := doorTable(t, u)
	tb.Endpoints, tb.Areas, tb.ClientVersion = nil, nil, false
	tb.Schemes = append(tb.Schemes, keyScheme)
	api, err := httpwire.New(tb, nil, httpwire.WithSchema([]byte("{}")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ep := row(api.Table(), "door.list")
	want := append(httpserver.PreRouteCodes(), "auth_required", "invalid_path", "wire_mismatch",
		"internal_error", "internal_not_run", "not_found", "method_not_allowed")
	got := slices.Clone(ep.Errors)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("Errors = %q, want %q", got, want)
	}
	if by := api.Table().AdmittedBy(ep); by != "door" {
		t.Errorf("AdmittedBy = %q, want door", by)
	}
}
