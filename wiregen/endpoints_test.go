package wiregen_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/clash"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/crossref"
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

// requireGenerateError requires generating r to fail with an error naming
// every one of wants.
func requireGenerateError(t *testing.T, r *testRegistry, wants ...string) {
	t.Helper()
	err := r.generate(t.Context(), t.TempDir())
	if err == nil {
		t.Fatalf("Generate() = nil error, want one naming %q", wants)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Generate() error = %q, want it to name %q", err, want)
		}
	}
}

func TestEndpoints_Validation(t *testing.T) {
	item := typ[client.Item]()
	params := typ[client.ItemParams]()
	with := func(e httpwire.Endpoint, fn func(*httpwire.Endpoint)) httpwire.Endpoint {
		fn(&e)
		return e
	}
	cases := []struct {
		name    string
		eps     []httpwire.Endpoint
		wantErr string
	}{
		{"bad method", []httpwire.Endpoint{with(get("x", "/api/x"), func(e *httpwire.Endpoint) { e.Method = "FETCH" })}, "unknown method"},
		{"bad name", []httpwire.Endpoint{get("1x", "/api/x")}, "not a valid, unreserved TS identifier"},
		{"empty name", []httpwire.Endpoint{get("", "/api/x")}, "an endpoint has no Name"},
		{"reserved name", []httpwire.Endpoint{get("delete", "/api/x")}, "not a valid, unreserved TS identifier"},
		{"globalThis name", []httpwire.Endpoint{get("globalThis", "/api/x")}, "not a valid, unreserved TS identifier"},
		{"duplicate name", []httpwire.Endpoint{get("x", "/api/x"), get("x", "/api/y")}, "endpoint name x is registered twice"},
		{"unknown kind", []httpwire.Endpoint{with(get("x", "/api/x"), func(e *httpwire.Endpoint) { e.Kind = 9 })}, "row x has Kind 9, which httpwire does not define"},
		{"relative path", []httpwire.Endpoint{get("x", "api/x")}, "must start with /"},
		{"quote in path", []httpwire.Endpoint{get("x", `/api/"x`)}, "not a URL path character"},
		{"backtick in path", []httpwire.Endpoint{get("x", "/api/`x")}, "not a URL path character"},
		{"non-ASCII path", []httpwire.Endpoint{get("x", "/api/é")}, `"é", which is not a URL path character`},
		{"lone percent", []httpwire.Endpoint{get("x", "/api/%")}, "or a complete pct-encoding"},
		{"short pct-encoding", []httpwire.Endpoint{get("x", "/api/%2")}, "or a complete pct-encoding"},
		{"non-hex pct-encoding", []httpwire.Endpoint{get("x", "/api/%zz")}, "or a complete pct-encoding"},
		{"route by placeholder name", []httpwire.Endpoint{
			with(get("x", "/api/{id}"), func(e *httpwire.Endpoint) { e.Params = params }),
			with(get("y", "/api/{other}"), func(e *httpwire.Endpoint) { e.Params = typ[client.OtherParams]() }),
		}, "differ only in placeholder names"},
		{"path item by placeholder name", []httpwire.Endpoint{
			with(get("x", "/api/{id}"), func(e *httpwire.Endpoint) { e.Params = params }),
			with(get("y", "/api/{other}"), func(e *httpwire.Endpoint) { e.Method, e.Params = "DELETE", typ[client.OtherParams]() }),
		}, "differ only in placeholder names"},
		{"nested placeholder", []httpwire.Endpoint{get("x", "/api/{a{b}}")}, "nested '{'"},
		{"unbalanced open", []httpwire.Endpoint{get("x", "/api/{id")}, "unbalanced '{'"},
		{"unbalanced close", []httpwire.Endpoint{get("x", "/api/id}")}, "unbalanced '}'"},
		{"empty placeholder", []httpwire.Endpoint{get("x", "/api/{}")}, "not a valid identifier"},
		{"duplicate placeholder", []httpwire.Endpoint{with(get("x", "/api/{id}/sub/{id}"), func(e *httpwire.Endpoint) { e.Params = params })}, "duplicate placeholder"},
		{"placeholder without params", []httpwire.Endpoint{get("x", "/api/{id}")}, "Params exactly when its path has placeholders"},
		{"params without placeholder", []httpwire.Endpoint{with(get("x", "/api/x"), func(e *httpwire.Endpoint) { e.Params = params })}, "Params exactly when its path has placeholders"},
		{"get with body", []httpwire.Endpoint{with(get("x", "/api/x"), func(e *httpwire.Endpoint) { e.Request = item })}, "GET and cannot take a Request body"},
		{"raw without content type", []httpwire.Endpoint{with(get("x", "/api/x"), func(e *httpwire.Endpoint) { e.Kind = httpwire.Raw })}, "ContentTypes exactly when it is kind raw"},
		{"json with content type", []httpwire.Endpoint{with(get("x", "/api/x"), func(e *httpwire.Endpoint) { e.ContentTypes = []string{"text/plain"} })}, "ContentTypes exactly when it is kind raw"},
		{"event stream not a get", []httpwire.Endpoint{with(get("x", "/api/x"), func(e *httpwire.Endpoint) { e.Kind, e.Method = httpwire.Stream, "POST" })}, "must be a GET"},
		{"name takes a registered type's name", []httpwire.Endpoint{get("decodeItem", "/api/x")}, "endpoint decodeItem and type github.com/cplieger/go/wiregen/v3/testdata/client.Item both emit the TS identifier decodeItem"},
		{"name takes a client binding", []httpwire.Endpoint{get("qs", "/api/x")}, "qs, which the client module already uses"},
		{"dotted name takes a client binding", []httpwire.Endpoint{get("decode.blob", "/api/x")}, "decodeBlob, which the client module already uses"},
		{"two names collide on their types", []httpwire.Endpoint{get("x", "/api/x"), get("xEndpoint", "/api/y")}, "already uses"},
		{"a name takes another row's field-code type", []httpwire.Endpoint{get("x", "/api/x"), get("XFieldCode", "/api/y")}, "endpoint x emits XFieldCode, which endpoint XFieldCode already uses"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(t, tc.eps...), tc.wantErr)
		})
	}
}

