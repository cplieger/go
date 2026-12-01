# Typed HTTP client

This page is for a developer whose front end calls a Go JSON API. It shows how to hand wiregen your httpwire table, or put your HTTP endpoints in the registry by hand, so wiregen writes a typed client and an OpenAPI document from the same table your server binds its routes from.

## Generating from an httpwire table

`Registry.Table` takes the table `httpwire.Derive` answers, the one the server's `httpwire.New` binds, so the generator and the binder read one derivation. `Generate` leaves it unchanged and turns each row, each mount's rows last, into one `Endpoint`:

- `Name`, `Method`, `Summary` and `Description` as the row states them, and `Path` as the table's `Prefix` then the row's `Path`, the full path `httpwire.New` serves; `Params`, `Query` and `Request` as the types of the row's `reflect.Type`s.
- `Successes`: the row's primary, `{Status, Response}`, then each of the row's `Successes` in order. A slice response of a named element type is that element with `Array` set.
- `Kind`: `httpwire.JSON` is `KindJSON`, `Raw` `KindRaw`, `Stream` `KindEventStream` and `Redirect` `KindRedirect`, with the row's `ContentTypes`.
- `Errors`: the row's derived `Errors`, in their order, each at its catalog status, its `x-error-codes` entry `{"status", "no_effect", "remediation"}` from `Catalog.Lookup`. A code the catalog lacks is refused naming the row and the code.
- a stream row's `Events`, each its own: the operation's `x-events` lists that row's events, and the events module every row's. One event name on two rows must carry one data type.

