package httpwire_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
)

// The TS half's TRANSPORT_FIXTURE is held to this file, so every header a
// transport sends from it is one this package's parse accepts.
const transportFile = "web/testdata/transport.json"

type transportFixture struct {
	WireVersion string `json:"wireVersion"`
	ErrorCodes  map[string]struct {
		Remediation string `json:"remediation"`
		Status      int    `json:"status"`
		NoEffect    bool   `json:"noEffect"`
		PreLookup   bool   `json:"preLookup"`
	} `json:"errorCodes"`
	Rows []struct {
		Name   string   `json:"name"`
		Method string   `json:"method"`
		Codes  []string `json:"codes"`
		Public bool     `json:"public"`
	} `json:"rows"`
	Cases []transportCase `json:"cases"`
}

type transportAnswer struct {
	Answer       *transportAnswer   `json:"answer"`
	Headers      map[string]*string `json:"headers"`
	RetryAfterMS *int64             `json:"retryAfterMs"`
	Upstream     *httpwire.Upstream `json:"upstream"`
	AccountHint  *string            `json:"accountHint"`
	Kind         string             `json:"kind"`
	Code         string             `json:"code"`
	Body         string             `json:"body"`
	Data         json.RawMessage    `json:"data"`
	Detail       json.RawMessage    `json:"detail"`
	Status       int                `json:"status"`
	Base64       bool               `json:"base64"`
	Replay       bool               `json:"replay"`
}

// transportShape is a spec answer's body shape and, for bytes, its types.
type transportShape struct {
	Body  string   `json:"body"`
	Types []string `json:"types"`
}