// TestEndpointErrorsValidated: a code is listed once per row; the union
// lists the row's codes in order.
func TestEndpointErrorsValidated(t *testing.T) {
	withErrors := func(codes ...errcode.Code) httpwire.Endpoint {
		e := get("a", "/api/a")
		e.Errors = codes
		return e
	}
	t.Run("listed twice", func(t *testing.T) {
		requireGenerateError(t, newEndpointRegistry(t, withErrors("gone", "gone")), "lists error gone twice")
	})
	t.Run("union lists the codes in order", func(t *testing.T) {
		out := mustGen(t, newEndpointRegistry(t, withErrors("gone", "internal_error")).clientFile)
		for _, want := range []string{
			`const aCodes = ["gone", "internal_error"] as const;`,
			"export type AError = (typeof aCodes)[number];",
			"  codes: aCodes,\n",
			"      codes: aCodes,\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("client missing %q:\n%s", want, out)
			}
		}
	})
}

// TestEndpointFieldCodes: a row's field code is one of errcode's eight or a
// code of the row's union, so its client types the closed set; the eight are httpwire's FieldCodes, in their order.
func TestEndpointFieldCodes(t *testing.T) {
	e := get("a", "/api/a")
	e.Errors = []errcode.Code{"gone"}
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	want := "export type AFieldCode = AError"
	for _, c := range httpwire.FieldCodes() {
		want += ` | "` + string(c) + `"`
	}
	if !strings.Contains(out, want+";\n") {
		t.Errorf("client missing %q:\n%s", want, out)
	}
}

