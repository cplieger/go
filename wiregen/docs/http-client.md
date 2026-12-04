# Typed HTTP client

This page is for a developer whose front end calls a Go JSON API. It shows how to hand wiregen your httpwire table, so wiregen writes a typed client and an OpenAPI document from the same table your server binds its routes from. The table is the one route list: a registry with no `Table` writes types, decoders and events only, and no client.

## Generating from an httpwire table

`Registry.Table` takes the table `httpwire.Derive` answers, the one the server's `httpwire.New` binds, so the generator and the binder read one derivation. `Generate` leaves it unchanged and turns each row, each mount's rows last, into one operation and, for a `JSON` or `Raw` row, one client function:

- its name, method, `Summary` and `Description` as the row states them, and its path as the table's `Prefix` then the row's `Path`, the full path `httpwire.New` serves; `Params`, `Query` and `Request` as the types of the row's `reflect.Type`s.
- its successes: the row's primary, `Status` and `Response`, then each of the row's `Successes` in order. A slice response of a named element type is a JSON array of that element; a slice of pointers (`[]*T`) types, decodes and documents each element as `T` or `null`, as `encoding/json` writes a nil element.
- its kind: `httpwire.JSON` answers JSON, `Raw` a body of one of the row's `ContentTypes`, `Stream` `text/event-stream` and `Redirect` a redirect.
- its errors: the row's derived `Errors`, in their order, each at its catalog status, its entry `{"status", "no_effect", "remediation"}` from `Catalog.Lookup` in that status's response, at `responses["<status>"]["x-error-codes"]["<code>"]`. A code the catalog lacks is refused naming the row and the code.
- a stream row's `Events`, each its own: `responses["200"].content["text/event-stream"]["x-events"]` lists that row's events, and the events module every client row's (all but `DocumentOnly` rows). One event name on two rows must carry one data type.