// acceptOf is the Accept client-contract rule 1 has the transport set:
// each success's media type once, in status order, then application/json,
// which every refusal is (RFC 9110 section 12.5.1).
func acceptOf(answers map[string]transportShape) string {
	var types []string
	for _, status := range slices.Sorted(maps.Keys(answers)) {
		switch a := answers[status]; a.Body {
		case "json":
			types = append(types, "application/json")
		case "bytes":
			types = append(types, a.Types...)
		}
	}
	types = append(types, "application/json")
	var out []string
	for _, t := range types {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return strings.Join(out, ", ")
}

// keepsWire reports whether the answer carries the fixture's own Wire-Version,
// as the fake writes it, rather than one a case overrides or removes.
func (a *transportAnswer) keepsWire() bool {
	_, ok := a.Headers["Wire-Version"]
	return !ok
}

type transportCase struct {
	Name string `json:"name"`
	Spec struct {
		Headers map[string]string `json:"headers"`
		Body    *struct {
			Kind  string          `json:"kind"`
			Value json.RawMessage `json:"value"`
		} `json:"body"`
		Answers   map[string]transportShape `json:"answers"`
		Method    string                    `json:"method"`
		Operation string                    `json:"operation"`
		Codes     []string                  `json:"codes"`
		NoEffect  []string                  `json:"noEffect"`
		PreLookup []string                  `json:"preLookup"`
		Replay    *struct {
			Tag      *bool `json:"tag"`
			WindowMs *int  `json:"windowMs"`
		} `json:"replay"`
	} `json:"spec"`
	Key  *string `json:"key"`
	Opts *struct {
		Account *struct {
			Expect *string `json:"expect"`
		} `json:"account"`
	} `json:"opts"`
	Exchanges []struct {
		Account *string         `json:"account"`
		Answer  transportAnswer `json:"answer"`
		Request struct {
			Headers map[string]string `json:"headers"`
			Method  string            `json:"method"`
			Path    string            `json:"path"`
		} `json:"request"`
	} `json:"exchanges"`
	Hint *string `json:"hint"`
	Want struct {
		Sent       *bool  `json:"sent"`
		MayHaveRun *bool  `json:"mayHaveRun"`
		Failure    string `json:"failure"`
		Code       string `json:"code"`
		Status     int    `json:"status"`
		OK         bool   `json:"ok"`
		NoEffect   bool   `json:"noEffect"`
		PreLookup  bool   `json:"preLookup"`
	} `json:"want"`
}

// expect is the call's opts.expect, nil when it names no account.
func (c *transportCase) expect() *string {
	if c.Opts == nil || c.Opts.Account == nil {
		return nil
	}
	return c.Opts.Account.Expect
}

// expectsOwn reports a request whose Account-Expect names the account the
// server answers it under, which the binder admits; an account_mismatch to
// it is the handler's.
func (c *transportCase) expectsOwn() bool {
	x := c.Exchanges[len(c.Exchanges)-1]
	return x.Request.Headers["Account-Expect"] == c.wantHint(false)
}

// wantHint is the Account-Hint, as an sf-string, the server answers the
// last exchange with: the hint a sign-in names, else its own session's,
// and on a Public row, which reads no account, none ("").
func (c *transportCase) wantHint(public bool) string {
	x := c.Exchanges[len(c.Exchanges)-1]
	hint := x.Account
	if public {
		hint = nil
	}
	if a := c.last(); a.AccountHint != nil {
		hint = a.AccountHint
	}
	switch {
	case public && hint == nil:
		return ""
	case hint == nil:
		return `""`
	}
	return `"` + *hint + `"`
}

// last is the answer the case's result comes from, a delay's own answer.
func (c *transportCase) last() *transportAnswer {
	if len(c.Exchanges) == 0 {
		return nil
	}
	a := &c.Exchanges[len(c.Exchanges)-1].Answer
	for a.Kind == "delay" && a.Answer != nil {
		a = a.Answer
	}
	return a
}

// A generated descriptor carries replay by its row's ResendOf, so each case a
// transport may send carries the same.
func TestTransportFixtureReplayIsItsRows(t *testing.T) {
	f, _ := readTransport(t)
	want := map[string]httpwire.Resend{}
	table := transportTable(t)
	for i := range table.Endpoints {
		want[table.Endpoints[i].Name] = httpwire.ResendOf(&table.Endpoints[i])
	}
	for _, c := range f.Cases {
		if c.Want.Failure == "invalid" {
			continue
		}
		got := httpwire.ResendNever
		if r := c.Spec.Replay; r != nil {
			switch {
			case r.WindowMs != nil && r.Tag == nil:
				got = httpwire.ResendKey
			case r.Tag != nil && *r.Tag && r.WindowMs == nil:
				got = httpwire.ResendTag
			}
		}
		if got != want[c.Spec.Operation] {
			t.Errorf("%s: the spec is sent again by %s, its row by %s", c.Name, got, want[c.Spec.Operation])
		}
	}
}

// Expected values from docs/concepts/resend.md: a write did nothing only if
// it was never sent, or was refused with a code that ran nothing.
func TestTransportFixtureMayHaveRun(t *testing.T) {
	f, _ := readTransport(t)
	for _, c := range f.Cases {
		w := c.Want
		if w.OK {
			if w.MayHaveRun != nil {
				t.Errorf("%s: a success says nothing of mayHaveRun", c.Name)
			}
			continue
		}
		read := c.Spec.Method == http.MethodGet || c.Spec.Method == http.MethodHead
		refused := w.Failure == "http" && w.NoEffect && w.Code != "idempotency_in_flight"
		want := !read && len(c.Exchanges) > 0 && !refused
		if w.MayHaveRun == nil || *w.MayHaveRun != want {
			t.Errorf("%s: mayHaveRun %v, want %v", c.Name, w.MayHaveRun, want)
		}
	}
}

func TestTransportFixtureHeadersParse(t *testing.T) {
	f, _ := readTransport(t)
	methods := map[string]string{}
	for _, r := range f.Rows {
		methods[r.Name] = r.Method
	}
	for _, c := range f.Cases {
		method, ok := methods[c.Spec.Operation]
		// A synthesized HEAD descriptor reads its GET row (RFC 9110 section 9.3.2).
		if c.Spec.Method == http.MethodHead && method == http.MethodGet {
			method = http.MethodHead
		}
		if !ok || c.Spec.Method != method {
			t.Errorf("%s: spec %s %q, the fixture's row is %q", c.Name, c.Spec.Method, c.Spec.Operation, method)
			continue
		}
		if len(c.Exchanges) == 0 && c.Want.Failure != "invalid" && (c.Want.Sent == nil || *c.Want.Sent) {
			t.Errorf("%s: a case that sends nothing wants invalid or sent false, got %+v", c.Name, c.Want)
		}
		tag, hasTag := c.Spec.Headers["If-Match"]
		for _, x := range c.Exchanges {
			h := x.Request.Headers
			if x.Request.Method != method {
				t.Errorf("%s: request method %s, row's is %s", c.Name, x.Request.Method, method)
			}
			write := method != http.MethodGet && method != http.MethodHead
			if v, ok := h["Wire-Version"]; ok != write || (ok && v != f.WireVersion) {
				t.Errorf("%s: Wire-Version %q (sent %v) on a %s; a write carries %q, a read none", c.Name, v, ok, method, f.WireVersion)
			}
			if got, ok := h["If-Match"]; ok != hasTag || got != tag {
				t.Errorf("%s: If-Match sent %q, the spec's is %q", c.Name, got, tag)
			}
			if _, ok := httpwire.ParseIfMatch(tag); hasTag && !ok {
				t.Errorf("%s: If-Match %q does not parse", c.Name, tag)
			}
			key := c.Key
			if (key != nil) != (h["Idempotency-Key"] != "") {
				t.Errorf("%s: a case's key and an Idempotency-Key header go together", c.Name)
			}
			if key != nil {
				got, ok := httpwire.ParseIdempotencyKey(h["Idempotency-Key"])
				if !ok || got != *key {
					t.Errorf("%s: Idempotency-Key %q parses to %q %v, want the key %q", c.Name, h["Idempotency-Key"], got, ok, *key)
				}
			}
			isJSON := c.Spec.Body != nil && c.Spec.Body.Kind == "json"
			if v, ok := h["Content-Type"]; ok != (c.Spec.Body != nil) || (isJSON && v != "application/json") {
				t.Errorf("%s: Content-Type %q (sent %v); a JSON body goes as application/json, no body with none", c.Name, v, ok)
			}
			// client-contract "The expected account": opts.expect goes as one sf-string.
			want := ""
			if e := c.expect(); e != nil {
				want = `"` + *e + `"`
			}
			if v, ok := h["Account-Expect"]; ok != (want != "") || v != want {
				t.Errorf("%s: Account-Expect %q (sent %v), want opts.expect as the sf-string %q", c.Name, v, ok, want)
			}
			if got, want := h["Accept"], acceptOf(c.Spec.Answers); got != want {
				t.Errorf("%s: Accept %q, want %q: the successes' media types, then application/json", c.Name, got, want)
			}
			for name := range h {
				if !slices.Contains([]string{"Accept", "Content-Type", "Wire-Version", "If-Match", "If-None-Match", "Idempotency-Key", "Account-Expect"}, name) {
					t.Errorf("%s: header %q is not one the transport writes", c.Name, name)
				}
			}
		}
	}
}

func TestTransportFixtureCodesAreTheCatalogs(t *testing.T) {
	f, _ := readTransport(t)
	cat := newCatalog(t, attemptsSpent())
	for code, spec := range f.ErrorCodes {
		got, ok := cat.Lookup(errcode.Code(code))
		if !ok || got.Status != spec.Status || got.Remediation != spec.Remediation {
			t.Errorf("errorCodes[%q] = %d %q, the catalog's is %d %q (%v)", code, spec.Status, spec.Remediation, got.Status, got.Remediation, ok)
		}
		pre := cat.PreLookup(errcode.Code(code))
		if spec.NoEffect != got.NoEffect || spec.PreLookup != pre {
			t.Errorf("errorCodes[%q] flags noEffect %v preLookup %v, the catalog's are %v %v", code, spec.NoEffect, spec.PreLookup, got.NoEffect, pre)
		}
	}
	for _, r := range f.Rows {
		for _, code := range r.Codes {
			if _, ok := f.ErrorCodes[code]; !ok {
				t.Errorf("row %s: code %q has no errorCodes entry", r.Name, code)
			}
		}
		if !slices.IsSorted(r.Codes) {
			t.Errorf("row %s: codes %q are not sorted", r.Name, r.Codes)
		}
	}
	twin, err := httpwire.Derive(described(transportTable(t)), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.Rows {
		ep := row(twin, r.Name)
		if public := ep.Access.Class == httpwire.Public; r.Public != public {
			t.Errorf("row %s: public %v, the Go twin's row is Public %v", r.Name, r.Public, public)
		}
		for _, code := range r.Codes {
			if !slices.Contains(ep.Errors, errcode.Code(code)) {
				t.Errorf("row %s: code %q is outside the Go twin's union %q", r.Name, code, ep.Errors)
			}
		}
	}
	for _, c := range f.Cases {
		var noEffect, preLookup []string
		for _, code := range c.Spec.Codes {
			spec, _ := cat.Lookup(errcode.Code(code))
			if spec.NoEffect {
				noEffect = append(noEffect, code)
			}
			if cat.PreLookup(errcode.Code(code)) {
				preLookup = append(preLookup, code)
			}
		}
		if !slices.Equal(c.Spec.NoEffect, noEffect) || !slices.Equal(c.Spec.PreLookup, preLookup) {
			t.Errorf("%s: spec flags noEffect %q preLookup %q, the catalog's are %q %q", c.Name, c.Spec.NoEffect, c.Spec.PreLookup, noEffect, preLookup)
		}
		if a := c.last(); a != nil && a.Kind == "refuse" {
			spec, ok := f.ErrorCodes[a.Code]
			w := c.Want
			flags, _ := cat.Lookup(errcode.Code(a.Code))
			pre := cat.PreLookup(errcode.Code(a.Code))
			switch {
			case w.Failure == "cancelled" || w.Failure == "timeout":
				// The read stopped in the body, so the code is never read.
			case w.Failure == "unexpected" && !a.keepsWire():
				// An answer under another or no Wire-Version is no evidence of its code.
				if !ok || w.Status != spec.Status {
					t.Errorf("%s: refusing %q wants status %d, the catalog answers %d", c.Name, a.Code, w.Status, spec.Status)
				}
			case !ok || w.Failure != "http" || w.Code != a.Code || w.Status != spec.Status || w.NoEffect != flags.NoEffect || w.PreLookup != pre:
				t.Errorf("%s: refusing %q wants %+v, the catalog answers %d noEffect %v preLookup %v", c.Name, a.Code, w, spec.Status, flags.NoEffect, pre)
			}
		}
	}
	if len(f.ErrorCodes) == 0 {
		t.Fatalf("%s holds no errorCodes", transportFile)
	}
}

// A JSON refusal the client must answer unexpected, under the fixture's own
// Wire-Version, is one the Go DecodeEnvelope refuses too.
func TestTransportFixtureUnexpectedEnvelopesAreRefused(t *testing.T) {
	f, _ := readTransport(t)
	checked := 0
	for _, c := range f.Cases {
		a := c.last()
		if a == nil || a.Kind != "raw" || c.Want.Failure != "unexpected" || a.Status < 400 || a.Status > 599 {
			continue
		}
		if ct, wv := a.Headers["Content-Type"], a.Headers["Wire-Version"]; ct == nil || *ct != "application/json" || wv == nil || *wv != f.WireVersion {
			continue
		}
		body := []byte(a.Body)
		if a.Base64 {
			var err error
			if body, err = base64.StdEncoding.DecodeString(a.Body); err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
		}
		checked++
		if env, err := httpwire.DecodeEnvelope(body); err == nil {
			t.Errorf("%s: wants unexpected, DecodeEnvelope reads %+v", c.Name, env)
		}
	}
	if checked < 3 {
		t.Errorf("%d JSON refusals the client answers unexpected; want at least 3", checked)
	}
}

// A generated client takes its rows' codes from Derive, so a case refusing
// with a code outside its row's union names one the derived row lacks too;
// a code every row may answer would leave the case untested.
func TestTransportFixtureOffUnionCodesAreOffTheDerivedUnion(t *testing.T) {
	f, _ := readTransport(t)
	table := &httpwire.Table{Prefix: "/api", Catalog: newCatalog(t)}
	derived := map[string]*httpwire.Endpoint{
		"users.register": {
			Name: "users.register", Method: http.MethodPost, Path: "/users/register", Summary: "Register a user", Description: "Register a user.",
			Request: reflect.TypeFor[regBody](), Response: reflect.TypeFor[account](), Status: http.StatusCreated,
			Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[account]()}},
			Access:    session, Keyed: true,
		},
	}
	checked := 0
	for _, c := range f.Cases {
		a := c.last()
		if a == nil || a.Kind != "raw" || c.Want.Failure != "refused" {
			continue
		}
		env, err := httpwire.DecodeEnvelope([]byte(a.Body))
		if err != nil || string(env.Code) != c.Want.Code {
			t.Errorf("%s: wants refused %q, its answer decodes to %v %v", c.Name, c.Want.Code, env, err)
			continue
		}
		if _, known := f.ErrorCodes[string(env.Code)]; !known {
			continue
		}
		checked++
		ep, ok := derived[c.Spec.Operation]
		if !ok {
			t.Errorf("%s: row %q has no derived counterpart here", c.Name, c.Spec.Operation)
			continue
		}
		if union := httpwire.Union(table, ep, nil); slices.Contains(union, env.Code) {
			t.Errorf("%s: %q is in the derived union %q, so a generated client answers it as http", c.Name, env.Code, union)
		}
	}
	if checked == 0 {
		t.Errorf("%s holds no case refusing with a catalog code outside its row's union", transportFile)
	}
}

