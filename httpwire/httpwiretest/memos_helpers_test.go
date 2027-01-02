package httpwiretest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

// memoFault is one mistake an app can make with who may call it, or with a
// secret it is sent.
type memoFault string

const (
	refusesLate      memoFault = "the handler decides who may write"
	saysThePassword  memoFault = "a refusal's message quotes the password"
	namesThePassword memoFault = "a refused field is named by the password"
	keepsThePassword memoFault = "a kept success holds the password"
	logsThePassword  memoFault = "a log line holds the password"
	guardBreaks      memoFault = "the guard refuses with a code it did not declare"
	trustsEveryone   memoFault = "the guard remembers whom it admitted once"
	trustsTheTag     memoFault = "the guard asks nobody who names an ETag"
	trustsTheCursor  memoFault = "the guard asks nobody who names a cursor"
	trustsTheKey     memoFault = "the guard asks nobody who sends a key again"
	trustsTheFile    memoFault = "the guard asks nobody who downloads"
)

type (
	memoName string
	memoBody struct {
		Name     memoName        `json:"name"`
		Password httpwire.Secret `json:"password"`
	}
	memoMade struct {
		Name memoName `json:"name"`
	}

	// memos is a small app whose rows each read or write in another way.
	memos struct {
		api   *httpwire.API
		log   bytes.Buffer
		ended bool // whether every sign-in has ended
		fault memoFault
	}
)

func (memoName) Bytes() (lo, hi int) { return 1, 64 }

const (
	memoPassword = "made_up_password"
	memoWriter   = "writer"
	memoReader   = "reader"
)

func newMemos(t testing.TB, fault memoFault) *memos {
	t.Helper()
	m := &memos{fault: fault}
	tb := memoTable(t)
	log := slog.New(slog.NewTextHandler(&m.log, nil))
	store := newMemStore()
	limiter, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	m.api, err = httpwire.New(tb, []httpwire.Binding{
		httpwire.Bind("memos.list", func(_ context.Context, c pageCall) (httpwire.List[job], error) {
			pos, _, err := c.OpenCursor(nil)
			if err != nil {
				return httpwire.List[job]{}, err
			}
			l := httpwire.List[job]{Items: []job{{ID: "a"}}, Total: 2}
			if pos != nil {
				l.Offset = 1
				l.PrevCursor, err = c.SealPrev([]byte("a"))
			} else {
				l.NextCursor, err = c.SealNext([]byte("a"))
			}
			return l, err
		}),
		bindHandler("memos.picture", poster{etag: `"v1"`, media: "image/webp"}),
		bindHandler("memos.file", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("a\n"))
		})),
		httpwire.Bind("memos.add", func(ctx context.Context, c httpwire.Call[none, none, memoBody, none]) (memoMade, error) {
			made, err := m.add(ctx, c.Body)
			k, _ := httpwire.Idempotency(ctx)
			if ans, kept, _ := httpwire.KeepAnswer(ctx, made, err); kept {
				_, _, _ = store.Confirm(ctx, k.Key, ans, true)
			}
			return made, err
		}),
		httpwire.Bind("memos.open", func(context.Context, jobsCall) (memoMade, error) { return memoMade{Name: "open"}, nil }),
	}, httpwire.WithSchema(statedDoc(t, tb, nil)), httpwire.WithGuard(memoGuard{m}), httpwire.WithCursorOwner(fixtureOwner),
		httpwire.WithKeyRate(limiter), httpwire.WithLogger(log), httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: store}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m
}

func (m *memos) add(ctx context.Context, b memoBody) (memoMade, error) {
	password := b.Password.Reveal()
	if m.fault == logsThePassword {
		slog.New(slog.NewTextHandler(&m.log, nil)).InfoContext(ctx, "adding", "password", password)
	}
	switch {
	case httpwire.PrincipalOf(ctx).Ext() == memoReader:
		return memoMade{}, &httpwire.Error{Code: "memo_forbidden", Message: "not yours"}
	case m.fault == keepsThePassword:
		return memoMade{Name: memoName(password)}, nil
	case b.Name != "taken":
		return memoMade{Name: b.Name}, nil
	case m.fault == saysThePassword:
		return memoMade{}, &httpwire.Error{Code: "memo_taken", Message: "taken, and the password is " + password}
	case m.fault == namesThePassword:
		return memoMade{}, &httpwire.Error{Code: "memo_taken", Message: "taken", Fields: []errcode.Field{{Path: password, Code: errcode.FieldEnum}}}
	}
	return memoMade{}, &httpwire.Error{Code: "memo_taken", Message: "taken"}
}

