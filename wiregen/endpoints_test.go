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
	"github.com/cplieger/go/wiregen/v3/testdata/table"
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

// TestEndpointTSNames: every TS identifier a row's name gives is claimed
// once, and a name a TS global or the client module takes is refused.
func TestEndpointTSNames(t *testing.T) {
	cases := []struct {
		name    string
		eps     []httpwire.Endpoint
		wantErr string
	}{
		{"a TS global", []httpwire.Endpoint{get("global.this", "/api/x/this")}, `endpoint name "global.this" gives the TS name "globalThis", which is not a valid, unreserved TS identifier`},
		{"two names give one TS name", []httpwire.Endpoint{get("a.b_c", "/api/x/b-c"), get("a_b.c", "/api/y/c")}, "endpoints a.b_c and a_b.c both take the TS name aBC"},
		{"a registered type's name", []httpwire.Endpoint{get("decode.item", "/api/x/item")}, "endpoint decode.item and type github.com/cplieger/go/wiregen/v3/testdata/client.Item both emit the TS identifier decodeItem"},
		{"a client binding", []httpwire.Endpoint{get("decode.blob", "/api/x/blob")}, "decodeBlob, which the client module already uses"},
		{"two names collide on their types", []httpwire.Endpoint{get("x.read", "/api/x/read"), get("x.read.endpoint", "/api/y/endpoint")}, "already uses"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(t, tc.eps...), tc.wantErr)
		})
	}
}

// TestPathsDifferOnlyInPlaceholders: two rows of two methods whose paths
// differ only in placeholder names, which Derive takes, are refused, since
// OpenAPI forbids such paths (OAS 3.1.0 section 4.8.8).
func TestPathsDifferOnlyInPlaceholders(t *testing.T) {
	read := get("items.get", "/zq9canary/{id}")
	read.Params = typ[client.ItemParams]()
	drop := httpwire.Endpoint{Name: "items.delete", Method: http.MethodDelete, Path: "/zq9canary/{other}", Params: typ[client.OtherParams]()}
	err := newEndpointRegistry(t, read, drop).generate(t.Context(), t.TempDir())
	const want = `wiregen: rows "items.delete" and "items.get" have paths that differ only in placeholder names, which OpenAPI forbids (https://spec.openapis.org/oas/v3.1.0#paths-object)`
	if err == nil || err.Error() != want {
		t.Errorf("Generate() = %v, want exactly %q, naming the rows and no path", err, want)
	}
}

// TestEndpointFieldCodes: a row's field code is one of errcode's eight or a
// code of the row's union, so its client types the closed set; the eight are httpwire's FieldCodes, in their order.
func TestEndpointFieldCodes(t *testing.T) {
	e := get("a.get", "/api/a")
	e.Codes = []errcode.Code{"gone"}
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	want := "export type AGetFieldCode = AGetError"
	for _, c := range httpwire.FieldCodes() {
		want += ` | "` + string(c) + `"`
	}
	if !strings.Contains(out, want+";\n") {
		t.Errorf("client missing %q:\n%s", want, out)
	}
}

// TestErrorCodeGrammar: a row's code is any code the shared grammar takes
// (errcode's Valid: one or more of a-z, 0-9 and _, in any position), so
// 2fa_required generates, first in the union as the row's own code.
func TestErrorCodeGrammar(t *testing.T) {
	e := get("auth.login", "/api/login")
	e.Codes = []errcode.Code{"2fa_required"}
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	if want := `const authLoginCodes = ["2fa_required", `; !strings.Contains(out, want) {
		t.Errorf("client missing %q:\n%s", want, out)
	}
}