type (
	// N carries the largest integer a JSON number holds exactly
	// (Number.MAX_SAFE_INTEGER), which one case's note answers.
	transportNote struct {
		ID   string `json:"id"`
		Text string `json:"text"`
		Tag  string `json:"tag"`
		N    int64  `json:"n,omitempty"`
	}
	transportNoteBody struct {
		Text string `json:"text"`
	}
	transportRegistration struct {
		Name string `json:"name"`
	}
	transportUser struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	transportNudge struct {
		Kind string `json:"kind"`
	}
	transportHint struct {
		Hint string `json:"hint"`
	}
	transportID struct {
		ID transportIDValue `json:"id"`
	}
	transportIDValue string
	// transportMissing is not_found's detail in the fixture's catalog.
	transportMissing struct {
		ID string `json:"id"`
	}
)

func (transportIDValue) Bytes() (lo, hi int) { return 0, 64 }

// errCommitUnknown is a store's error when a commit's outcome is unknown,
// which an unkeyed write answers as outcome_unknown.
var errCommitUnknown = errors.New("commit outcome unknown")

var transportStore = &httpwire.Owner{
	Name: "notes", Sentinels: map[string]error{"ErrCommitUnknown": errCommitUnknown},
	Codes: []httpwire.OwnerCode{{Err: errCommitUnknown, Code: "outcome_unknown"}},
}