`ErrorEnvelope` is `httpwire.Envelope`, and every type a row names joins the registry as if listed in `Types`. A `Table` comes with no `Endpoints`, `Events` or `ErrorEnvelope`, and needs `WithOpenAPIFiles`, since the binder validates every request against the document and its hash is the client's `WIRE_VERSION`. `OpenAPI.SecuritySchemes` declares the two schemes the access classes name: `session`, an `apiKey` in a cookie whose name the app picks, and `key`, an `http` `bearer` scheme. [A table's access and headers](#a-tables-access-and-headers) and [A table's client constants](#a-tables-client-constants) list what a row adds beyond a hand-filled endpoint.

An app serving two tables, such as its product API and a host's own, runs `Generate` once per table, each with its own TS directory and document, and passes each server its own document: a document lists only its table's rows, and `httpwire.New` refuses one whose operations and rows differ.

## The endpoint table

A registry with no `Table` lists its endpoints by hand. The table is authoritative: build the server's routes, the client and the document from the same values, so no second route list can drift from it.

```go
type Endpoint struct {
    Extensions  map[string]any // OpenAPI x- members of the operation
    Params      Type           // the path placeholders' struct
    Query       Type           // the query string's struct
    Request     Type           // the JSON request body
    Name        string         // the operationId: "notes.read"
    Method      string         // GET, POST, PUT, PATCH or DELETE
    Path        string         // "/api/items/{id}"
    ContentTypes []string      // the 2xx media types; KindRaw only, and one or more there
    Summary     string
    Description string
    Headers     []Header
    Errors      []ErrorRef
    Security    []SecurityRequirement // the operation's alternatives, in order; nil: public
    Servers     []Server              // the servers it answers on; nil: the document's
    Successes   []Success             // the success responses, the first the primary
    Kind        Kind                  // KindJSON, KindRaw, KindEventStream or KindRedirect
}

type Success struct {
    Response Type // the JSON body; zero: none
    Status   int  // zero on the first entry only: the kind's default
    Array    bool // the body is a JSON array of Response
}

type ErrorRef struct {
    Extensions map[string]any // OpenAPI x- members of the code's entry
    Code       string         // lower snake case
    Status     int            // 400 to 599
}

// SecurityRequirement maps each scheme a request must satisfy together to its
// role list; nil emits [], and an empty requirement makes security optional.
type SecurityRequirement map[string][]string

type Server struct {
    Variables   map[string]ServerVariable // one per {name} in URL
    URL         string
    Description string
}

type ServerVariable struct {
    Default     string // required; one of Enum when Enum is set
    Description string
    Enum        []string
}

type Header struct {
    Name, Arg, Description string // Arg: the TS argument's name
    MinBytes, MaxBytes     int    // printable ASCII, so bytes are characters
    Required               bool
}
```

Every type the table names is generated as if listed in `Types`.

- `Params` holds the path placeholders: its fields' wire names are exactly the `Path`'s `{name}` segments, each required. `Params` and `Query` hold string, number, boolean, enum and `time.Time` fields. A `Query` field may also be a list: a slice type of one of those with a `MaxItems() int` method of at least 1 (see [Bounds](type-mapping.md#bounds)), optional through `omitempty` and never behind a pointer. The client takes it as a readonly array and sends one `name=value` per element, in order; the document's parameter is an array with `maxItems` and `style: form`, `explode: true`, which the binder decodes occurrence by occurrence.
- `Kind` is required:
  - `KindJSON` answers each success's `Response` as JSON, or no body when it is zero.
  - `KindRaw` answers a body of one of `ContentTypes`, each a `type/subtype` media type listed once, which the client reads as a `Blob`.
  - `KindEventStream` answers `text/event-stream` carrying `Registry.Events`.
  - `KindRedirect` answers a redirect a browser navigation follows.
- `Successes` lists the success responses an endpoint answers, each with its own body, the first the primary. With no `Successes`, or a zero `Status` on the first, the primary answers its kind's default: 200, 204 for a `KindJSON` endpoint with no `Response`, and 302 for a redirect. Every later entry states its `Status`, and no status is listed twice. Only `KindJSON` sets `Response` or `Array`. What each kind allows:
  - `KindJSON`: a 2xx other than 205 with a `Response`, or a 204 with none.
  - `KindRaw`: a first success answering a `ContentTypes` body at a 2xx other than 204 and 205, then only a 204 with no body, because the transport reads every 2xx of a raw endpoint as a `Blob`.
  - `KindEventStream`: a first success of 200, the only status an `EventSource` reads a stream from, then only a 204 with no body, which it reads as "stop reconnecting" ([HTML](https://html.spec.whatwg.org/multipage/server-sent-events.html)).
  - `KindRedirect`: 301, 302, 303, 307 or 308, with no body.
- A code means one thing across the registry, so every endpoint listing it gives the same `Status` and `Extensions`.
- `Name` is the operation's `operationId` and its `ENDPOINTS` key. Its TypeScript name joins its dot-separated parts, each part after the first starting with a capital: `notes.read` is `notesRead`. That name must be a valid TypeScript identifier and no reserved word, and no two endpoints may share it.

## The generated client

`client.gen.ts` holds, for each endpoint, under its TypeScript name (`notesRead` below):

- `NotesReadArgs`, a readonly interface of its path parameters, query fields, `body` and header arguments. A parameter or query field keeps its field's JSDoc, and a header argument takes its `Description` as JSDoc.
- `NotesReadError`, the union of its error codes.
- `notesReadEndpoint`, a descriptor `{name, method, path, codes, statuses, request(args), decode}`. `path` is the template with its `{name}` placeholders, and `statuses` the success statuses, the primary first. `request` returns the transport's `EndpointSpec`, or `undefined` when an argument is refused (below): placeholders percent-encoded, the query folded into `path` with undefined values skipped and a list sent as one `name=value` per element, the formatted and declared headers when given, a JSON body as `{kind: "json", value}`, `answers`, `ifNoneMatch` when given, and `codes`, the error union's members. `answers` maps each success status to its body: `{body: "json"}`, `{body: "none"}`, or `{body: "bytes", types}` with a raw endpoint's media types (`text/event-stream` for a stream). `decode(v, status)` decodes the body the answer's status declares and throws a `TypeError` on any other status.
- and for `KindJSON` and `KindRaw` endpoints, a function `notesRead(args, opts)` returning `globalThis.Promise<ClientResult<T, NotesReadError>>`.

```ts
export interface NotesSaveArgs {
  readonly id: string;
  readonly body: NoteEdit;
}

export function notesSave(args: NotesSaveArgs, opts?: ClientOpts): globalThis.Promise<ClientResult<Note, NotesSaveError>> {
  return clientRequest<Note, NotesSaveError>(notesSaveEndpoint.request(args), notesSaveEndpoint.decode, opts);
}
```

An event-stream or redirect endpoint gets its descriptor only, whose `request` names the URL to open or navigate to. The arguments object may be omitted when every member is optional. `ClientOpts` carries an optional `signal` and `timeoutMs`, which the function passes to the transport.

`ENDPOINTS` maps each endpoint's `Name` to its descriptor, sorted by name, so a test's fake server can answer every endpoint from the descriptors alone:

```ts
export const ENDPOINTS = {
  "notes.read": notesReadEndpoint,
  "notes.save": notesSaveEndpoint,
} as const;
```

### Several success statuses

An endpoint with several `Successes` decodes the body that the answer's status declares. Its descriptor's `decode` switches on the status, in the order of `Successes`. Any other status throws a `TypeError`, which the transport reports as a decode failure. `T` is the union of the declared bodies in that order, with `undefined` for the bodiless status and each type listed once. This endpoint answers 201 for a new identity and 200 for an existing one:

```go
{
    Name: "users.register", Method: http.MethodPost, Path: "/v1/users", Kind: wiregen.KindJSON,
    Request: wiregen.TypeRef[wire.Register](),
    Successes: []wiregen.Success{
        {Status: http.StatusCreated, Response: wiregen.TypeRef[wire.Identity]()},
        {Status: http.StatusOK, Response: wiregen.TypeRef[wire.Identity]()},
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

`usersRegister` returns `ClientResult<Identity, UsersRegisterError>`, since both bodies are `Identity`. An endpoint answering a `Nudge` at 200 and nothing at 204 returns `ClientResult<Nudge | undefined, …>`. An endpoint with one success checks its one status the same way, and a bodiless one returns `undefined`.

## Declared headers

A `Header` is a typed string argument of its endpoint's function, named `Arg`, which the descriptor puts in `EndpointSpec.headers` under `Name`. It is also a header parameter in the OpenAPI document with `minLength`, `maxLength` and the printable-ASCII pattern `httpwire.PatternHeader`. An endpoint without the header has no such argument, so `tsc` refuses a call that passes one.

## A table's access and headers

A `Registry.Table` row's fields give its operation, its arguments and its descriptor more than a hand-filled `Endpoint` holds:

- `security` from its `Access` class, over the schemes `session` (an `apiKey` in a cookie) and `key` (an `http` `bearer` scheme), which `OpenAPI.SecuritySchemes` must declare: `Public` is `[]`, `Session` `[{"session": []}]`, `Key` `[{"key": [scope]}]` (`[]` with no scope), and `Scoped` `[{"session": []}, {"key": [scope]}]`.
- `x-access`, the `Access` as `{"class": "public" | "session" | "key" | "scoped", "scope"?, "recent_auth"?, "person_only"?, "https"?, "passive"?}`, a flag present only when set.
- `x-idempotency` on a `Keyed` row, `httpwire.PolicyOf`'s policy for it, the one `httpwire.New` holds the document to: `window_s` (the derived window in whole seconds), `scope: "credential,operation"`, `concurrent: "join"`, `kept: "success_and_effectful_refusals"`, and `max_kept` and `result` when the row sets them. The row's descriptor, and so its `ENDPOINTS` entry, carries the same window as `idempotencyWindowMs`, `window_s` times 1000, so a client knows how long a resend with one key still joins or replays the first run.
- `x-person-only` `{"actions": [...], "description"}` on a `PersonOnly` row or one listing `PersonActions`; `x-shown-once: true` on a `ShownOnce` row.
- `x-reasons` `{"<code>": {"listed": [...], "open"?: true}}` from `Reasons`, and in the client `export interface NotesSaveReasons { readonly <code>: "a" | "b"; }`, an open set's type ending `| (string & {})`, so it takes any string while an editor still offers the listed ones.
- `x-client-floor`, the table's `ClientHeader`, at the document root.
- header parameters: `Idempotency-Key`, required on a `Keyed` row, 3 to 512 printable bytes (an RFC 9651 String around a key of 1 to 255 characters); `If-Match`, required on an `IfMatch` row, a string; `If-None-Match`, optional on a `Conditional` row, printable ASCII; `Wire-Version`, optional on every write, 16 printable bytes; and the `ClientHeader`, optional on every row, mount rows included.

A `Keyed` row's function takes `idempotencyKey`, the raw key, and an `IfMatch` row's takes `ifMatch`, the tag a read answered. `request()` formats each with `idempotencyKeyHeader` or `ifMatchHeader` from `@cplieger/httpwire`, imported only when a row uses it, and answers `undefined` when the formatter refuses the value; the function then returns `{ok: false, failure: "invalid", status: 0}` and sends nothing. `Wire-Version` is the transport's and the client floor header a script's, so neither is an argument.

A path argument is one segment, so `request()` also answers `undefined` for a string or enum placeholder that is empty, `.` or `..`, which a URL parser drops or pops ([WHATWG URL](https://url.spec.whatwg.org/#path-state)); the function returns the same `invalid` result. Every other value is sent through `encodeURIComponent`, so `a.b`, `...` and `%2E` reach the binder as written. A number or boolean placeholder is never refused.

A `Conditional` row (a `Raw` GET whose 200 carries an `ETag`) also answers a bodiless `304` in the document. Its function takes an optional `ifNoneMatch`, the `ETag` of the copy the page holds, which `request()` puts in the spec's `ifNoneMatch` only when given. Its result type is `ClientResult<…>` widened by `{ok: true; status: 304; notModified: true; headers}`, the arm the transport answers a 304 with; no other row's result holds it.

## A table's client constants

After `ENDPOINTS`, a table's client exports, each `as const`:

- `ERROR_CODES`: each code of every row's union once, with its catalog `status` and `remediation`, `unsupported_media_type` at 415 among them on any row taking a body. A test's fake server answers its envelopes from it.
- `KINDS`: each of `Table.Kinds` to its source; `LOGGED_SOURCES`: each of `Table.Sources` with `Log`; `CHANGES`: each row with `Changes`, by row name, so a view knows which kinds to watch after a read.
- `FEED_VERSION`: on a table with `Sources` and a row named `events.stream`, `feedwire.Version` from the `sse/v2` module the build resolves. That row's operation carries the same value as `x-feed: {"version": N}`, so a change of frame format changes the wire version too. An app passes `FEED_VERSION` to `createFeed`, which refuses a parser of another format.

Any client whose run writes a document, a table's or a hand-filled registry's, exports `WIRE_VERSION`, the document's `wiregen.WireVersion` (`httpwire.WireVersion`: the first 16 hex characters of the SHA-256 of its normal form, which drops `summary`, `description`, `info` and each `x-error-codes` remediation). The transport compares it with each answer's `Wire-Version`, so an open page learns of a new build. The document is rendered before the client, which holds its hash.

## Validation

The table is validated before any file is written, and each failure is a named error from `Generate`. It rejects:

- an empty name or one with an empty dot-separated part, a name whose TypeScript name is not a valid, unreserved identifier, two names with one TypeScript name, or an emitted identifier that collides with another generated name (see [Identifiers](type-mapping.md#identifiers)).
- an unknown method, a missing or unknown kind, or two endpoints with one method and path, placeholder names aside.
- two paths that differ only in placeholder names, such as `/a/{id}` and `/a/{name}`, which [OpenAPI forbids](https://spec.openapis.org/oas/v3.1.0#paths-object).
- a path that does not start with `/`, holds a character outside RFC 3986's path characters or a `%` not followed by two hex digits, or has a malformed, nested or repeated placeholder.
- `Params` set without placeholders or the reverse, a `Params` field that is optional or names no placeholder, or a URL argument that is not a scalar; a list in `Params`, a query list behind a pointer, of pointers or of a non-scalar, or one whose type has no `MaxItems`.
- two arguments of one name, such as a query field named `body` beside a body.
- a `Request` on a GET, `ContentTypes` anywhere but a raw endpoint or none on one, a content type that is no media type, carries parameters or is listed twice, an event-stream or redirect endpoint that is not a GET, or a redirect with headers.
- a success after the first with no status, a status listed twice, a status that does not fit the kind or its place (an event stream's first success other than 200), a body its status or kind cannot carry or none where its status needs one, or `Array` without a `Response`. Each error names the endpoint, the status and the fix.
- a header whose name is not an RFC 9110 token, whose `Arg` is not an identifier, or whose byte bounds are inverted, or a header or `Arg` declared twice.
- a `Table` beside `Endpoints`, `Events` or `ErrorEnvelope`, without `WithOpenAPIFiles`, underived (a row with no `Errors`, or no `Catalog`), with a code its catalog lacks, with an event name of two data types, without the `session` and `key` security schemes, or with a `ClientHeader` naming `Idempotency-Key`, `If-Match`, `If-None-Match` or `Wire-Version`, or with a row declaring `Headers`, whose header parameters wiregen does not write yet.
- an error code that is not lower snake case, is listed twice, has a status outside 400 to 599, or differs from another endpoint's listing, or an extension key that does not start with `x-`.

## Transport module

The generated client calls `@cplieger/reactive/fetch`, which implements this contract; `WithTransportImport` names another module. Any module the client imports must export:

- `type EndpointSpec = {method, path, headers?, body?: {kind: "json", value: unknown}, answers: Readonly<Record<number, AnswerShape>>, ifNoneMatch?: string, codes: readonly string[]}`, where `type AnswerShape = {body: "none"} | {body: "json"} | {body: "bytes", types: readonly string[]}`.
- `type ClientResult<T, E extends string>`: on success `{ok: true, status, data: T, headers}`; on an error envelope whose code is in `spec.codes`, `{ok: false, failure: "http", status, code: E, envelope, headers}`; otherwise `{ok: false, failure, status, envelope?, headers?}`, where `failure` is `network`, `timeout`, `cancelled`, `invalid` or `decode`.
- `clientRequest<T, E extends string>(spec: EndpointSpec, decode: (v: unknown, status: number) => T, opts?: {signal?: AbortSignal; timeoutMs?: number}): Promise<ClientResult<T, E>>`.

`clientRequest` sends the request, adds `Wire-Version` on every method but GET, and decodes a 2xx body with `decode(body, response.status)`, reading it as `spec.answers` declares for that status: a `Blob` for `bytes`, the parsed JSON for `json`, `undefined` for `none`. A `types` entry carries no parameters, and the transport compares a media type by type and subtype alone. A `decode` that throws, which includes an undeclared status, is a `decode` failure, and so is an error body that is no envelope or whose code `spec.codes` does not list. A spec carrying `ifNoneMatch` is sent with it as `If-None-Match`, and a 304 to it answers `{ok: true, status: 304, notModified: true, headers}` before any success check or body read; a 304 to any other spec is a `decode` failure. A failure is returned, never thrown. A module exporting only `EndpointSpec` is enough when the table has no `KindJSON` or `KindRaw` endpoint.

## The OpenAPI document

`WithOpenAPIFiles` writes the table as an OpenAPI 3.1 document, in the JSON Schema 2020-12 dialect:

- each endpoint is an operation, `operationId` its name, with its `Summary`, `Description` and `Extensions`.
- its path, query and header parameters (a query list as an array with `maxItems`, `style: form` and `explode: true`), and its request body as a reference to the request form of its type.
- its success responses, each at its status: a JSON schema, one content entry per media type of a raw body, `text/event-stream` with `x-events` naming each event's data schema, a redirect's `Location` header, or no content for a bodiless success.
- its errors grouped by status, each with the `ErrorEnvelope` schema and `x-error-codes` mapping each code to its extensions.
- `security` from `Endpoint.Security`, one Security Requirement Object per alternative, in order, each scheme with its role list (`[{"session": []}, {"apiKey": ["chats:read"]}]`), `[]` for a public endpoint, and `OpenAPI.SecuritySchemes` as `components.securitySchemes`. A role list holds the role names, such as an API key's scopes, that OAS 3.1 allows for the `http`, `apiKey` and `mutualTLS` schemes wiregen declares.
- `servers` from `Endpoint.Servers`, when set, overriding the document's for that operation. The TypeScript client still calls same-origin paths.

[Type mapping](type-mapping.md#null-and-presence) covers how each type becomes a component.