// TestQueryTypeArgument: Params and Query structs become the members of one
// typed arguments object, each with its field's JSDoc; only scalar fields may
// cross a URL.
func TestQueryTypeArgument(t *testing.T) {
	t.Run("emits members and the query fold", func(t *testing.T) {
		e := get("items.get", "/api/items/{id}")
		e.Params = typ[client.ItemParams]()
		e.Query = typ[client.ListQuery]()
		r := newEndpointRegistry(t, e)
		r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
		out := mustGen(t, r.clientFile)
		for _, want := range []string{
			"export interface ItemsGetArgs {\n  readonly id: string;\n  /** Cursor resumes the list after the item it names. */\n  readonly cursor?: string;\n  readonly kind?: Genre;\n  readonly limit?: number;\n  readonly fresh?: boolean;\n}",
			"const seg0 = args.id;",
			"path: `/api/items/${globalThis.encodeURIComponent(globalThis.String(seg0))}` + qs([[\"cursor\", globalThis.Object.hasOwn(args, \"cursor\") ? args.cursor : undefined], [\"kind\", globalThis.Object.hasOwn(args, \"kind\") ? args.kind : undefined], [\"limit\", globalThis.Object.hasOwn(args, \"limit\") ? args.limit : undefined], [\"fresh\", globalThis.Object.hasOwn(args, \"fresh\") ? args.fresh : undefined]]),",
			"import type { Genre } from \"./types.gen.js\";",
			"export function itemsGet(args: ItemsGetArgs, opts?: ClientOpts)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("client missing %q:\n%s", want, out)
			}
		}
	})
	t.Run("an all-optional query may be omitted", func(t *testing.T) {
		e := get("items.get", "/api/items")
		e.Query = typ[client.ListQuery]()
		r := newEndpointRegistry(t, e)
		r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
		out := mustGen(t, r.clientFile)
		if want := "export function itemsGet(args: ItemsGetArgs = {}, opts?: ClientOpts)"; !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	})
	t.Run("a required query field keeps the argument required", func(t *testing.T) {
		e := get("admin.users", "/api/users")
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
		{"query field shares a param's name", func(e *httpwire.Endpoint) {
			e.Path, e.Params, e.Query = "/api/{id}", typ[client.ItemParams](), typ[client.ItemParams]()
		}, "argument id from both Params and Query"},
		{"query field named body beside a body", func(e *httpwire.Endpoint) {
			e.Name, e.Path, e.Method, e.Query, e.Request = "x.submit", "/api/x/submit", "POST", typ[client.BodyQuery](), typ[client.StartRequest]()
		}, "argument body from both Query and Request"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			e := get("x.get", "/api/x")
			tc.mutate(&e)
			requireGenerateError(t, newEndpointRegistry(t, e), tc.wantErr)
		})
	}
	t.Run("union query", func(t *testing.T) {
		e := get("x.get", "/api/x")
		e.Query = typ[unions.Lookup]()
		r := newEndpointRegistry(t, e)
		r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[unions.Lookup](), Tag: "by", Cases: map[string][]string{"id": {"id"}, "name": {"name"}}}}
		requireGenerateError(t, r, "Query type Lookup is a union")
	})
}

// TestEndpointWithoutArguments: a row with no arguments emits no arguments object
// and no headers.
func TestEndpointWithoutArguments(t *testing.T) {
	plain := mustGen(t, newEndpointRegistry(t, get("ping.get", "/api/ping")).clientFile)
	for _, unwanted := range []string{"const headers", "headers[", "PingGetArgs", "args"} {
		if strings.Contains(plain, unwanted) {
			t.Errorf("an endpoint with no arguments emits %q:\n%s", unwanted, plain)
		}
	}
}

// TestTSNameSnake: a row name's TS name splits on "." and "_" and upper-cases
// each part after the first (httpwire's snake-case row names), so two rows
// whose names give one TS name are refused.
func TestTSNameSnake(t *testing.T) {
	e := get("toasts.mark_seen", "/api/toasts/{key}/mark-seen")
	e.Params = typ[client.RequiredQuery]()
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	for _, want := range []string{"export function toastsMarkSeen(", "ToastsMarkSeenArgs", "export const toastsMarkSeenEndpoint ="} {
		if !strings.Contains(out, want) {
			t.Errorf("the client of row toasts.mark_seen lacks %q:\n%s", want, out)
		}
	}
	requireGenerateError(t, newEndpointRegistry(t, get("toasts.mark_seen", "/api/a/mark-seen"), get("toasts.mark.seen", "/api/b/seen")),
		"wiregen: endpoints toasts.mark.seen and toasts.mark_seen both take the TS name toastsMarkSeen; rename one")
	// httpwire's row-name grammar refuses an empty underscore-separated
	// part, so no such name reaches Generate.
	if _, err := httpwire.Derive(rowsTable(t, get("a.b__c", "/api/a/b--c")), table.GuardCodes); err == nil || !strings.Contains(err.Error(), `row "a.b__c": the name is not "<area>.<verb>"`) {
		t.Errorf("Derive = %v, want the row-name refusal", err)
	}
}