// transportTable is the Go table of the fixture's rows, as wiregen's
// testdata/transport declares them, with files.get and session.change
// beside them and the notes rows reaching store_unavailable through their
// store's owner; its catalog adds the guard's codes to NewCatalog's.
// transportAccess admits a session or a key holding scope, so a case's
// request runs as its exchange's account or, naming none, as a key.
func transportAccess(scope string) httpwire.Access {
	return httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: scope}
}

func transportTable(t *testing.T) *httpwire.Table {
	t.Helper()
	return &httpwire.Table{
		Prefix: "/api", Catalog: fixtureCatalog(t, attemptsSpent()), Schemes: append(fixtureSchemes(), keyScheme),
		Endpoints: []httpwire.Endpoint{
			{
				Name: "notes.get", Method: http.MethodGet, Path: "/notes/{id}", Summary: "Read a note", Description: "Reads one note.",
				Params: reflect.TypeFor[transportID](), Response: reflect.TypeFor[transportNote](), Access: transportAccess("read"),
				Owners: []*httpwire.Owner{storeOwner()},
			},
			{
				Name: "notes.save", Method: http.MethodPut, Path: "/notes/{id}", Summary: "Save a note", Description: "Saves a note read at its tag.",
				Params: reflect.TypeFor[transportID](), Request: reflect.TypeFor[transportNoteBody](), Response: reflect.TypeFor[transportNote](),
				Access: transportAccess("write"), IfMatch: true, Owners: []*httpwire.Owner{transportStore, storeOwner()},
			},
			{
				Name: "users.register", Method: http.MethodPost, Path: "/users/register", Summary: "Register", Description: "Registers a user, or answers the one a resend registered.",
				Request: reflect.TypeFor[transportRegistration](), Response: reflect.TypeFor[transportUser](), Status: http.StatusCreated,
				Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[transportUser]()}},
				Access:    httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"key"}, Scope: "write"}, Keyed: true,
			},
			{
				Name: "events.wait", Method: http.MethodGet, Path: "/events/wait", Summary: "Wait", Description: "Waits for a change, or answers none.",
				Response: reflect.TypeFor[transportNudge](), Successes: []httpwire.Success{{Status: http.StatusNoContent}}, Access: public, Held: true,
			},
			{
				Name: "session.change", Method: http.MethodPost, Path: "/session/change", Summary: "Change the session", Description: "Signs in or out as the named account.",
				Request: reflect.TypeFor[transportHint](), Kind: httpwire.Raw, ContentTypes: []string{"application/json"}, Access: public, SetsCredential: true, Codes: []errcode.Code{"attempts_spent"},
			},
			{
				Name: "files.get", Method: http.MethodGet, Path: "/files/{id}", Summary: "Read a file", Description: "Reads a file.",
				Params: reflect.TypeFor[transportID](), Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: public, Conditional: true,
			},
		},
	}
}