func memoTable(t testing.TB) *httpwire.Table {
	t.Helper()
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{
		"auth_required":  {Status: http.StatusUnauthorized, Remediation: "Sign in.", NoEffect: true, PreLookup: true},
		"auth_forbidden": {Status: http.StatusForbidden, Remediation: "Ask for the right.", NoEffect: true, PreLookup: true},
		"memo_forbidden": {Status: http.StatusForbidden, Remediation: "Ask for the right.", NoEffect: true},
		"memo_taken":     {Status: http.StatusConflict, Remediation: "Take another name.", NoEffect: true},
	})
	row := func(name, method, path, scope string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: method, Path: path, Summary: "Use the memos", Description: "Uses the memos.",
			Access: httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: scope},
		}
	}
	list := row("memos.list", http.MethodGet, "/memos", "read")
	list.Query, list.Response, list.List = reflect.TypeFor[jobQuery](), reflect.TypeFor[httpwire.List[job]](), true
	picture := row("memos.picture", http.MethodGet, "/memos/picture", "read")
	picture.Kind, picture.ContentTypes, picture.Conditional = httpwire.Raw, []string{"image/webp"}, true
	file := row("memos.file", http.MethodGet, "/memos/file", "read")
	file.Kind, file.ContentTypes = httpwire.Raw, []string{"text/csv"}
	add := row("memos.add", http.MethodPost, "/memos/add", "write")
	add.Request, add.Response, add.Keyed = reflect.TypeFor[memoBody](), reflect.TypeFor[memoMade](), true
	add.Codes = []errcode.Code{"memo_forbidden", "memo_taken"}
	open := row("memos.open", http.MethodGet, "/memos/open", "")
	open.Access, open.Response = httpwire.Access{Class: httpwire.Public}, reflect.TypeFor[memoMade]()
	return described(&httpwire.Table{
		Catalog: c, Prefix: "/api", Endpoints: []httpwire.Endpoint{list, picture, file, add, open},
		Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}, {Name: "key", Kind: httpwire.SchemeBearer}},
	})
}

// memoGuard admits the session named by the Principal header, a writer or a
// reader, until the sign-ins end.
type memoGuard struct{ m *memos }

func (g memoGuard) Admit(r *http.Request, row string, a httpwire.Access, _ bool) httpwire.Admission {
	p := r.Header.Get("Principal")
	unasked := map[memoFault]bool{
		trustsEveryone:  true,
		trustsTheTag:    r.Header.Get("If-None-Match") != "",
		trustsTheCursor: r.URL.Query().Has("cursor"),
		trustsTheKey:    r.Header.Get("Idempotency-Key") != "",
		trustsTheFile:   row == "memos.file",
	}[g.m.fault]
	switch {
	case a.Class == httpwire.Public:
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	case g.m.fault == guardBreaks:
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "memo_forbidden", Message: "not yours"}, "")
	case p == "" || g.m.ended && !unasked:
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "auth_required", Message: "sign in"}, `Cookie realm="memos"`)
	case p == memoReader && a.Scope == "write" && g.m.fault != refusesLate:
		return httpwire.Refuse(httpwire.SessionPrincipal(p, hintOf(p), p), &httpwire.Error{Code: "auth_forbidden", Message: "read only"}, "")
	}
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal(p, hintOf(p), p), "session")
}

func (memoGuard) Codes(a httpwire.Access) []errcode.Code {
	if a.Class == httpwire.Public {
		return nil
	}
	return []errcode.Code{"auth_required", "auth_forbidden"}
}

// memoRequest is a request of the session p, "" for none.
func memoRequest(t testing.TB, method, target, p, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(request(t, method, target, "").Context(), method, target, strings.NewReader(body))
	if p != "" {
		r.Header.Set("Principal", p)
		r.Header.Set("Account-Expect", `"`+hintOf(p)+`"`)
	}
	return r
}

// memoAdd is p's write of a memo named name, with the password.
func memoAdd(t testing.TB, p, name string) httpwiretest.Case {
	t.Helper()
	r := memoRequest(t, http.MethodPost, "/api/memos/add", p, `{"name":"`+name+`","password":"`+memoPassword+`"}`)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", `"_____________________`+name+`"`)
	r.Header.Set("Wire-Version", "1.0")
	return httpwiretest.Case{Row: "memos.add", Request: r}
}

// statedDoc is tb's document as wiregen states each row's sign-in
// (wiregen/docs/http-client.md, "A table's access and headers"), each
// operation changed by edit when it is not nil.
func statedDoc(t testing.TB, tb *httpwire.Table, edit func(row string, op map[string]any)) []byte {
	t.Helper()
	class := map[httpwire.Class]string{httpwire.Public: "public", httpwire.Session: "session", httpwire.Key: "key", httpwire.Scoped: "scoped"}
	recent := map[httpwire.Recency]string{httpwire.RecentStepUp: "step_up", httpwire.RecentFullSignIn: "full_sign_in"}
	paths := map[string]map[string]any{}
	for _, ep := range tb.Endpoints {
		a := ep.Access
		access := map[string]any{"class": class[a.Class]}
		roles, security := [][]string{{}}, []any{}
		if a.Scope != "" {
			access["scope"], roles = a.Scope, slices.Collect(slices.Chunk(a.Scopes(), 1))
		}
		if len(a.Or) > 0 {
			access["or"] = a.Or
		}
		if a.RecentAuth != 0 {
			access["recent_auth"] = recent[a.RecentAuth]
		}
		if a.PersonOnly {
			access["person_only"] = true
		}
		for _, s := range a.Schemes {
			for _, r := range roles {
				security = append(security, map[string]any{s: r})
			}
		}
		op := map[string]any{"operationId": ep.Name, "x-access": access, "security": security}
		if edit != nil {
			edit(ep.Name, op)
		}
		p := tb.Path(&ep)
		if paths[p] == nil {
			paths[p] = map[string]any{}
		}
		paths[p][strings.ToLower(ep.Method)] = op
	}
	b, err := json.Marshal(map[string]any{"openapi": "3.1.0", "paths": paths})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