// TestNumberPathArgumentUnchecked: a number's string form is never "", "."
// or "..", and holds no "/" or "\" (ECMA-262 Number::toString), so a number
// placeholder adds no refusal and request() always answers a spec.
func TestNumberPathArgumentUnchecked(t *testing.T) {
	e := get("users.get", "/api/users/{key}")
	e.Params, e.Response = typ[client.RequiredQuery](), typ[client.Item]()
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	if !strings.Contains(out, "  request(args: UsersGetArgs): EndpointSpec<200, \"GET\"> {\n") {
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
		httpwire.Endpoint{Name: "items.get", Method: "GET", Path: "/api/item", Response: item},
		httpwire.Endpoint{Name: "list.items", Method: "GET", Path: "/api/items", Response: typ[[]client.Item]()},
		httpwire.Endpoint{Name: "items.delete", Method: "DELETE", Path: "/api/item"},
		httpwire.Endpoint{Name: "subs.render", Method: "POST", Path: "/api/render", Kind: httpwire.Raw, ContentTypes: []string{"text/vtt"}},
		httpwire.Endpoint{Name: "events.stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream},
		httpwire.Endpoint{Name: "auth.callback", Method: "GET", Path: "/api/auth/callback", Kind: httpwire.Redirect},
	)
	out := mustGen(t, r.clientFile)
	for _, want := range []string{
		"  decode: (v: unknown, status: number): Item => {\n" +
			"    if (status !== 200) {\n      throw new globalThis.TypeError(`$: expected status 200, got ${status}`);\n    }\n" +
			"    return decodeItem(v);\n  },\n",
		"export function itemsGet(opts?: ClientOpts): globalThis.Promise<ClientResult<Item, ItemsGetError, 200>> {\n  return noDetail(clientRequest<Item, ItemsGetError, 200>(buildSpec(() => itemsGetEndpoint.request()), itemsGetEndpoint.decode, opts));\n}",
		"  decode: (v: unknown, status: number): Item[] => {\n" +
			"    if (status !== 200) {\n      throw new globalThis.TypeError(`$: expected status 200, got ${status}`);\n    }\n" +
			"    return v === null ? [] : decodeArray(v, decodeItem, \"$\");\n  },\n",
		"import { decodeArray } from \"./validators.gen.js\";",
		"  decode: (_v: unknown, status: number): undefined => {\n" +
			"    if (status !== 204) {\n      throw new globalThis.TypeError(`$: expected status 204, got ${status}`);\n    }\n" +
			"    return undefined;\n  },\n",
		"globalThis.Promise<ClientResult<undefined, ItemsDeleteError, 204>>",
		"      answers: { 200: { body: \"bytes\", types: [\"text/vtt\"] } },\n",
		"      answers: { 204: { body: \"none\" } },\n",
		"      answers: { 200: { body: \"json\" } },\n",
		"      answers: { 200: { body: \"bytes\", types: [\"text/event-stream\"] } },\n",
		"      answers: {},\n",
		"    return decodeBlob(v);\n",
		"function decodeBlob(v: unknown): globalThis.Blob {",
		"globalThis.Promise<ClientResult<globalThis.Blob, SubsRenderError, 200>>",
		"export const eventsStreamEndpoint = {",
		"export const authCallbackEndpoint = {\n  name: \"auth.callback\",\n  method: \"GET\",\n  path: \"/api/auth/callback\",\n  codes: authCallbackCodes,\n  statuses: [302],\n",
		"    if (status !== 302) {\n",
		"export interface ClientOpts {\n  readonly signal?: globalThis.AbortSignal;\n  readonly timeoutMs?: number;\n  readonly key?: string;\n  readonly expect?: string;\n  /** Sends the request with fetch's keepalive, so it can outlive the page; a body over 64 KiB is refused with nothing sent. */\n  readonly keepalive?: true;\n}\n",
		"import { clientRequest } from \"@cplieger/reactive/fetch\";\nimport type { ClientResult, EndpointSpec } from \"@cplieger/reactive/fetch\";",
		"export const ENDPOINTS = {\n  \"auth.callback\": authCallbackEndpoint,\n  \"events.stream\": eventsStreamEndpoint,\n  \"items.delete\": itemsDeleteEndpoint,\n" +
			"  \"items.get\": itemsGetEndpoint,\n  \"list.items\": listItemsEndpoint,\n  \"subs.render\": subsRenderEndpoint,\n} as const;\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"function eventsStream(", "function authCallback(", "PATH_", "ApiResult", "contentTypes", "raw:", "write:"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("client emits %q:\n%s", unwanted, out)
		}
	}
	descOnly := mustGen(t, newEndpointRegistry(t, httpwire.Endpoint{Name: "events.stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream}).clientFile)
	if !strings.HasPrefix(descOnly, "// Code generated by wiregen. DO NOT EDIT.\n\nimport type { EndpointSpec } from \"@cplieger/reactive/fetch\";\n\nconst eventsStreamCodes") {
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
			Name: "users.register", Method: "POST", Path: "/api/register", Status: 201, Response: job,
			Successes: []httpwire.Success{{Status: 200, Response: job}},
		},
		httpwire.Endpoint{
			Name: "events.wait", Method: "POST", Path: "/api/events/wait", Response: typ[client.Position](),
			Successes: []httpwire.Success{{Status: 204}},
		},
		httpwire.Endpoint{
			Name: "items.touch", Method: "POST", Path: "/api/touch",
			Successes: []httpwire.Success{{Status: 200, Response: item}},
		},
		httpwire.Endpoint{
			Name: "items.thumb", Method: "GET", Path: "/api/thumb", Kind: httpwire.Raw, ContentTypes: []string{"image/png"},
			Successes: []httpwire.Success{{Status: 204}},
		},
		httpwire.Endpoint{
			Name: "events.feed", Method: "GET", Path: "/api/feed", Kind: httpwire.Stream,
			Successes: []httpwire.Success{{Status: 204}},
		},
		httpwire.Endpoint{
			Name: "session.sign_out", Method: "GET", Path: "/api/sign-out", Kind: httpwire.Redirect, Status: 303,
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
		"export function usersRegister(opts?: ClientOpts): globalThis.Promise<ClientResult<Job, UsersRegisterError, 201 | 200>> {\n" +
			"  return noDetail(clientRequest<Job, UsersRegisterError, 201 | 200>(buildSpec(() => usersRegisterEndpoint.request()), usersRegisterEndpoint.decode, opts));\n}",
		"  decode: (v: unknown, status: number): Position | undefined => {\n" +
			"    switch (status) {\n" +
			"      case 200:\n        return decodePosition(v);\n" +
			"      case 204:\n        return undefined;\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 200 or 204, got ${status}`);\n" +
			"    }\n  },\n",
		"globalThis.Promise<ClientResult<Position | undefined, EventsWaitError, 200 | 204>>",
		"  decode: (v: unknown, status: number): undefined | Item => {\n" +
			"    switch (status) {\n" +
			"      case 204:\n        return undefined;\n" +
			"      case 200:\n        return decodeItem(v);\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 204 or 200, got ${status}`);\n" +
			"    }\n  },\n",
		"globalThis.Promise<ClientResult<undefined | Item, ItemsTouchError, 204 | 200>>",
		"  decode: (v: unknown, status: number): globalThis.Blob | undefined => {\n" +
			"    switch (status) {\n" +
			"      case 200:\n        return decodeBlob(v);\n" +
			"      case 204:\n        return undefined;\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 200 or 204, got ${status}`);\n" +
			"    }\n  },\n",
		"function decodeBlob(v: unknown): globalThis.Blob {",
		"globalThis.Promise<ClientResult<globalThis.Blob | undefined, ItemsThumbError, 200 | 204>>",
		"export const eventsFeedEndpoint = {",
		"  statuses: [200, 204],\n  request(): EndpointSpec<200 | 204, \"GET\"> {\n",
		"  decode: (_v: unknown, status: number): undefined => {\n" +
			"    switch (status) {\n" +
			"      case 303:\n        return undefined;\n" +
			"      case 307:\n        return undefined;\n" +
			"      default:\n        throw new globalThis.TypeError(`$: expected status 303 or 307, got ${status}`);\n" +
			"    }\n  },\n",
		"export const sessionSignOutEndpoint = {",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"function eventsFeed(", "function sessionSignOut(", "ClientResult<Job | Job,"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("client emits %q:\n%s", unwanted, out)
		}
	}
}

func TestEndpointDocs(t *testing.T) {
	e := get("items.get", "/api/item")
	e.Summary = "Read one item."
	e.Description = "Answers the item.\nA closing `*/` stays inside."
	out := mustGen(t, newEndpointRegistry(t, e).clientFile)
	doc := "/**\n * Read one item.\n *\n * Answers the item.\n * A closing `*\\/` stays inside.\n */\n"
	if n := strings.Count(out, doc); n != 2 {
		t.Errorf("client has the JSDoc %d times, want 2 (descriptor and function):\n%s", n, out)
	}
}

// TestEndpointTypesJoinRegistry: a type a row or one of its events names is
// generated without being listed in Types, as is the table's error envelope.
func TestEndpointTypesJoinRegistry(t *testing.T) {
	rows := []httpwire.Endpoint{
		{Name: "jobs.run", Method: "POST", Path: "/api/jobs/run", Request: typ[client.StartRequest](), Response: typ[client.Job]()},
		{Name: "events.stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream, Events: []httpwire.Event{{Name: "tick", Data: typ[client.Tick]()}}},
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
			Name: "events.stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream,
			Events: []httpwire.Event{{Name: "job", Data: typ[client.Job]()}},
		})
		r.Types = []wiregen.Type{wiregen.TypeRef[client.Job]()}
		if n := strings.Count(mustGen(t, r.typesFile), "export interface Job {"); n != 1 {
			t.Errorf("Job emitted %d times, want 1", n)
		}
	})
	t.Run("named only by a later success", func(t *testing.T) {
		r := newEndpointRegistry(t, httpwire.Endpoint{
			Name: "jobs.run", Method: "POST", Path: "/api/jobs/run", Status: http.StatusAccepted,
			Successes: []httpwire.Success{{Status: http.StatusOK, Response: typ[client.Job]()}},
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
		r := newEndpointRegistry(t, httpwire.Endpoint{Name: "x.all", Method: "GET", Path: "/api/x/all", Response: typ[[]int]()})
		requireGenerateError(t, r, "endpoint x.all success 200 Response type", "names no package-level type")
	})
	t.Run("same name from another package refused", func(t *testing.T) {
		r := newEndpointRegistry(t, httpwire.Endpoint{Name: "x.get", Method: "GET", Path: "/api/x", Response: typ[crossref.Item]()})
		requireGenerateError(t, r, "type github.com/cplieger/go/wiregen/v3/testdata/client.Item and type github.com/cplieger/go/wiregen/v3/testdata/crossref.Item both emit the TS identifier Item")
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
	r := newEndpointRegistry(t, get("items.get", "/api/item"), httpwire.Endpoint{
		Name: "events.stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream,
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
		"web/wire/events.gen.ts", "web/wire/types.gen.ts", "web/wire/validators.gen.ts", "web/wire/wiregen-manifest.json",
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
	if err := newEndpointRegistry(t, get("items.get", "/api/item")).generate(t.Context(), dir); err != nil {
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