// transportGuard signs the request in as the exchange's account.
type transportGuard struct {
	fixtureGuard
	account *string
}

// Admit admits a request on a row that is not Public by the row's first
// scheme, as the exchange's account's session, or as a key when the
// exchange names no account.
func (g transportGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	switch {
	case a.Class == httpwire.Public:
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	case g.account == nil || *g.account == "":
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal("k:transport", nil), a.Schemes[0])
	}
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:transport", *g.account, nil), a.Schemes[0])
}

// transportFileTag is the ETag the Conditional files.get row answers.
const transportFileTag = `"v1"`

// binderCodes are the refusals the binder writes from the request alone;
// the server below causes each, and its handlers return every other code.
var binderCodes = []string{"wire_mismatch", "bad_body", "idempotency_key_reused", "idempotency_in_flight"}

// transportServer answers the case in a through the Go binder.
type transportServer struct {
	a       *transportAnswer
	account *string
	store   *memStore
	cat     *httpwire.Catalog
	held    chan struct{} // set: users.register waits on it
	running chan struct{}
	runs    int // users.register's handler runs
}

func (s *transportServer) refusal() *httpwire.Error {
	if s.a.Kind != "refuse" {
		return nil
	}
	e := &httpwire.Error{Code: errcode.Code(s.a.Code), Upstream: s.a.Upstream}
	if s.a.RetryAfterMS != nil {
		e.RetryAfter = time.Duration(*s.a.RetryAfterMS) * time.Millisecond
	}
	if len(s.a.Detail) > 0 {
		var d transportMissing
		if err := json.Unmarshal(s.a.Detail, &d); err != nil {
			return &httpwire.Error{Code: "internal_error"}
		}
		e.Detail = d
	}
	return e
}