// TestErrorCodeGrammar: a row's code is any code the shared grammar takes
// (errcode's Valid: one or more of a-z, 0-9 and _, in any position), so
// 2fa_required generates; a code outside it never reaches Generate, since
// httpwire's catalog refuses it and a row's code must be in the catalog.
func TestErrorCodeGrammar(t *testing.T) {
	t.Run("a code led by a digit generates", func(t *testing.T) {
		e := get("login", "/api/login")
		e.Errors = []errcode.Code{"2fa_required"}
		out := mustGen(t, newEndpointRegistry(t, e).clientFile)
		if want := `const loginCodes = ["2fa_required"] as const;`; !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	})
	for _, code := range []errcode.Code{"Bad_code", "bad-code"} {
		t.Run(string(code), func(t *testing.T) {
			if _, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{code: {Status: http.StatusBadRequest, Remediation: "Fix it."}}); err == nil {
				t.Fatalf("httpwire's catalog took %q", code)
			}
			e := get("login", "/api/login")
			e.Errors = []errcode.Code{code}
			requireGenerateError(t, newEndpointRegistry(t, e), "login", `"`+string(code)+`"`)
		})
	}
}

// TestQueryTypeArgument: Params and Query structs become the members of one
// typed arguments object, each with its field's JSDoc; only scalar fields may
// cross a URL.
func TestQueryTypeArgument(t *testing.T) {
	t.Run("emits members and the query fold", func(t *testing.T) {
		e := get("listItems", "/api/items/{id}")
		e.Params = typ[client.ItemParams]()
		e.Query = typ[client.ListQuery]()
		r := newEndpointRegistry(t, e)
		r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
		out := mustGen(t, r.clientFile)
		for _, want := range []string{
			"export interface ListItemsArgs {\n  readonly id: string;\n  /** Cursor resumes the list after the item it names. */\n  readonly cursor?: string;\n  readonly kind?: Genre;\n  readonly limit?: number;\n  readonly fresh?: boolean;\n}",
			"const seg0 = args.id;",
			"path: `/api/items/${globalThis.encodeURIComponent(globalThis.String(seg0))}` + qs([[\"cursor\", globalThis.Object.hasOwn(args, \"cursor\") ? args.cursor : undefined], [\"kind\", globalThis.Object.hasOwn(args, \"kind\") ? args.kind : undefined], [\"limit\", globalThis.Object.hasOwn(args, \"limit\") ? args.limit : undefined], [\"fresh\", globalThis.Object.hasOwn(args, \"fresh\") ? args.fresh : undefined]]),",
			"import type { Genre } from \"./types.gen.js\";",
			"export function listItems(args: ListItemsArgs, opts?: ClientOpts)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("client missing %q:\n%s", want, out)
			}
		}
	})
	t.Run("an all-optional query may be omitted", func(t *testing.T) {
		e := get("listItems", "/api/items")
		e.Query = typ[client.ListQuery]()
		out := mustGen(t, newEndpointRegistry(t, e).clientFile)
		if want := "export function listItems(args: ListItemsArgs = {}, opts?: ClientOpts)"; !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	})
	t.Run("a required query field keeps the argument required", func(t *testing.T) {
		e := get("adminUsers", "/api/users")
		e.Query = typ[client.RequiredQuery]()
		out := mustGen(t, newEndpointRegistry(t, e).clientFile)
		for _, want := range []string{"  readonly key: number;", "export function adminUsers(args: AdminUsersArgs, opts?: ClientOpts)"} {
			if !strings.Contains(out, want) {
				t.Errorf("client missing %q:\n%s", want, out)
			}
		}
	})
	refusals := []struct {
		name    string
		mutate  func(*httpwire.Endpoint)
		wantErr string
	}{
		{"struct query field", func(e *httpwire.Endpoint) { e.Query = typ[client.NestedQuery]() }, "Query field NestedQuery.Item is Item"},
		{"optional params field", func(e *httpwire.Endpoint) {
			e.Path, e.Params = "/api/{id}", typ[client.OptionalParams]()
		}, "Params field id is optional"},
		{"params fields differ from placeholders", func(e *httpwire.Endpoint) {
			e.Path, e.Params = "/api/{key}", typ[client.ItemParams]()
		}, "Params fields [id] differ from its path placeholders [key]"},
		{"query field shares a param's name", func(e *httpwire.Endpoint) {
			e.Path, e.Params, e.Query = "/api/{id}", typ[client.ItemParams](), typ[client.ItemParams]()
		}, "argument id from both Params and Query"},
		{"query field named body beside a body", func(e *httpwire.Endpoint) {
			e.Method, e.Query, e.Request = "POST", typ[client.BodyQuery](), typ[client.StartRequest]()
		}, "argument body from both Query and Request"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			e := get("x", "/api/x")
			tc.mutate(&e)
			requireGenerateError(t, newEndpointRegistry(t, e), tc.wantErr)
		})
	}
	t.Run("union params", func(t *testing.T) {
		e := get("x", "/api/{type}")
		e.Params = typ[unions.Shape]()
		r := newEndpointRegistry(t, e)
		r.Unions = []wiregen.Union{shapeUnion()}
		requireGenerateError(t, r, "Params type Shape is a union")
	})
}