Every error body is `httpwire.Envelope`, and every type a row names joins the registry as if listed in `Types`. A registry with a `Table` sets no `Events`, and needs `WithOpenAPIFiles`, since the binder validates every request against the document and its hash is the client's `WIRE_VERSION`. `OpenAPI.SecuritySchemes` declares the two schemes the access classes name: `session`, an `apiKey` in a cookie whose name the app picks, and `key`, an `http` `bearer` scheme. [A table's access and headers](#a-tables-access-and-headers) and [A table's client constants](#a-tables-client-constants) list what else a row adds.

An app serving two tables, such as its product API and a host's own, runs `Generate` once per table, each with its own TS directory and document, and passes each server its own document: a document lists only its table's rows, and `httpwire.New` refuses one whose operations and rows differ. `WithServers` writes the document's root `servers`, the addresses that table's listener answers on, such as an ops listener on its own port; no operation carries servers of its own. The TypeScript client still calls same-origin paths.

## What a row may hold

- `Params` holds the path placeholders: its fields' wire names are exactly the `Path`'s `{name}` segments, each required. `Params` and `Query` hold string, number, boolean, enum and `time.Time` fields. A `Query` field may also be a list: a slice type of one of those with a `MaxItems() int` method of at least 1 (see [Bounds](type-mapping.md#bounds)), optional through `omitempty` and never behind a pointer. The client takes it as a readonly array and sends one `name=value` per element, in order; the document's parameter is an array with `maxItems` and `style: form`, `explode: true`, which the binder decodes occurrence by occurrence.
- A `Raw` row's `ContentTypes` are `type/subtype` media types, each listed once, which the client reads as a `Blob`.
- With no `Status`, the primary answers its kind's default: 200, 204 for a `JSON` row with no `Response`, and 302 for a redirect. Every later success states its `Status`, and no status is listed twice. What each kind allows:
  - `JSON`: a 2xx other than 205 with a `Response`, or a 204 with none.
  - `Raw`: a first success answering a `ContentTypes` body at a 2xx other than 204 and 205, then only a 204 with no body, because the transport reads every 2xx of a raw row as a `Blob`.
  - `Stream`: a first success of 200, the only status an `EventSource` reads a stream from, then only a 204 with no body, which it reads as "stop reconnecting" ([HTML](https://html.spec.whatwg.org/multipage/server-sent-events.html)).
  - `Redirect`: 301, 302, 303, 307 or 308, with no body.
- The row's name is the operation's `operationId` and its `ENDPOINTS` key. Its TypeScript name joins its dot-separated parts, each part after the first starting with a capital: `notes.read` is `notesRead`. That name must be a valid TypeScript identifier and no reserved word, and no two rows may share it.

## The generated client

`client.gen.ts` holds, for each endpoint, under its TypeScript name (`notesRead` below):

- `NotesReadArgs`, a readonly interface of its path parameters, query fields, `body` and the formatted header arguments a row's fields give it. A parameter or query field keeps its field's JSDoc.
- `NotesReadError`, the union of its error codes.
- `notesReadEndpoint`, a descriptor `{name, method, path, codes, statuses, request(args), decode}`. `path` is the template with its `{name}` placeholders, and `statuses` the success statuses, the primary first. `request` returns the transport's `EndpointSpec<S, M>`, `S` the 2xx statuses of `answers` and `M` the method, both as literals (`never` for a redirect row's empty `answers`), or `undefined` when an argument is refused (below): placeholders percent-encoded, the query folded into `path` with undefined values skipped and a list sent as one `name=value` per element, `operation` (the row's name, its `operationId`), the formatted headers when given, a JSON body as `{kind: "json", value}`, `answers`, `ifNoneMatch` when a conditional row's validator is given, `codes`, the error union's members, and `noEffect`, the members whose catalog entry is `NoEffect`, in the union's order. `answers` maps each 2xx success status to its body: `{body: "json"}`, `{body: "none"}`, or `{body: "bytes", types}` with a raw endpoint's media types (`text/event-stream` for a stream). A redirect row's `answers` is empty, since a transport answers no status outside 2xx; its `statuses` keep the redirects a navigation follows. `decode(v, status)` decodes the body the answer's status declares and throws a `TypeError` on any other status.
- and for a `JSON` or `Raw` row, a function `notesRead(args, opts)` returning `globalThis.Promise<ClientResult<T, NotesReadError, S>>`, where `S` is the union of the row's success statuses as literals, so a caller narrows a success by its `status`.

```ts
export interface NotesSaveArgs {
  readonly id: string;
  readonly body: NoteEdit;
}

export function notesSave(args: NotesSaveArgs, opts?: ClientOpts): globalThis.Promise<ClientResult<Note, NotesSaveError, 200>> {
  return clientRequest<Note, NotesSaveError, 200>(notesSaveEndpoint.request(args), notesSaveEndpoint.decode, opts);
}
```

An event-stream or redirect endpoint gets its descriptor only, whose `request` names the URL to open or navigate to. The arguments object may be omitted when every member is optional. `ClientOpts` carries an optional `signal`, `timeoutMs` and `expect`, the account the screen was built for, which the function passes to the transport unchanged. A `Keyed` row's function takes `opts: KeyedOpts` instead, `ClientOpts` plus a required `attempt: {state: ActionState; request: Prepared}`, the action it sends, and returns `KeyedResult<T, E, S>`.

`ENDPOINTS` maps each endpoint's `Name` to its descriptor, sorted by name, so a test's fake server can answer every endpoint from the descriptors alone:

```ts
export const ENDPOINTS = {
  "notes.read": notesReadEndpoint,
  "notes.save": notesSaveEndpoint,
} as const;
```

### Several success statuses

A row with several successes decodes the body that the answer's status declares. Its descriptor's `decode` switches on the status, the primary first, then the row's `Successes` in order. Any other status throws a `TypeError`, which the transport reports as a decode failure. `T` is the union of the declared bodies in that order, with `undefined` for the bodiless status and each type listed once. This endpoint answers 201 for a new identity and 200 for an existing one:

```go
{
    Name: "users.register", Method: http.MethodPost, Path: "/users",
    Request:  reflect.TypeFor[wire.Register](),
    Status:   http.StatusCreated,
    Response: reflect.TypeFor[wire.Identity](),
    Successes: []httpwire.Success{
        {Status: http.StatusOK, Response: reflect.TypeFor[wire.Identity]()},
    },
},
```

```ts
export const usersRegisterEndpoint = {
  // name, method, path, codes, statuses ([201, 200]) and request as above
  decode: (v: unknown, status: number): Identity => {
    switch (status) {
      case 201:
        return decodeIdentity(v);
      case 200:
        return decodeIdentity(v);
      default:
        throw new globalThis.TypeError(`$: expected status 201 or 200, got ${status}`);
    }
  },
} as const;
```

`usersRegister` returns `ClientResult<Identity, UsersRegisterError, 201 | 200>`, since both bodies are `Identity`. An endpoint answering a `Nudge` at 200 and nothing at 204 returns `ClientResult<Nudge | undefined, …, 200 | 204>`. An endpoint with one success checks its one status the same way, and a bodiless one returns `undefined`.

## A table's access and headers

A row's fields also give its operation, its arguments and its descriptor:

- `security` from its `Access.Schemes`, the requirement list `httpwire.New` holds the document to: one Security Requirement Object per typed scheme the row names, each with the row's `Scope` as its role list (`[]` with none), plus an empty `{}` when the row also names a `SchemeNone` scheme; `[]` on a `Public` row and on a row admitted by `SchemeNone` schemes alone. `components.securitySchemes` holds each of the `Table`'s typed `Schemes` under its `Name`: `SchemeAPIKeyCookie` and `SchemeAPIKeyHeader` as an `apiKey` in a cookie or header named `Param`, `SchemeBearer` as `http` `bearer`, `SchemeMutualTLS` as `mutualTLS`; a `SchemeNone` scheme has no entry ([OAS 3.1.0](https://spec.openapis.org/oas/v3.1.0#security-scheme-object)).
- `x-access`, the `Access` as `{"class": "public" | "session" | "key" | "scoped", "scope"?, "recent_auth"?, "person_only"?, "https"?, "passive"?}`, a flag present only when set.
- `x-idempotency` on a `Keyed` row, `httpwire.PolicyOf`'s policy for it, the one `httpwire.New` holds the document to: `window_s` (the derived window in whole seconds), `scope: "credential,operation"`, `concurrent: "join"`, `kept: "success_and_effectful_refusals"`, and `result` when the row sets it. The row's descriptor, and so its `ENDPOINTS` entry, carries the same window as `idempotencyWindowMs`, `window_s` times 1000. The window is the longest the server keeps the first answer; whether a resend inside it is safe depends on the store, as [Callers that are not browsers](#callers-that-are-not-browsers) says.
- `x-person-only` `{"actions": [...], "description"}` on a `PersonOnly` row or one listing `PersonActions`; `x-shown-once: true` on a `ShownOnce` row.
- `x-reasons` `{"<code>": {"listed": [...], "open"?: true}}` from `Reasons`, and in the client `export interface NotesSaveReasons { readonly <code>: "a" | "b"; }`, an open set's type ending `| (string & {})`, so it takes any string while an editor still offers the listed ones.
- `x-client-floor`, the table's `ClientHeader`, at the document root.
- header parameters: `Idempotency-Key`, required on a `Keyed` row, 3 to 512 printable bytes (an RFC 9651 String around a key of 1 to 255 characters); `If-Match`, required on an `IfMatch` row, a string; `If-None-Match`, optional on a `Conditional` row, printable ASCII; `Wire-Version`, optional on every write, 16 printable bytes; and the `ClientHeader`, optional on every row, mount rows included.

An `IfMatch` row's function takes `ifMatch`, the tag a read answered. `request()` formats it with `ifMatchHeader` from `@cplieger/httpwire`, imported only when a row uses it, and answers `undefined` when the formatter refuses the value. The function passes that `undefined` to `clientRequest`, which answers `{ok: false, failure: "invalid", status: 0}` and sends nothing; on a `Keyed` row the transport stamps and registers that result with the attempt like any other, so the action settles from it. The generated function never builds a result itself. A `Keyed` row's key is no argument: the transport sends `Idempotency-Key` from the attempt's state. `Wire-Version` is the transport's and the client floor header a script's, so neither is an argument either.

A path argument is one segment, so `request()` also answers `undefined` for a string or enum placeholder that is empty, `.` or `..`, which a URL parser drops or pops ([WHATWG URL](https://url.spec.whatwg.org/#path-state)), or that holds a lone surrogate, which `encodeURIComponent` throws on; the function returns the same `invalid` result. Every other value is sent through `encodeURIComponent`, so `a.b`, `...` and `%2E` reach the binder as written. A number or boolean placeholder is never refused.

A `Conditional` row (a `Raw` GET whose 200 carries an `ETag`) also answers a bodiless `304` in the document. Its function and its `request()` take the validator, the `ETag` of the copy the page holds, as an optional second argument after the arguments object: `coversGet(args, ifNoneMatch?, opts?)` and `coversGetEndpoint.request(args, ifNoneMatch?)`. Given one, `request()` returns the transport's `ConditionalSpec` carrying it as `ifNoneMatch`, and the function's result is `ClientResult<…> | NotModified`, the arm the transport answers a 304 with. Without one, `request()` returns a plain `EndpointSpec` and the result has no 304 arm, and no other row's result holds one. The validator is no member of the arguments object, so an object passed as the arguments type never sends one its result type does not show.

## A table's client constants

After `ENDPOINTS`, a table's client exports, each `as const`:

- `ERROR_CODES`: each code of every row's union once, with its catalog `status` and `remediation`, `unsupported_media_type` at 415 among them on any row taking a body. A test's fake server answers its envelopes from it.
- `KINDS`: each of `Table.Kinds` to its source; `LOGGED_SOURCES`: each of `Table.Sources` with `Log`; `CHANGES`: each row with `Changes`, by row name, so a view knows which kinds to watch after a read.
- `FEED_VERSION`: on a table with `Sources` and a row named `events.stream`, `feedwire.Version` from the `sse/v2` module the build resolves. That row's operation carries the same value as `x-feed: {"version": N}`, so a change of frame format changes the wire version too. An app passes `FEED_VERSION` to `createFeed`, which refuses a parser of another format.

Every client exports `WIRE_VERSION`, the document's `wiregen.WireVersion` (`httpwire.WireVersion`: the first 16 hex characters of the SHA-256 of its normal form, which drops `summary`, `description`, `info` and each `x-error-codes` remediation). The transport compares it with each answer's `Wire-Version`, so an open page learns of a new build. The document is rendered before the client, which holds its hash.

## Validation

The table is validated before any file is written, and each failure is a named error from `Generate`. It rejects:

- an empty name or one with an empty dot-separated part, a name whose TypeScript name is not a valid, unreserved identifier, two names with one TypeScript name, or an emitted identifier that collides with another generated name (see [Identifiers](type-mapping.md#identifiers)).
- an unknown method, a kind httpwire does not define, or two rows with one method and path, placeholder names aside.
- two paths that differ only in placeholder names, such as `/a/{id}` and `/a/{name}`, which [OpenAPI forbids](https://spec.openapis.org/oas/v3.1.0#paths-object).
- a path that does not start with `/`, holds a character outside RFC 3986's path characters or a `%` not followed by two hex digits, or has a malformed, nested or repeated placeholder.
- `Params` set without placeholders or the reverse, a `Params` field that is optional or names no placeholder, or a URL argument that is not a scalar; a list in `Params`, a query list behind a pointer, of pointers or of a non-scalar, or one whose type has no `MaxItems`.
- two arguments of one name, such as a query field named `body` beside a body.
- a `Request` on a GET, `ContentTypes` anywhere but a `Raw` row or none on one, a content type that is no media type, carries parameters or is listed twice, or a `Stream` or `Redirect` row that is not a GET.
- a success after the first with no status, a status listed twice, a status that does not fit the kind or its place (an event stream's first success other than 200), or a body its status or kind cannot carry or none where its status needs one. Each error names the row, the status and the fix.
- a `Table` beside `Events`, without `WithOpenAPIFiles`, underived (a row with no `Errors`, or no `Catalog`), with a code its catalog lacks, with an event name of two data types, with a scheme whose name holds a character outside ASCII letters, digits, `.`, `-` and `_` or whose `Kind` httpwire does not define, or with a `ClientHeader` naming `Idempotency-Key`, `If-Match`, `If-None-Match` or `Wire-Version`, or with a row declaring `Headers`, whose header parameters wiregen does not write yet.
- an error code that is not lower snake case or is listed twice on one row.
- a `WithServers` server with no URL, a placeholder no variable defines, a variable its URL does not use, a variable with no `Default` or one outside its `Enum`, or a URL or value holding a query, fragment, space, control character, double quote, any of ``<>\^`|``, a brace in a value or a `%` that starts no percent-encoding ([OAS 3.2.0](https://spec.openapis.org/oas/v3.2.0#server-variable-object)), or whose URL, under any combination of its variables' values, does not parse as a URL reference or has an authority with no host, such as `http://:8119`; a server whose values combine more than 1024 ways is refused.

## Transport module

The generated client calls `@cplieger/reactive/fetch`, which implements this contract; `WithTransportImport` names another module. Any module the client imports must export:

- `type EndpointSpec<S extends number = number, M extends HttpMethod = HttpMethod> = {method: M, path, operation: string, headers?, body?: {kind: "json", value: unknown}, answers: Readonly<Record<S, AnswerShape>>, codes: readonly string[], noEffect: readonly string[]}`, and `ConditionalSpec<S>`, a GET spec that always carries `ifNoneMatch: string`, where `type AnswerShape = {body: "none"} | {body: "json"} | {body: "bytes", types: readonly string[]}`.
- `type ClientResult<T, E extends string, S extends number = number>`: on success `{ok: true, status: S, data: T, headers}`; on an error envelope whose code is in `spec.codes`, `{ok: false, failure: "http", status, code: E, envelope, headers}`; otherwise `{ok: false, failure, status, envelope?, headers?}`, where `failure` is `network`, `timeout`, `cancelled`, `invalid` or `decode`.
- `type Expect = {account: string; generation: number}`, and the action-state types `ActionState` and `Prepared`.
- `type NotModified = {ok: true; status: 304; notModified: true; headers}`.
- `type KeyedResult<T, E extends string, S extends number = number>`: a `ClientResult<T, E, S>` arm with a required `attempt: {key, account, binding, revision, nonce}`, which the transport registers once for the object it returns.
- `clientRequest<T, E extends string, S extends number = number>(spec: EndpointSpec<S> | undefined, decode: (v: unknown, status: number) => T, opts?: {signal?: AbortSignal; timeoutMs?: number; expect?: Expect; attempt?: {state: ActionState; request: Prepared}}): Promise<ClientResult<T, E, S>>`, with `S` inferred from the spec's `answers`, an overload taking a `ConditionalSpec<S>` or a GET `EndpointSpec<S>` returning `Promise<ClientResult<T, E, S> | NotModified>` and one whose `opts.attempt` is required returning `Promise<KeyedResult<T, E, S>>`.

`clientRequest` answers `invalid` without sending for an `undefined` spec. It sends the request, a `Keyed` attempt's `Prepared` request as prepared rather than the live spec, adds `Wire-Version` on every method but GET and, with `opts.attempt`, `Idempotency-Key` from the attempt's state, and decodes a 2xx body with `decode(body, response.status)`, reading it as `spec.answers` declares for that status: a `Blob` for `bytes`, the parsed JSON for `json`, `undefined` for `none`. A `types` entry carries no parameters, and the transport compares a media type by type and subtype alone. A `decode` that throws, which includes an undeclared status, is a `decode` failure, and so is an error body that is no envelope or whose code `spec.codes` does not list. A spec carrying `ifNoneMatch` is sent with it as `If-None-Match`, and a 304 to it answers `{ok: true, status: 304, notModified: true, headers}` before any success check or body read; a 304 to any other spec is a `decode` failure. A failure is returned, never thrown. A module exporting only `EndpointSpec` is enough when the table has no `JSON` or `Raw` row.

## Callers that are not browsers

A CLI, a script or an agent calling the API reads the same document, and these rules keep it working across server upgrades without running a write twice:

- On a write that is not `Keyed`, send no `Wire-Version` unless you reload on a mismatch. The value is the hash of the whole document's normal form, so any change to the wire gives a new one. A write that names an old value answers `wire_mismatch` (409), which tells a browser page to reload; a request that names none is never refused for its version. A long-running caller that sends the value it was built with gets `wire_mismatch` on every write after the next upgrade. The `@cplieger/reactive/fetch` transport sends it, because a page reloads; a TypeScript caller that does not reload generates its client with `WithTransportImport` naming a transport that leaves it out. Never resend such a write by code: when its answer is lost, read the outcome instead.
- Branch on the envelope's `code`, never on the status or the `message`. Several codes share one status, and the message is text for a person, which may change without a new wire version. Each status's response lists its codes under `x-error-codes`, each with that status and whether the refused request had no effect.
- A caller that resends a `Keyed` write on its own sends the `Wire-Version` of the document it was built from, so a server whose policy changed answers `wire_mismatch` instead of the caller trusting an old `window_s`. It resends only with the same `Idempotency-Key`, under the same credential, to the same server, and well inside `window_s` seconds of the first send.
- A resend inside the window replays the first answer or joins its run: every `Keyed` row keeps its records in the app's durable store (`httpwire.IdempotencyOptions.Store`), across restarts, until the record expires. A resend past that answers `idempotency_record_expired`, one under another credential `idempotency_credential_changed`, and one whose first run the store never confirmed `outcome_unknown`; on each, read the outcome instead of resending.
- A Go caller of a `Keyed` row on an httpwire release that exports `Dispatch` and `MayResend` sends through `httpwire.Dispatch`, which sends each attempt once, and resends only when `httpwire.MayResend` holds for the first send's policy, time, credential and wire version; it keeps the original request, base URL, credential and wire version for every resend.

## The OpenAPI document

`WithOpenAPIFiles` writes the table as an OpenAPI 3.1 document, in the JSON Schema 2020-12 dialect:

- each row is an operation, `operationId` its name, with its `Summary`, `Description` and the `x-` members [A table's access and headers](#a-tables-access-and-headers) lists.
- its path, query and header parameters (a query list as an array with `maxItems`, `style: form` and `explode: true`), and its request body as a reference to the request form of its type.
- its success responses, each at its status: a JSON schema, one content entry per media type of a raw body, `text/event-stream` with `x-events` naming each event's data schema, a redirect's `Location` header, or no content for a bodiless success.
- its errors grouped by status, each with the `Envelope` schema and `x-error-codes` mapping each code to its catalog entry.
- `security` from the row's `Access.Schemes`, one Security Requirement Object per typed scheme, each with the row's scope as its role list (`[{"session": ["chats:read"]}, {"key": ["chats:read"]}]`), `[]` for a public row, and the `Table`'s typed `Schemes` as `components.securitySchemes`. A role list may name roles for every scheme type in OAS 3.1.
- the root `servers` from `WithServers`, when given. The TypeScript client still calls same-origin paths.

[Type mapping](type-mapping.md#null-and-presence) covers how each type becomes a component.