func transportData[T any](s *transportServer) (T, error) {
	var v T
	if err := s.refusal(); err != nil {
		return v, err
	}
	if len(s.a.Data) > 0 {
		if err := json.Unmarshal(s.a.Data, &v); err != nil {
			return v, err
		}
	}
	return v, nil
}

func transportStatus[T any](s *transportServer) (httpwire.Status[T], error) {
	v, err := transportData[T](s)
	return httpwire.Answer(s.a.Status, v), err
}

func (s *transportServer) bindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("notes.get", func(context.Context, httpwire.Call[transportID, noQ, noB, noH]) (transportNote, error) {
			return transportData[transportNote](s)
		}),
		httpwire.Bind("notes.save", func(context.Context, httpwire.Call[transportID, noQ, transportNoteBody, noH]) (transportNote, error) {
			return transportData[transportNote](s)
		}),
		httpwire.Bind("users.register", func(ctx context.Context, _ httpwire.Call[noP, noQ, transportRegistration, noH]) (httpwire.Status[transportUser], error) {
			s.runs++
			if s.held != nil {
				close(s.running)
				<-s.held
			}
			v, err := transportStatus[transportUser](s)
			return keepJSON(ctx, s.store, v, err)
		}),
		httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[transportNudge], error) {
			return transportStatus[transportNudge](s)
		}),
		httpwire.BindProducer("session.change", func(w http.ResponseWriter, r *http.Request, _ httpwire.Call[noP, noQ, transportHint, noH]) error {
			if e := s.refusal(); e != nil {
				s.cat.WriteError(w, r, e)
				return nil
			}
			v, err := transportData[transportHint](s)
			if err != nil {
				return err
			}
			if s.a.AccountHint != nil {
				httpwire.SetAccountHint(r.Context(), *s.a.AccountHint)
			}
			w.Header().Set("Content-Type", "application/json")
			return json.NewEncoder(w).Encode(v)
		}),
		httpwire.BindProducer("files.get", func(w http.ResponseWriter, r *http.Request, _ httpwire.Call[transportID, noQ, noB, noH]) error {
			if e := s.refusal(); e != nil {
				s.cat.WriteError(w, r, e)
				return nil
			}
			w.Header().Set("ETag", transportFileTag)
			if r.Header.Get("If-None-Match") == transportFileTag {
				w.WriteHeader(http.StatusNotModified)
				return nil
			}
			w.Header().Set("Content-Type", "text/plain")
			_, err := w.Write(s.a.Data)
			return err
		}),
	}
}

func transportAPI(t *testing.T, s *transportServer) (*httpwire.API, string) {
	t.Helper()
	doc, err := os.ReadFile("testdata/openapi/transport.json")
	if err != nil {
		t.Fatal(err)
	}
	s.store = newMemStore()
	table := transportTable(t)
	nf, _ := builtins.Lookup("not_found")
	table.Catalog = fixtureCatalog(t, attemptsSpent(), map[errcode.Code]httpwire.Spec{"not_found": builtinSpec("not_found", nf.Remediation, reflect.TypeFor[transportMissing]())})
	s.cat = table.Catalog
	api, err := httpwire.New(described(table), s.bindings(),
		httpwire.WithSchema(doc), httpwire.WithGuard(transportGuard{account: s.account}),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:transport" }),
		httpwire.WithSealer(sealed.New([32]byte{1})),
		httpwire.WithKeyRate(fixtureLimiter(t)),
		httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: s.store}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api, "1.0"
}

// sendCase sends the case's request with the document's Wire-Version in
// place of the fixture's, except where the answer is the binder's
// wire_mismatch, and the spec's body (or body in place of it). A budget
// above zero is its server's WriteTimeout, the time a join waits.
func sendCase(api http.Handler, c *transportCase, version string, body []byte, budget time.Duration) *httptest.ResponseRecorder {
	q := c.Exchanges[0].Request
	if body == nil && c.Spec.Body != nil {
		body = c.Spec.Body.Value
	}
	r := gatedRequest(q.Method, q.Path, bytes.NewReader(body))
	for k, v := range q.Headers {
		if k == "Wire-Version" && c.last().Code != "wire_mismatch" {
			v = version
		}
		r.Header.Set(k, v)
	}
	if budget > 0 {
		r = r.WithContext(context.WithValue(r.Context(), http.ServerContextKey, &http.Server{WriteTimeout: budget}))
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, r)
	return rec
}