// TestEndpointWithoutArguments: a row with no arguments emits no arguments object
// and no headers.
func TestEndpointWithoutArguments(t *testing.T) {
	plain := mustGen(t, newEndpointRegistry(t, get("ping", "/api/ping")).clientFile)
	for _, unwanted := range []string{"const headers", "headers[", "PingArgs", "args"} {
		if strings.Contains(plain, unwanted) {
			t.Errorf("an endpoint with no arguments emits %q:\n%s", unwanted, plain)
		}
	}
}

// TestTSNameSnake: a row name's TS name splits on "." and "_" and upper-cases
// each part after the first (httpwire's snake-case row names), so two rows
// whose names give one TS name are refused.
func TestTSNameSnake(t *testing.T) {
	e := get("toasts.mark_seen", "/api/toasts/{key}")
	e.Params = typ[client.RequiredQuery]()
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	for _, want := range []string{"export function toastsMarkSeen(", "ToastsMarkSeenArgs", "export const toastsMarkSeenEndpoint ="} {
		if !strings.Contains(out, want) {
			t.Errorf("the client of row toasts.mark_seen lacks %q:\n%s", want, out)
		}
	}
	requireGenerateError(t, newEndpointRegistry(t, get("toasts.mark_seen", "/api/a"), get("toasts.mark.seen", "/api/b")),
		"wiregen: endpoints toasts.mark.seen and toasts.mark_seen both take the TS name toastsMarkSeen; rename one")
	requireGenerateError(t, newEndpointRegistry(t, get("a.b__c", "/api/a")),
		`wiregen: endpoint name "a.b__c" has an empty underscore-separated part`)
}

// TestNumberPathArgumentUnchecked: a number's string form is never "", "."
// or ".." (ECMA-262 Number::toString), so a number placeholder adds no
// refusal and request() always answers a spec.
func TestNumberPathArgumentUnchecked(t *testing.T) {
	e := get("user", "/api/users/{key}")
	e.Params, e.Response = typ[client.RequiredQuery](), typ[client.Item]()
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	if !strings.Contains(out, "  request(args: UserArgs): EndpointSpec<200, \"GET\"> {\n") {
		t.Errorf("request() of a number placeholder may answer no spec:\n%s", out)
	}
	if strings.Contains(out, "unsafeSegment") {
		t.Errorf("a number placeholder is checked as a segment:\n%s", out)
	}
}

