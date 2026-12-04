package httpwire_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// The TS half's TRANSPORT_FIXTURE is held to this file, so every header a
// transport sends from it is one this package's parse accepts.
const transportFile = "web/testdata/transport.json"

type transportFixture struct {
	WireVersion string `json:"wireVersion"`
	ErrorCodes  map[string]struct {
		Status      int    `json:"status"`
		Remediation string `json:"remediation"`
	} `json:"errorCodes"`
	Rows []struct {
		Name   string   `json:"name"`
		Method string   `json:"method"`
		Codes  []string `json:"codes"`
	} `json:"rows"`
	Cases []transportCase `json:"cases"`
}

type transportAnswer struct {
	Then    *transportAnswer   `json:"then"`
	Headers map[string]*string `json:"headers"`
	Kind    string             `json:"kind"`
	Code    string             `json:"code"`
	Body    string             `json:"body"`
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
			Kind string `json:"kind"`
		} `json:"body"`
		Replay    *struct{} `json:"replay"`
		Method    string    `json:"method"`
		Operation string    `json:"operation"`
		Codes     []string  `json:"codes"`
		NoEffect  []string  `json:"noEffect"`
		PreLookup []string  `json:"preLookup"`
	} `json:"spec"`
	Opts *struct {
		Key *string `json:"key"`
	} `json:"opts"`
	Exchanges []struct {
		Answer  transportAnswer `json:"answer"`
		Request struct {
			Headers map[string]string `json:"headers"`
			Method  string            `json:"method"`
		} `json:"request"`
	} `json:"exchanges"`
	Want struct {
		Sent      *bool  `json:"sent"`
		Failure   string `json:"failure"`
		Code      string `json:"code"`
		Status    int    `json:"status"`
		OK        bool   `json:"ok"`
		NoEffect  bool   `json:"noEffect"`
		PreLookup bool   `json:"preLookup"`
	} `json:"want"`
}

func (c *transportCase) key() *string {
	if c.Opts == nil {
		return nil
	}
	return c.Opts.Key
}

// last is the answer the case's result comes from, a delay's own answer.
func (c *transportCase) last() *transportAnswer {
	if len(c.Exchanges) == 0 {
		return nil
	}
	a := &c.Exchanges[len(c.Exchanges)-1].Answer
	for a.Kind == "delay" && a.Then != nil {
		a = a.Then
	}
	return a
}

func TestTransportFixtureHeadersParse(t *testing.T) {
	var f transportFixture
	readCorpus(t, transportFile, &f)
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
			key := c.key()
			if (key != nil) != (h["Idempotency-Key"] != "") {
				t.Errorf("%s: an attempt key and an Idempotency-Key header go together", c.Name)
			}
			if key != nil {
				got, ok := httpwire.ParseIdempotencyKey(h["Idempotency-Key"])
				if !ok || got != *key {
					t.Errorf("%s: Idempotency-Key %q parses to %q %v, want the key %q", c.Name, h["Idempotency-Key"], got, ok, *key)
				}
			}
			json := c.Spec.Body != nil && c.Spec.Body.Kind == "json"
			if v, ok := h["Content-Type"]; ok != (c.Spec.Body != nil) || (json && v != "application/json") {
				t.Errorf("%s: Content-Type %q (sent %v); a JSON body goes as application/json, no body with none", c.Name, v, ok)
			}
			for name := range h {
				if !slices.Contains([]string{"Content-Type", "Wire-Version", "If-Match", "If-None-Match", "Idempotency-Key", "Account-Expect"}, name) {
					t.Errorf("%s: header %q is not one the transport writes", c.Name, name)
				}
			}
		}
	}
}

func TestTransportFixtureCodesAreTheCatalogs(t *testing.T) {
	var f transportFixture
	readCorpus(t, transportFile, &f)
	cat := httpwire.NewCatalog()
	for code, spec := range f.ErrorCodes {
		got, ok := cat.Lookup(httpserver.ErrorCode(code))
		if !ok || got.Status != spec.Status || got.Remediation != spec.Remediation {
			t.Errorf("errorCodes[%q] = %d %q, the catalog's is %d %q (%v)", code, spec.Status, spec.Remediation, got.Status, got.Remediation, ok)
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
	for _, c := range f.Cases {
		var noEffect, preLookup []string
		for _, code := range c.Spec.Codes {
			spec, _ := cat.Lookup(httpserver.ErrorCode(code))
			if spec.NoEffect {
				noEffect = append(noEffect, code)
				if cat.PreLookup(httpserver.ErrorCode(code)) {
					preLookup = append(preLookup, code)
				}
			}
		}
		if !slices.Equal(c.Spec.NoEffect, noEffect) || !slices.Equal(c.Spec.PreLookup, preLookup) {
			t.Errorf("%s: spec flags noEffect %q preLookup %q, the catalog's are %q %q", c.Name, c.Spec.NoEffect, c.Spec.PreLookup, noEffect, preLookup)
		}
		if a := c.last(); a != nil && a.Kind == "refuse" {
			spec, ok := f.ErrorCodes[a.Code]
			w := c.Want
			flags, _ := cat.Lookup(httpserver.ErrorCode(a.Code))
			pre := flags.NoEffect && cat.PreLookup(httpserver.ErrorCode(a.Code))
			switch {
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

// A generated client takes its rows' codes from Derive, so a case refusing
// with a code outside its row's union names one the derived row lacks too;
// a code every row may answer would leave the case untested.
func TestTransportFixtureOffUnionCodesAreOffTheDerivedUnion(t *testing.T) {
	var f transportFixture
	readCorpus(t, transportFile, &f)
	table := &httpwire.Table{Prefix: "/api", Catalog: httpwire.NewCatalog()}
	derived := map[string]*httpwire.Endpoint{
		"users.register": {
			Name: "users.register", Method: http.MethodPost, Path: "/users", Summary: "Register a user", Description: "Register a user.",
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