// serveTransport answers c from the Go binder, first causing the state a
// binder refusal of c's answer comes from.
func serveTransport(t *testing.T, c *transportCase) (*httptest.ResponseRecorder, string) {
	t.Helper()
	a := c.last()
	s := &transportServer{a: a, account: c.Exchanges[len(c.Exchanges)-1].Account}
	if slices.Contains(binderCodes, a.Code) || a.Code == "account_mismatch" && !c.expectsOwn() {
		s.a = &transportAnswer{Kind: "answer", Status: http.StatusCreated, Data: json.RawMessage(`{"id":"u0","name":"first"}`)}
	}
	api, version := transportAPI(t, s)
	if a.Replay {
		// The first run's answer is lost: the resend below is the one the client reads.
		if rec := sendCase(api, c, version, nil, 0); rec.Code != a.Status {
			t.Fatalf("the first run under the key = %d %s", rec.Code, rec.Body)
		}
		s.a = &transportAnswer{Kind: "refuse", Code: "internal_error"}
		defer func() {
			if s.runs != 1 {
				t.Errorf("the handler ran %d times, want once: a resend replays", s.runs)
			}
		}()
	}
	switch a.Code {
	case "bad_body":
		return sendCase(api, c, version, []byte(`{`), 0), version
	case "idempotency_key_reused":
		if rec := sendCase(api, c, version, []byte(`{"name":"first"}`), 0); rec.Code != http.StatusCreated {
			t.Fatalf("the first run under the key = %d %s", rec.Code, rec.Body)
		}
	case "idempotency_in_flight":
		s.held, s.running = make(chan struct{}), make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			sendCase(api, c, version, nil, 0)
		}()
		<-s.running
		defer func() { close(s.held); <-done }()
		return sendCase(api, c, version, nil, 50*time.Millisecond), version
	}
	return sendCase(api, c, version, nil, 0), version
}

// notServed are the fixture's refusals the binder this file runs never
// writes, each with why; a client still meets each from another writer.
var notServed = map[string]string{
	"retry_after_ms wins over Retry-After":                             "the binder writes Retry-After as retry_after_ms rounded up, where the case overlays another",
	"account_mismatch naming the request's own account is http":        "the binder answers an Account-Expect naming the request's own account",
	"a refusal written before the principal is resolved names no hint": "a listener writer's rate_limited comes before admission, and this file runs the binder alone",
}