// TestKindsEmit: JSON and raw endpoints get a descriptor and a function; an
// event stream and a redirect only a descriptor. Every descriptor's decode
// takes the answer's status.
func TestKindsEmit(t *testing.T) {
	item := typ[client.Item]()
	r := newEndpointRegistry(t,
		httpwire.Endpoint{Name: "getItem", Method: "GET", Path: "/api/item", Response: item},
		httpwire.Endpoint{Name: "listItems", Method: "GET", Path: "/api/items", Response: typ[[]client.Item]()},
		httpwire.Endpoint{Name: "deleteItem", Method: "DELETE", Path: "/api/item"},
		httpwire.Endpoint{Name: "render", Method: "POST", Path: "/api/render", Kind: httpwire.Raw, ContentTypes: []string{"text/vtt"}},
		httpwire.Endpoint{Name: "stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream},
		httpwire.Endpoint{Name: "callback", Method: "GET", Path: "/api/cb", Kind: httpwire.Redirect},
	)
	out := mustGen(t, r.clientFile)
	for _, want := range []string{
		"  decode: (v: unknown, status: number): Item => {\n" +
			"    if (status !== 200) {\n      throw new globalThis.TypeError(`$: expected status 200, got ${status}`);\n    }\n" +
			"    return decodeItem(v);\n  },\n",
		"export function getItem(opts?: ClientOpts): globalThis.Promise<ClientResult<Item, GetItemError, 200>> {\n  return noDetail(clientRequest<Item, GetItemError, 200>(buildSpec(() => getItemEndpoint.request()), getItemEndpoint.decode, opts));\n}",
		"  decode: (v: unknown, status: number): Item[] => {\n" +
			"    if (status !== 200) {\n      throw new globalThis.TypeError(`$: expected status 200, got ${status}`);\n    }\n" +
			"    return v === null ? [] : decodeArray(v, decodeItem, \"$\");\n  },\n",
		"import { decodeArray } from \"./validators.gen.js\";",
		"  decode: (_v: unknown, status: number): undefined => {\n" +
			"    if (status !== 204) {\n      throw new globalThis.TypeError(`$: expected status 204, got ${status}`);\n    }\n" +
			"    return undefined;\n  },\n",
		"globalThis.Promise<ClientResult<undefined, DeleteItemError, 204>>",
		"      answers: { 200: { body: \"bytes\", types: [\"text/vtt\"] } },\n",
		"      answers: { 204: { body: \"none\" } },\n",
		"      answers: { 200: { body: \"json\" } },\n",
		"      answers: { 200: { body: \"bytes\", types: [\"text/event-stream\"] } },\n",
		"      answers: {},\n",
		"    return decodeBlob(v);\n",
		"function decodeBlob(v: unknown): globalThis.Blob {",
		"globalThis.Promise<ClientResult<globalThis.Blob, RenderError, 200>>",
		"export const streamEndpoint = {",
		"export const callbackEndpoint = {\n  name: \"callback\",\n  method: \"GET\",\n  path: \"/api/cb\",\n  codes: callbackCodes,\n  statuses: [302],\n",
		"    if (status !== 302) {\n",
		"export interface ClientOpts {\n  readonly signal?: globalThis.AbortSignal;\n  readonly timeoutMs?: number;\n  readonly key?: string;\n  readonly expect?: string;\n}\n",
		"import { clientRequest } from \"@cplieger/reactive/fetch\";\nimport type { ClientResult, EndpointSpec } from \"@cplieger/reactive/fetch\";",
		"export const ENDPOINTS = {\n  \"callback\": callbackEndpoint,\n  \"deleteItem\": deleteItemEndpoint,\n  \"getItem\": getItemEndpoint,\n" +
			"  \"listItems\": listItemsEndpoint,\n  \"render\": renderEndpoint,\n  \"stream\": streamEndpoint,\n} as const;\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"function stream(", "function callback(", "PATH_", "ApiResult", "contentTypes", "raw:", "write:"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("client emits %q:\n%s", unwanted, out)
		}
	}
	descOnly := mustGen(t, newEndpointRegistry(t, httpwire.Endpoint{Name: "stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream}).clientFile)
	if !strings.HasPrefix(descOnly, "// Code generated by wiregen. DO NOT EDIT.\n\nimport type { EndpointSpec } from \"@cplieger/reactive/fetch\";\n\nconst streamCodes") {
		t.Errorf("a descriptor-only client imports more than EndpointSpec:\n%s", descOnly)
	}
}

// TestSuccessesEmit: a function endpoint with several successes decodes the
// body its answer's status declares, returns the union of the declared
// bodies and throws on any other status; a descriptor-only kind stays one.
func TestSuccessesEmit(t *testing.T) {
	item, job := typ[client.Item](), typ[client.Job]()
	r := newEndpointRegistry(t,
		httpwire.Endpoint{
			Name: "register", Method: "POST", Path: "/api/register", Status: 201, Response: job,
			Successes: []httpwire.Success{{Status: 200, Response: job}},
		},
		httpwire.Endpoint{
			Name: "waitEvents", Method: "POST", Path: "/api/events/wait", Response: typ[client.Position](),
			Successes: []httpwire.Success{{Status: 204}},
		},
		httpwire.Endpoint{
			Name: "batch", Method: "POST", Path: "/api/batch", Response: item,
			Successes: []httpwire.Success{{Status: 202, Response: job}, {Status: 206, Response: typ[[]client.Item]()}},
		},
		httpwire.Endpoint{
			Name: "touch", Method: "POST", Path: "/api/touch",
			Successes: []httpwire.Success{{Status: 200, Response: item}},
		},
		httpwire.Endpoint{
			Name: "thumb", Method: "GET", Path: "/api/thumb", Kind: httpwire.Raw, ContentTypes: []string{"image/png"},
			Successes: []httpwire.Success{{Status: 204}},
		},
		httpwire.Endpoint{
			Name: "feed", Method: "GET", Path: "/api/feed", Kind: httpwire.Stream,
			Successes: []httpwire.Success{{Status: 204}},
		},
		httpwire.Endpoint{
			Name: "signOut", Method: "GET", Path: "/api/sign-out", Kind: httpwire.Redirect, Status: 303,
			Successes: []httpwire.Success{{Status: 307}},
		},
	)
	out := mustGen(t, r.clientFile)
	for _, want := range []string{
		"  decode: (v: unknown, status: number): Job => {\n" +
			"    switch (status) {\n" +
			"      case 201:\n        return decodeJob(v);\n" +
			"      case 200:\n        return decodeJob(v);\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 201 or 200, got ${status}`);\n" +
			"    }\n  },\n",
		"export function register(opts?: ClientOpts): globalThis.Promise<ClientResult<Job, RegisterError, 201 | 200>> {\n" +
			"  return noDetail(clientRequest<Job, RegisterError, 201 | 200>(buildSpec(() => registerEndpoint.request()), registerEndpoint.decode, opts));\n}",
		"  decode: (v: unknown, status: number): Position | undefined => {\n" +
			"    switch (status) {\n" +
			"      case 200:\n        return decodePosition(v);\n" +
			"      case 204:\n        return undefined;\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 200 or 204, got ${status}`);\n" +
			"    }\n  },\n",
		"globalThis.Promise<ClientResult<Position | undefined, WaitEventsError, 200 | 204>>",
		"  decode: (v: unknown, status: number): Item | Job | Item[] => {\n" +
			"    switch (status) {\n" +
			"      case 200:\n        return decodeItem(v);\n" +
			"      case 202:\n        return decodeJob(v);\n" +
			"      case 206:\n        return v === null ? [] : decodeArray(v, decodeItem, \"$\");\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 200, 202 or 206, got ${status}`);\n" +
			"    }\n  },\n",
		"globalThis.Promise<ClientResult<Item | Job | Item[], BatchError, 200 | 202 | 206>>",
		"import { decodeArray } from \"./validators.gen.js\";",
		"  decode: (v: unknown, status: number): undefined | Item => {\n" +
			"    switch (status) {\n" +
			"      case 204:\n        return undefined;\n" +
			"      case 200:\n        return decodeItem(v);\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 204 or 200, got ${status}`);\n" +
			"    }\n  },\n",
		"globalThis.Promise<ClientResult<undefined | Item, TouchError, 204 | 200>>",
		"  decode: (v: unknown, status: number): globalThis.Blob | undefined => {\n" +
			"    switch (status) {\n" +
			"      case 200:\n        return decodeBlob(v);\n" +
			"      case 204:\n        return undefined;\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 200 or 204, got ${status}`);\n" +
			"    }\n  },\n",
		"function decodeBlob(v: unknown): globalThis.Blob {",
		"globalThis.Promise<ClientResult<globalThis.Blob | undefined, ThumbError, 200 | 204>>",
		"export const feedEndpoint = {",
		"  statuses: [200, 204],\n  request(): EndpointSpec<200 | 204, \"GET\"> {\n",
		"  decode: (_v: unknown, status: number): undefined => {\n" +
			"    switch (status) {\n" +
			"      case 303:\n        return undefined;\n" +
			"      case 307:\n        return undefined;\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 303 or 307, got ${status}`);\n" +
			"    }\n  },\n",
		"export const signOutEndpoint = {",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"function feed(", "function signOut(", "ClientResult<Job | Job,"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("client emits %q:\n%s", unwanted, out)
		}
	}
}

func TestEndpointDocs(t *testing.T) {
	e := get("getItem", "/api/item")
	e.Summary = "Read one item."
	e.Description = "Answers the item.\nA closing */ stays inside."
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	doc := "/**\n * Read one item.\n *\n * Answers the item.\n * A closing *\\/ stays inside.\n */\n"
	if n := strings.Count(out, doc); n != 2 {
		t.Errorf("client has the JSDoc %d times, want 2 (descriptor and function):\n%s", n, out)
	}
}

// TestEndpointTypesJoinRegistry: a type a row or one of its events names is
// generated without being listed in Types, as is the table's error envelope.
func TestEndpointTypesJoinRegistry(t *testing.T) {
	rows := []httpwire.Endpoint{
		{Name: "startJob", Method: "POST", Path: "/api/jobs", Request: typ[client.StartRequest](), Response: typ[client.Job]()},
		{Name: "events", Method: "GET", Path: "/api/events", Kind: httpwire.Stream, Events: []httpwire.Event{{Name: "tick", Data: typ[client.Tick]()}}},
	}
	r := newEndpointRegistry(t, rows...)
	r.Types = nil
	types := mustGen(t, r.typesFile)
	for _, want := range []string{"export interface StartRequest {", "export interface Job {", "export interface Tick {", "export interface Envelope {"} {
		if !strings.Contains(types, want) {
			t.Errorf("types missing %q:\n%s", want, types)
		}
	}
	t.Run("named in two places once", func(t *testing.T) {
		r := newEndpointRegistry(t, rows[0], httpwire.Endpoint{
			Name: "events", Method: "GET", Path: "/api/events", Kind: httpwire.Stream,
			Events: []httpwire.Event{{Name: "job", Data: typ[client.Job]()}},
		})
		r.Types = []wiregen.Type{wiregen.TypeRef[client.Job]()}
		if n := strings.Count(mustGen(t, r.typesFile), "export interface Job {"); n != 1 {
			t.Errorf("Job emitted %d times, want 1", n)
		}
	})
	t.Run("named only by a later success", func(t *testing.T) {
		r := newEndpointRegistry(t, httpwire.Endpoint{
			Name: "startJob", Method: "POST", Path: "/api/jobs", Response: typ[client.Item](),
			Successes: []httpwire.Success{{Status: 202, Response: typ[client.Job]()}},
		})
		if types := mustGen(t, r.typesFile); !strings.Contains(types, "export interface Job {") {
			t.Errorf("types missing Job:\n%s", types)
		}
		if decoders := mustGen(t, r.decodersFile); !strings.Contains(decoders, "export const decodeJob: Decoder<Job>") {
			t.Errorf("decoders missing decodeJob:\n%s", decoders)
		}
		if arbs := mustGen(t, r.arbitrariesFile); !strings.Contains(arbs, "export const arbJob: fc.Arbitrary<Job>") {
			t.Errorf("arbitraries missing arbJob:\n%s", arbs)
		}
	})
	t.Run("unnamed reference refused", func(t *testing.T) {
		r := newEndpointRegistry(t, httpwire.Endpoint{Name: "x", Method: "GET", Path: "/api/x", Response: typ[[]int]()})
		requireGenerateError(t, r, "endpoint x success 200 Response type", "names no package-level type")
	})
	t.Run("same name from another package refused", func(t *testing.T) {
		r := newEndpointRegistry(t, httpwire.Endpoint{Name: "x", Method: "GET", Path: "/api/x", Response: typ[crossref.Item]()})
		requireGenerateError(t, r, "registered from two packages")
	})
}

// TestEventUnion: Events emit one discriminated frame union, a decoder per
// name and a frame decoder.
func TestEventUnion(t *testing.T) {
	r := newTestRegistry()
	r.Events = []wiregen.Event{
		{Name: "position", Data: wiregen.TypeRef[client.Position]()},
		{Name: "status-resync", Data: wiregen.TypeRef[client.Tick]()},
	}
	out := mustGen(t, r.eventsFile)
	for _, want := range []string{
		"export type EventFrame =\n  | { readonly event: \"position\"; readonly data: Position }\n  | { readonly event: \"status-resync\"; readonly data: Tick };\n",
		"export type EventName = EventFrame[\"event\"];",
		"  position: decodePosition,\n  \"status-resync\": decodeTick,\n",
		"    case \"status-resync\":\n      return { event: \"status-resync\", data: decodeTick(data) };\n",
		"import { decodePosition, decodeTick } from \"./decoders.gen.js\";",
		"import type { Position, Tick } from \"./types.gen.js\";",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("events module missing %q:\n%s", want, out)
		}
	}
	for _, tc := range []struct {
		name    string
		events  []wiregen.Event
		wantErr string
	}{
		{"empty name", []wiregen.Event{{Data: wiregen.TypeRef[client.Tick]()}}, `event name ""`},
		{"line break", []wiregen.Event{{Name: "a\nb", Data: wiregen.TypeRef[client.Tick]()}}, "no line break"},
		{"twice", []wiregen.Event{{Name: "a", Data: wiregen.TypeRef[client.Tick]()}, {Name: "a", Data: wiregen.TypeRef[client.Tick]()}}, `event "a" is registered twice`},
		{"no data", []wiregen.Event{{Name: "a"}}, `event "a" has no Data type`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRegistry()
			r.Events = tc.events
			requireGenerateError(t, r, tc.wantErr)
		})
	}
	t.Run("type shadowing an export refused", func(t *testing.T) {
		r := newTestRegistry()
		r.Events = []wiregen.Event{{Name: "a", Data: wiregen.TypeRef[clash.EventFrame]()}}
		requireGenerateError(t, r, "the events module and type "+clashPkg+".EventFrame both emit the TS identifier EventFrame")
	})
}

// TestGenerateWritesUnderTSDir: every TS file lands under WithTSDir's
// directory and nothing outside it; with no output option Generate refuses.
func TestGenerateWritesUnderTSDir(t *testing.T) {
	root := t.TempDir()
	tsDir := filepath.Join(root, "web", "wire")
	r := newEndpointRegistry(t, get("getItem", "/api/item"), httpwire.Endpoint{
		Name: "events", Method: "GET", Path: "/api/events", Kind: httpwire.Stream,
		Events: []httpwire.Event{{Name: "tick", Data: typ[client.Tick]()}},
	})
	r.Constants = []wiregen.Const{{TSName: "X", Value: 1}}
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	if err := r.Generate(t.Context(), append(r.opts, wiregen.WithTSDir(tsDir))...); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var got []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			got = append(got, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"web/wire/arbitraries.gen.ts", "web/wire/client.gen.ts", "web/wire/constants.gen.ts", "web/wire/decoders.gen.ts",
		"web/wire/events.gen.ts", "web/wire/types.gen.ts", "web/wire/validators.gen.ts",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("Generate wrote:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if err := (&wiregen.Registry{}).Generate(t.Context()); err == nil || !strings.Contains(err.Error(), "Generate writes nothing") {
		t.Errorf("Generate() without an output option = %v, want the writes-nothing refusal", err)
	}
}

// TestGenerate_ClientFileOnlyWithRows: the client file is written exactly
// when the table has a row.
func TestGenerate_ClientFileOnlyWithRows(t *testing.T) {
	dir := t.TempDir()
	if err := newEndpointRegistry(t, get("getItem", "/api/item")).generate(t.Context(), dir); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "client.gen.ts")); err != nil {
		t.Errorf("client.gen.ts not written: %v", err)
	}
	dir2 := t.TempDir()
	if err := newEndpointRegistry(t).generate(t.Context(), dir2); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "client.gen.ts")); !os.IsNotExist(err) {
		t.Errorf("client.gen.ts written with no rows (stat err=%v)", err)
	}
}