// Every answer a server writes in the fixture is one the Go binder writes
// for the same request: its status, one Wire-Version, its media type, its
// body or envelope, and its code's flags. A case's header overrides are the
// fixture's own, laid over the server's answer, so they are not compared.
func TestTransportFixtureAnswersAreTheBinders(t *testing.T) {
	f, _ := readTransport(t)
	if _, ok := httpwire.ParseAPIVersion(f.WireVersion); !ok {
		t.Fatalf("the fixture's wireVersion %q is not a Wire-Version", f.WireVersion)
	}
	cat := newCatalog(t, attemptsSpent())
	served, skipped := 0, map[string]bool{}
	for i := range f.Cases {
		c := &f.Cases[i]
		a := c.last()
		if a == nil || (a.Kind != "answer" && a.Kind != "refuse") {
			continue
		}
		if _, ok := notServed[c.Name]; ok {
			if a.Kind != "refuse" {
				t.Errorf("%s is listed as not served, but its answer is no refusal", c.Name)
			}
			skipped[c.Name] = true
			continue
		}
		served++
		t.Run(c.Name, func(t *testing.T) {
			rec, version := serveTransport(t, c)
			status := a.Status
			if a.Kind == "refuse" {
				status = f.ErrorCodes[a.Code].Status
			}
			if rec.Code != status {
				t.Fatalf("the binder answered %d %s, the fixture's answer is %d", rec.Code, rec.Body, status)
			}
			if vs := rec.Header().Values("Wire-Version"); len(vs) != 1 || vs[0] != version {
				t.Errorf("Wire-Version %q, want the document's %q once", vs, version)
			}
			if _, overlaid := a.Headers["Account-Hint"]; !overlaid {
				public := row(transportTable(t), c.Spec.Operation).Access.Class == httpwire.Public
				got, want := rec.Header().Values("Account-Hint"), c.wantHint(public)
				switch {
				case want == "" && got != nil:
					t.Errorf("Account-Hint %q on a Public row, want none", got)
				case want != "" && (len(got) != 1 || got[0] != want):
					t.Errorf("Account-Hint %q, want %s once", got, want)
				}
				if got := rec.Header().Get("Account-Hint"); c.Hint != nil && got != `"`+*c.Hint+`"` {
					t.Errorf("Account-Hint %q, the case's hint is %q", got, *c.Hint)
				}
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control %q, the fake's is no-store", got)
			}
			head := c.Spec.Method == http.MethodHead
			media, _, _ := mime.ParseMediaType(rec.Header().Get("Content-Type"))
			switch {
			case a.Kind == "refuse":
				if media != "application/json" {
					t.Errorf("a refusal's media type is %q, the fake's is application/json", media)
				}
				env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
				if err != nil || string(env.Code) != a.Code {
					t.Fatalf("the envelope %s decodes to %v %v, want code %q", rec.Body, env.Code, err, a.Code)
				}
				var wantMS int64
				if a.RetryAfterMS != nil {
					wantMS = *a.RetryAfterMS
				}
				// A binder code's wait is the binder's own, such as an in-flight key's time left.
				if slices.Contains(binderCodes, a.Code) && (env.RetryAfterMS > 0) == (wantMS > 0) {
					wantMS = env.RetryAfterMS
				}
				if env.RetryAfterMS != wantMS {
					t.Errorf("retry_after_ms %d, the fixture's answer names %d", env.RetryAfterMS, wantMS)
				}
				// RFC 9110 section 10.2.3 delay-seconds: the wait in whole seconds, rounded up.
				wantRetry := ""
				if wantMS > 0 {
					wantRetry = strconv.FormatInt(int64(math.Ceil(float64(wantMS)/1000)), 10)
				}
				if _, overlaid := a.Headers["Retry-After"]; !overlaid && rec.Header().Get("Retry-After") != wantRetry {
					t.Errorf("Retry-After %q, the fake writes %q", rec.Header().Get("Retry-After"), wantRetry)
				}
				if !reflect.DeepEqual(env.Upstream, a.Upstream) {
					t.Errorf("upstream %+v, the fixture's answer names %+v", env.Upstream, a.Upstream)
				}
				var gotDetail, wantDetail any
				_ = json.Unmarshal(env.Detail, &gotDetail)
				_ = json.Unmarshal(a.Detail, &wantDetail)
				if !reflect.DeepEqual(gotDetail, wantDetail) {
					t.Errorf("detail %s, the fixture's answer names %s", env.Detail, a.Detail)
				}
				spec, _ := cat.Lookup(env.Code)
				pre := cat.PreLookup(env.Code)
				if c.Want.Failure == "http" && (c.Want.NoEffect != spec.NoEffect || c.Want.PreLookup != pre) {
					t.Errorf("wants noEffect %v preLookup %v, the catalog's are %v %v", c.Want.NoEffect, c.Want.PreLookup, spec.NoEffect, pre)
				}
			case head:
				// net/http drops a HEAD answer's body (RFC 9110 section 9.3.2); its headers are the GET's.
				if media != "application/json" {
					t.Errorf("a HEAD answer's media type is %q, its GET's is application/json", media)
				}
			case len(a.Data) == 0:
				if rec.Body.Len() != 0 || media != "" {
					t.Errorf("a bodiless answer wrote %q as %q", rec.Body, media)
				}
			default:
				if media != "application/json" {
					t.Errorf("a JSON answer's media type is %q, the fake's is application/json", media)
				}
				var got, want any
				if json.Unmarshal(rec.Body.Bytes(), &got) != nil || json.Unmarshal(a.Data, &want) != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("the binder wrote %s, the fixture's data is %s", strings.TrimSpace(rec.Body.String()), a.Data)
				}
			}
		})
	}
	if served == 0 {
		t.Fatalf("%s holds no answer a server writes", transportFile)
	}
	for name := range notServed {
		if !skipped[name] {
			t.Errorf("notServed names %q, which is no case of %s", name, transportFile)
		}
	}
}

// The fixture's Public conditional read is a Raw GET the binder serves as
// Conditional: its 200 carries the validator, and a request naming it
// answers 304 with no body (RFC 9110 section 13.1.2).
func TestTransportConditionalReadIsTheBinders(t *testing.T) {
	s := &transportServer{a: &transportAnswer{Kind: "answer", Status: http.StatusOK, Data: json.RawMessage(`"hello"`)}}
	api, version := transportAPI(t, s)
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, gatedRequest(http.MethodGet, "/api/files/f1", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("ETag") != transportFileTag {
		t.Fatalf("GET = %d with ETag %q, want 200 with %s", rec.Code, rec.Header().Get("ETag"), transportFileTag)
	}
	r := gatedRequest(http.MethodGet, "/api/files/f1", nil)
	r.Header.Set("If-None-Match", transportFileTag)
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("Wire-Version") != version {
		t.Errorf("GET with If-None-Match = %d %q Wire-Version %q, want 304, no body, %s", rec.Code, rec.Body, rec.Header().Get("Wire-Version"), version)
	}
}
