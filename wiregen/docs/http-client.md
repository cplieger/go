# Typed HTTP client

This page is for a developer whose front end calls a Go JSON API. It shows how to hand wiregen your httpwire table, so wiregen writes a typed client and an OpenAPI document from the same table your server binds its routes from. The table is the one route list: a registry with no `Table` writes types, decoders and events only, and no client.

## Generating from an httpwire table

`Registry.Table` takes the table `httpwire.Derive` answers, the one the server's `httpwire.New` binds, so the generator and the binder read one derivation. `Generate` leaves it unchanged and turns each row into one operation and, for a `JSON` or `Raw` row, one client function. A row that its adapter admits itself (`httpwire.AdapterUse.Admits`) becomes an operation alone, and the TypeScript files leave it out ([A table's access and headers](#a-tables-access-and-headers)). A row gives:

- its name, method, `Summary` and `Description` as the row states them, and its path as `table.Path(row)` answers it, the path `httpwire.New` serves (the table's `Prefix` then the row's `Path`, or a `/.well-known/` row's own `Path`); `Params`, `Query` and `Request` as the types of the row's `reflect.Type`s.
- its successes: the row's primary, `Status` and `Response`, then each of the row's `Successes` in order. A slice response of a named element type is a JSON array of that element; a slice of pointers (`[]*T`) types, decodes and documents each element as `T` or `null`, as `encoding/json` writes a nil element.
- its kind: `httpwire.JSON` answers JSON, `Raw` a body of one of the row's `ContentTypes`, `Stream` `text/event-stream`, `Redirect` a redirect, and `Socket` opens a WebSocket.
- its errors: the row's derived `Errors`, in their order, each at its catalog status, its entry `{"status", "no_effect", "remediation"}` from `Catalog.Lookup`, with `"pre_lookup": true` added where `Catalog.PreLookup` flags the code and `"adapter"` naming the adapter whose code set gave it (`Catalog.Adapter`), under `x-error-codes` at the document's root. That status's response lists the row's codes, at `responses["<status>"]["x-error-codes"]`. `Derive` refuses a code the catalog lacks.
- its findings: the codes that stand at a field and are no answer (`httpwire.Spec.Finding`), at `responses["400"]["x-finding-codes"]`, and for a row that answers a `Checked`, as each check does, at `responses["200"]["x-finding-codes"]`, there with the codes it warns with. `x-findings` at the document's root says what each means, as `{"remediation", "adapter"?}`. errcode's eight field codes are in neither, since they can stand at every field.
- a stream row's `Events`, each its own: `responses["200"].content["text/event-stream"]["x-events"]` lists that row's events, and the events module every row's. One event name on two rows must carry one data type.

Every error body is `httpwire.Envelope`, and every type a row names joins the document and the TypeScript files as if listed in `Types`, but for a type that only rows an adapter admits reach, which joins the document alone. A registry with a `Table` sets no `Events`, and needs `WithOpenAPIFiles` and `WithReferenceFiles` ([The API reference](reference.md)), since `httpwire.New` requires the document, and serves it. The security schemes are the table's typed `Schemes` its rows name. [A table's access and headers](#a-tables-access-and-headers) and [A table's client constants](#a-tables-client-constants) list what else a row adds.

An app serving two tables on two listeners, such as its product API under `/api` and a root operations table with `/healthz` and `/metrics`, runs `Generate` once per table, each with its own TS directory and document, and passes each server its own document: a document lists only its table's rows, and `httpwire.New` serves and hashes the one it is given. The document has no `servers`, so each path is relative to where the document is served (OAS 3.1, [OpenAPI Object](https://spec.openapis.org/oas/v3.1.0#openapi-object)), and the TypeScript client calls same-origin paths.

A table that serves its own document mounts `document.get` from `httpwire.DescriptionAdapter()`. wiregen writes it as an ordinary Raw GET row: `GET /openapi.json` under the table's `Prefix`, answering `application/json`, with a client function returning a `Blob`. The row answers exactly the bytes `httpwire.WithSchema` was given, so a listener serves the document `Generate` wrote for its table.

## What a row may hold

- `Params` holds the path placeholders: its fields' wire names are exactly the `Path`'s `{name}` segments, each required. `Params` and `Query` hold string, number, boolean, enum and `time.Time` fields. A `Query` field may also be a list: a slice type of one of those with a `Count() (lo, hi int)` method (see [Bounds](type-mapping.md#bounds)), optional through `omitempty` and never behind a pointer. The client takes it as a readonly array and sends one `name=value` per element, in order. A present list outside its `Count` answers `invalid` with nothing sent, and an optional list left empty sends nothing and is not counted; the document's parameter is an array with `minItems`, `maxItems` and `style: form`, `explode: true`, which the binder decodes occurrence by occurrence.
- A `Raw` row's `ContentTypes` are `type/subtype` media types, each listed once, which the client reads as a `Blob`.
- With no `Status`, the primary answers its kind's default: 200, 204 for a `JSON` row with no `Response`, and 302 for a redirect. Every later success states its `Status`, and no status is listed twice. What each kind allows:
  - `JSON`: a 2xx other than 205 with a `Response`, or a 204 or a 202 with none. A 202 with no body is work accepted and not yet done ([RFC 9110](https://www.rfc-editor.org/rfc/rfc9110#section-15.3.3)), and the client reads it as it reads a 204, returning `undefined`.
  - `Raw`: a first success answering a `ContentTypes` body at a 2xx other than 204 and 205, then only a 204 with no body, because the transport reads every 2xx of a raw row as a `Blob`.
  - `Stream`: a first success of 200, the only status an `EventSource` reads a stream from, then only a 204 with no body, which it reads as "stop reconnecting" ([HTML](https://html.spec.whatwg.org/multipage/server-sent-events.html)).
  - `Redirect`: 301, 302, 303, 307 or 308, with no body.
  - `Socket`: 101, from which on the connection is a WebSocket.
- The row's name is the operation's `operationId` and its `ENDPOINTS` key. Its TypeScript name joins its parts split on `.` and `_`, each part after the first starting with a capital: `notes.get` is `notesGet` and `toasts.mark_seen` is `toastsMarkSeen`. That name must be a valid TypeScript identifier and no reserved word, and no two rows may share it. On a run writing TypeScript, its `Query` wire names must be TypeScript identifiers too, since the client function takes them as its arguments object's members.

## The generated client

`client.gen.ts` holds `WIRE_VERSION`, the version of the API it was built for, and for each endpoint, under its TypeScript name (`notesGet` below):

- `NotesGetArgs`, a readonly interface of its path parameters, query fields, `body` and the formatted header arguments a row's fields give it. `body` is the `Request` type, or a `Blob` on a row with `RequestTypes`, which also takes `bodyType`, one of those media types, when it lists more than one. A parameter or query field keeps its field's JSDoc.
- `NotesGetError`, the union of its error codes.
- `NotesGetFieldCode`, the codes an entry of its refusal's `fields` may carry: `NotesGetError` and httpwire's eight field codes (`malformed`, `required`, `unknown`, `enum`, `union`, `range`, `pattern`, `duplicate`).
- `notesGetEndpoint`, a descriptor `{name, method, path, codes, statuses, request(args), decode}`. `path` is the template with its `{name}` placeholders, and `statuses` the success statuses, the primary first. `request` returns the transport's `EndpointSpec<S, M>`, `S` the 2xx statuses of `answers` and `M` the method, both as literals (`never` for a redirect row's empty `answers`), or `undefined` when an argument is refused (below): placeholders percent-encoded, the query folded into `path` with undefined values skipped, an optional field read only when it is an own property of the arguments (so an omitted `__proto__` or `constructor` sends nothing), and a list sent as one `name=value` per element, `operation` (the row's name, its `operationId`), `route`, the row's method and path pattern as the document lists the operation (`GET /api/notes/{id}`), the formatted headers when given, a JSON body as `{kind: "json", value}` and a `RequestTypes` body as `{kind: "bytes", value, type}`, `type` the row's one media type or `bodyType`, `answers`, `setsAccount: true` on a `SetsCredential` row, whose answer can set or clear the session, `ifNoneMatch` when a `Public` conditional row's validator is given, `wire`, the client's `WIRE_VERSION`, `codes`, the error union's members, `noEffect`, the members whose catalog entry is `NoEffect`, and `preLookup`, the members whose `x-error-codes` entry carries `pre_lookup: true` (the catalog's `PreLookup`), each in the union's order. `answers` maps each 2xx success status to its body: `{body: "json"}`, `{body: "none"}`, or `{body: "bytes", types}` with a raw endpoint's media types (`text/event-stream` for a stream). A redirect row's `answers` is empty, since a transport answers no status outside 2xx; its `statuses` keep the redirects a navigation follows. `decode(v, status)` decodes the body the answer's status declares and throws a `TypeError` on any other status.
- and for a `JSON` or `Raw` row but a `SetsCredential` GET, which only a navigation reaches (an OIDC callback), a function `notesGet(args, opts)` returning `globalThis.Promise<ClientResult<T, NotesGetError, S>>`, where `S` is the union of the row's success statuses as literals, so a caller narrows a success by its `status`.

```ts
export interface NotesSaveArgs {
  readonly id: string;
  readonly body: NoteEdit;
}

export function notesSave(args: NotesSaveArgs, opts?: ClientOpts): globalThis.Promise<ClientResult<Note, NotesSaveError, 200>> {
  return clientRequest<Note, NotesSaveError, 200>(buildSpec(() => notesSaveEndpoint.request(args)), notesSaveEndpoint.decode, opts);
}
```

An event-stream or redirect endpoint gets its descriptor only, whose `request` names the URL to open or navigate to. A `Socket` endpoint gets its descriptor and a function that gives the address, such as `terminalsOpenAddress({ id }, account)`, for `new WebSocket()`. `account` is the hint the screen was built for, which goes into the address as `account_expect`, and is left out on a row that is `Public` or for API keys alone. The answer is `undefined` for an argument that no address holds. Why a socket did not open says the call beside it, `terminalsOpenCheck({ id }, { expect: account })`. The arguments object may be omitted when every member is optional. Every function takes `opts?: ClientOpts`, `{signal?, timeoutMs?, expect?: string, keepalive?: true, onAgain?}`, which it passes to the transport unchanged: `expect` is the account hint the screen was built for, sent as `Account-Expect` (`""` signed out), `keepalive` sends the request with fetch's `keepalive`, so it can outlive the page, refusing a body over 64 KiB with nothing sent, and `onAgain` is called before each pause after which a write is sent again, so the page can say "No connection, trying again". One call is one act of the person: the transport makes a `Keyed` row's key for it and sends it again under that key by itself.

`ENDPOINTS` maps each endpoint's `Name` to its descriptor, sorted by name, so a test's fake server can answer every endpoint from the descriptors alone:

```ts
export const ENDPOINTS = {
  "notes.get": notesGetEndpoint,
  "notes.save": notesSaveEndpoint,
} as const;
```

### Several success statuses

A row with several successes decodes the body that the answer's status declares. Its descriptor's `decode` switches on the status, the primary first, then the row's `Successes` in order. Any other status throws a `TypeError`, which the transport reports as a decode failure. `T` is the union of the declared bodies in that order, with `undefined` for the bodiless status and each type listed once. This endpoint answers 201 for a new identity and 200 for an existing one:

```go
{
    Name: "users.register", Method: http.MethodPost, Path: "/users/register",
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
        throw new globalThis.TypeError("$: expected status 201 or 200");
    }
  },
} as const;
```

`usersRegister` returns `ClientResult<Identity, UsersRegisterError, 201 | 200>`, since both bodies are `Identity`. An endpoint answering a `Nudge` at 200 and nothing at 204 returns `ClientResult<Nudge | undefined, …, 200 | 204>`. An endpoint with one success checks its one status the same way, and a bodiless one returns `undefined`.

## A table's access and headers

A row's fields also give its operation, its arguments and its descriptor:

- `security` from its `Access.Schemes`, wiregen's requirement list for the row: one Security Requirement Object per typed scheme the row names, each with the row's `Scope` as its role list (`[]` with none), and one more per scheme for each right in `Or`, since the roles of one object are asked for together, plus an empty `{}` when the row also names a `SchemeNone` scheme, and nothing for a `SchemeAmbient` scheme, which asks nothing of the client; `[]` on a `Public` row and on a row admitted by `SchemeNone` or `SchemeAmbient` schemes alone. `components.securitySchemes` holds each typed scheme a row names, under its `Name` (httpwire's `Derive` refuses a scheme no row accepts): `SchemeAPIKeyCookie` and `SchemeAPIKeyHeader` as an `apiKey` in a cookie or header named `Param`, `SchemeBearer` as `http` `bearer`, `SchemeMutualTLS` as `mutualTLS`; a `SchemeNone` or `SchemeAmbient` scheme has no entry ([OAS 3.1.0](https://spec.openapis.org/oas/v3.1.0#security-scheme-object)).
- `x-access`, the `Access` as `{"class": "public" | "session" | "key" | "scoped", "scope"?, "or"?, "recent_auth"?: "step_up" | "full_sign_in", "person_only"?, "passive"?}`, each member after `class` present only when set. `or` lists the scopes that open the call in place of `scope`.
- `x-idempotency` on a `Keyed` row, `httpwire.PolicyOf`'s policy for it: `window_s`, the derived window in whole seconds, and no other member. The row's `request()` spec carries the same window as `replay: { windowMs }`, `window_s` times 1000. The window is how long a resend under the same key meets the first run ([Callers that are not browsers](#callers-that-are-not-browsers)).
- `x-resend` on every row that writes: how a client sends the write again by itself after a lost answer, which the document's concept "Sending a write again" explains. `by` is `key` on a `Keyed` row, `tag` on a `PUT` or a `DELETE` under `If-Match` that `httpwire.ResendOf` answers `ResendTag` for, and `never` on any other. On a `DELETE` under a tag, `gone` is the row's `Gone`, the code that means done on a repeat. The `request()` spec of a `tag` row carries `replay: { tag: true }`, with `gone` where the row has one, and the spec of a `never` row has no `replay`.
- `x-check` on a row with a `Check`, and on a `Socket` row: `operation` names the row Derive made for it, which takes the same request, saves nothing and says what the save would refuse, and `warns` lists the codes it warns with (`Warns`). The name is always the save's own with `.check` behind it, so a page that sends `machines.set` finds `ENDPOINTS["machines.set.check"]`. A code that refuses in the save can come as a warning too.
- `x-max-body-bytes`, the size limit of the body on a row that takes one, but for a row that an adapter admits, which gets the body whole, and `x-changes`, the change kinds a read serves (`Changes`).
- `x-searches`, the fields that the `q` of a list looks into (`Searches`), in the order of the row, so a page can write "Search by title or path".
- `x-person-only` `{"actions": [...], "description"}`, the description `httpwire.PersonOnlyDescription`, on a `PersonOnly` row or one listing `PersonActions`; `x-shown-once: true` on a `ShownOnce` row.
- `x-reasons` `{"<code>": {"listed": [...], "open"?: true}}` from `Reasons`, and in the client `export interface NotesSaveReasons { readonly <code>: "a" | "b"; }`, an open set's type ending `| (string & {})`, so it takes any string while an editor still offers the listed ones.
- `x-client-floor`, `Client-Version` on a table whose `ClientVersion` is set, at the document root.
- `x-adapter`, the row's `Adapter`, on a row an adapter brought.
- `x-admitted-by`, the adapter's name, on a row whose adapter decides itself who may call it (`httpwire.AdapterUse.Admits`). The document and the reference state such a row like any other. The TypeScript files leave it out, with every type and enum that only such rows reach, a registered one included, since the adapter's library has a client of its own. That client sends the app's `WIRE_VERSION`, which `client.gen.ts` exports also where every row is such a one. Its `Account-Expect` parameter says that the adapter reads the header, and never requires it.
- `x-topics` at the document root, each stream topic family the table's adapters declare as `{"name", "adapter"}`, in `Adapters` then declaration order; a per-receiver family's name is `name:{receiver}`.
- header parameters, each with the schema of its value, which the binder parses, or the guard for its own:
  - one per field of the row's `Headers`, as `httpwire.HeaderFields` describes it: the header's canonical name, required unless the field is a pointer, `omitempty` or `omitzero`;
  - one per header of the table's `GuardHeaders` the guard reads on the row, as `httpwire.GuardHeaderFields` describes it, with its description: required when every kind of principal the row admits must send it. On a row that admits sessions and keys and treats them differently, `x-principal-kinds` names each kind the guard reads it from, as `{"key": {"required": true}}`, and the guard ignores it from a kind left out;
  - `Idempotency-Key`, required on a `Keyed` row: an RFC 9651 String around a key of `httpwire.IdempotencyKeyMin` to `IdempotencyKeyMax` base64url characters (24 to 257 printable bytes);
  - `If-Match`, required on an `IfMatch` row: a string;
  - `If-None-Match`, optional on a `Conditional` row: printable ASCII;
  - `Wire-Version` on every write, the version of the API that the caller was built for, such as `3.4`: required on a `Keyed` row, since the binder refuses a `Keyed` write naming none, and optional on the others;
  - `Account-Expect` on every write: an RFC 9651 String of the account the request was built for, required on a write to a `SetsCredential` row that no adapter admits and otherwise read when a signed-in session writes, its description saying so. The check of a `Socket` row takes it too, and the `Socket` row itself takes the account in its query, as `account_expect`;
  - `Client-Version` on a table whose `ClientVersion` is set: optional on every row.

An `IfMatch` row's function takes `ifMatch`, the tag a read answered. `request()` formats it with `ifMatchHeader` from `@cplieger/httpwire`, imported only when a row uses it, and answers `undefined` when the formatter refuses the value. The function passes that `undefined` to `clientRequest`, which answers `{ok: false, failure: "invalid", status: 0}` and sends nothing. The generated function never builds a result itself. A `Keyed` row's key is no argument: the transport makes one for each call and sends it as `Idempotency-Key`. `Wire-Version` is the transport's and the client floor header a script's, so neither is an argument either.

Each `Headers` field and each guard header is one member of the arguments object, named from its header in camel case (`Fixture-As` is `fixtureAs`), typed `string`, `number` or `boolean` as its schema is, and optional exactly when the parameter is. `request()` sends it in the spec's `headers` under the canonical name, as its text; an optional one is read once, only when it is an own property of the arguments and not `undefined`.

A text header argument holds visible ASCII and interior spaces only (RFC 9110 section 5.5, `httpwire.PatternHeader`), so `request()` answers `undefined` for any other value, which `Headers` would refuse, send as bytes the binder reads otherwise, or strip of an edge space. A header httpwire states as an instant, a `time.Time` field, is held to `checkInstant` as well. The function also answers `invalid` when building the spec throws, as an argument's getter can.

A path argument is one segment, so `request()` also answers `undefined` for a string or enum placeholder that is empty, `.` or `..`, which a URL parser drops or pops ([WHATWG URL](https://url.spec.whatwg.org/#path-state)), that holds `/` or `\`, whose encodings `%2F` and `%5C` the listener's gates refuse in front of every route, or that holds a lone surrogate, which `encodeURIComponent` throws on; the function returns the same `invalid` result. Every other value is sent through `encodeURIComponent`, so `a.b`, `...`, `%2E` and `%2F` reach the binder as written. A number or boolean placeholder is never refused.

A query list argument is read once and copied, and `request()` checks the copy and sends it, so what is checked is what is sent. `request()` answers `undefined` for a list that is not an array, or that holds an item that is not a string, number or boolean, such as a hole. It also answers `undefined` for a required list that is empty or `undefined`, which the binder refuses as missing. The function returns the same `invalid` result. An empty optional list sends nothing and meets no `Count`.

A `Conditional` row (a `Raw` GET whose 200 carries an `ETag`) declares that `ETag` as a required header of its 200, when its primary status is 200, and also answers a bodiless `304` in the document. On a `Public` row, its function and its `request()` take the validator, the `ETag` of the copy the page holds, as an optional second argument after the arguments object: `coversGet(args, ifNoneMatch?, opts?)` and `coversGetEndpoint.request(args, ifNoneMatch?)`. The arguments slot stays first whatever the row takes: a row whose arguments are all optional, or that takes none, is called `coversGet(undefined, etag)` or `coversGet({limit}, etag)` with a validator and `coversGet()` without one, and its `request()` likewise. Given one, `request()` returns the transport's `ConditionalSpec` carrying it as `ifNoneMatch`, and the function's result is `ClientResult<…> | NotModified`, the arm the transport answers a 304 with once the answer passes its `Wire-Version` check. Without one, `request()` returns a plain `EndpointSpec` and the result has no 304 arm, and no other row's result holds one. The validator is no member of the arguments object, so an object passed as the arguments type never sends one its result type does not show. An authenticated `Conditional` row takes no validator and its result has no 304 arm, since httpwire answers every authenticated request `no-store`, leaving the page no copy to revalidate: its function is `fn(args, opts?)` and its `request()` returns a plain `EndpointSpec`.

## Typed error detail

A code that declares a detail type with `httpwire.SetDetail` (read back with `Catalog.Detail`) gets its own envelope variant. On each row, the response of a status where one of the row's codes declares a detail type is a `oneOf` of one component per code of the row at that status, `Envelope.<code>`, with `discriminator: {propertyName: "code", mapping}`. Each variant is the envelope's schema with `code` fixed by `const`; its `detail` is the code's type on a code that declares one, and `{"not": {}}`, which no value satisfies, on the others, since httpwire answers `internal_error` for a detail on a code that declares none or for one of another type. A status with no such code answers the component `Envelope`, with `code` narrowed to that status's codes and `detail` to `{"not": {}}`.

In the client, `ErrorDetails` maps each such code to its TypeScript type, and the code's `ERROR_CODES` entry carries `detail`, that type's decoder. A row whose union holds such a code returns `Detailed<ClientResult<…>>`, whose `http` arm, split by code, carries `detail?` as that code's type, so `if (!r.ok && r.failure === "http" && r.code === "arr_failure") r.detail?.app` type-checks. The function decodes the envelope's `detail` with the entry's decoder and answers `{ok: false, failure: "decode", status, headers}` when it does not hold. That result carries no `code`, so the code's `noEffect` and `preLookup` go with the detail: decide on a retry from the code only once its detail decodes. An answer without a detail carries none. A detail on a code that declares none stays under `envelope.detail`, since a later version of the API may give the code one.

## A table's client constants

After `ENDPOINTS`, a table's client exports, each `as const`:

- `ERROR_CODES`: each code of the union of every row in the client once, with its catalog `status` and `remediation` and its `noEffect` and `preLookup` flags, the `no_effect` and `pre_lookup` of its `x-error-codes` entry, and `detail`, its detail type's decoder, on a code that declares one ([Typed error detail](#typed-error-detail)); `unsupported_media_type` at 415 is among them on any row taking a body. It is `@cplieger/httpwire/testing`'s `ErrorCodeSpec` record, from which `createFakeServer` answers its envelopes.
- `FINDING_CODES`: each code of `x-findings` with its `remediation`, so a page has a sentence for a field that a rule refuses and for a warning.

Every client exports `WIRE_VERSION`, the `Version` of the table it was built from, such as `"3.4"`, which the document holds as `info.version`. Every spec its `request()` builds carries it as `wire`. The transport sends a write under its spec's `wire` and compares that with each answer's `Wire-Version` by [httpwire's rule](https://github.com/cplieger/go/blob/dev/httpwire/docs/concepts/wire-version.md), so an open page learns of an API that no longer serves it, and a page holding two generated clients sends each table's writes under that table's version. A deploy that changes only the front-end bundle keeps the version, so an app that offers a reload on a new bundle compares a build id of its own. The transport takes no version of its own: `configureClient` sets only its hooks.

## The version check

`apiversion.Check(released, now)` compares two documents of one API and says whether the version of the second is high enough for what changed, by [httpwire's table of changes](https://github.com/cplieger/go/blob/dev/httpwire/docs/api-version.md). Its error names each change that asks for a higher number, with the call it is in and the library that brought it, since a new version of a library can change an app's API too. A change it does not know asks for the first number.

The command does the same with two files. It exits 1 when the version is too low, and 2 when a document cannot be read:

```sh
go run github.com/cplieger/go/wiregen/v3/cmd/apiversion released.json openapi.json
```

Hold the document of the last stable release against the new one before each release. A document does not show everything, so `apiversion.Unseen()` lists what `Check` cannot see: a changed meaning, another default, another order, a stricter check of the app's own, and fewer names in a map. Raise the first number yourself for those. An error that wraps `ErrNoVersion` says that the release is from before version numbers and holds nothing to compare with, and one that wraps `ErrInput` that a document cannot be read.

## Validation

`Generate` takes only a table `httpwire.Derive` returned, which `Table.Derived()` reports. Derive's refusals are the table's checks: a table it refuses, one it never saw and a copy of one it returned are all refused with `pass the table through httpwire.Derive`. An edit made to a derived table after `Derive` is never checked, so derive the table again after changing it.

Before any file is written, `Generate` also refuses, each with a named error, what `Derive` takes but the generated files cannot carry:

- a row name whose TypeScript name is not a valid, unreserved identifier (`global.this` gives `globalThis`), two rows with one TypeScript name (`a.b.c` and `a.bC` both give `aBC`), or an emitted identifier that collides with another generated name (see [Identifiers](type-mapping.md#identifiers)).
- two paths that differ only in placeholder names, such as `/a/{id}` on a GET row and `/a/{name}` on a DELETE row, which [OpenAPI forbids](https://spec.openapis.org/oas/v3.1.0#paths-object).
- a content type carrying parameters, such as `text/plain; charset=utf-8`: the transport matches an answer by type and subtype alone, so a parameter would never be checked.
- a `Params` or `Query` type that is a union or a map, and a URL argument or query list element that wiregen reads as no string, number, boolean, enum or time, such as a struct with its own `UnmarshalText`; on a run writing TypeScript, a `Query` or `Params` field whose wire name is not a valid TypeScript identifier, such as `sort-by`. A run writing only the document makes no TypeScript names, so it checks no name for TypeScript.
- two arguments of one name, such as a query field named `body` beside a body, or a `Headers` field or guard header whose argument name, such as `id` from an `Id` header, is also a placeholder's.
- a header whose camel-case name is no TypeScript identifier, such as `2fa`.
- a `Table` beside `Events`, a `Table` without `WithOpenAPIFiles` or `WithReferenceFiles`, and an event name of two data types.

## Transport module

The generated client imports `@cplieger/reactive/fetch`, which implements this contract. To call through another transport, resolve that specifier to it, with a bundler alias or a package of that name. The module must export:

- `type EndpointSpec<S extends number = number, M extends HttpMethod = HttpMethod> = {method: M, path, operation: string, route: string, wire: string, headers?, body?: {kind: "json", value: unknown} | {kind: "bytes", value: Blob, type: string}, answers: Readonly<Record<S, AnswerShape>>, setsAccount?: true, codes: readonly string[], noEffect: readonly string[], preLookup: readonly string[], replay?: {windowMs: number} | {tag: true, gone?: string}}`, `ConditionalSpec<S>`, a GET spec that always carries `ifNoneMatch: string`, and `StorableSpec<S> = EndpointSpec<S> | ConditionalSpec<S>`, the type a caller stores either kind in (a list holding a conditional GET beside a write), where `type AnswerShape = {body: "none"} | {body: "json"} | {body: "bytes", types: readonly string[]}`.
- `type ClientResult<T, E extends string, S extends number = number>`: on success `{ok: true, status: S, data: T, headers}`; on an error envelope whose code is in `spec.codes`, `{ok: false, failure: "http", status, code: E, noEffect, preLookup, envelope, upstream?, detail?, headers, retryAfterMs?}`, each flag true exactly when the spec's list holds the code, and `upstream` and `detail` the envelope's members of those names when it has them ([rule 7](concepts/client-answers.md#rule-7)); on an error envelope whose code `spec.codes` does not list, `{ok: false, failure: "refused", status, code: string, envelope, headers, retryAfterMs?}`; `{ok: false, failure: "unexpected" | "truncated", status, headers, retryAfterMs?}` for an answer that fails the `Wire-Version` check or a 4xx or 5xx that is no envelope, and for a body read that failed after the headers; `{ok: false, failure: "decode", status, headers?}`; `{ok: false, failure: "network" | "timeout" | "cancelled", status: 0, sent}`, `sent` false only when the signal or the timeout had already fired before `fetch` was called; and `{ok: false, failure: "invalid", status: 0}`. Each failure also has `mayHaveRun`, false only where the write surely did nothing. `retryAfterMs` is the envelope's `retry_after_ms`, else the `Retry-After` header (seconds, or an HTTP-date, a past one being 0).
- `type ClientFailure<E extends string>`: the failures of a `ClientResult`, which `onAgain` is called with.
- `type NotModified = {ok: true; status: 304; notModified: true; headers}`.
- `clientRequest<T, E extends string, S extends number = number>(spec: EndpointSpec<S> | undefined, decode: (v: unknown, status: number) => T, opts?: {signal?: AbortSignal; timeoutMs?: number; expect?: string; keepalive?: true; onAgain?: (failure: ClientFailure<string>) => void}): Promise<ClientResult<T, E, S>>`, with `S` inferred from the spec's `answers`. It takes only a spec whose type still names `ifNoneMatch` as `undefined`: a stored spec whose type dropped the member (`Omit<typeof s, "ifNoneMatch">`) may still send a validator, so it, a `ConditionalSpec<S>` and any `StorableSpec<S>` take the overload returning `Promise<ClientResult<T, E, S> | NotModified>`.

`clientRequest` sends the request from the spec with `Accept` naming the successes' media types and then `application/json`, adds the spec's `wire` as `Wire-Version` on every method but GET and HEAD, `Account-Expect` as the sf-string of `opts.expect` and, where the spec's `replay` has `windowMs`, an `Idempotency-Key` it makes for the call. A write whose spec has `replay` it sends again by itself as [Sending a write again](https://github.com/cplieger/go/blob/dev/httpwire/docs/concepts/resend.md) says, the same request each time, and calls `opts.onAgain` with the failure before each pause. Under `opts.keepalive` it calls `fetch` with `keepalive: true`, and answers `invalid` with nothing sent for a body over 64 KiB, the Fetch standard's keepalive budget. It answers by [the client's rules](concepts/client-answers.md), numbered `Rule 1` to `Rule 9`, and a failure is returned, never thrown. A module exporting only `EndpointSpec` is enough when the table has no `JSON` or `Raw` row.

## Callers that are not browsers

A CLI, a script or an agent calling the API reads the same document; wiregen writes no Go client, so a Go caller builds its requests from the document too. These rules keep a write from running twice:

- Branch on the envelope's `code`, never on the status or the `message`. Several codes share one status, and the message is text for a person, which may change without a new version of the API. Each status's response lists its codes under `x-error-codes`. A code that stands at a field or warns is listed under `x-finding-codes`, and explained under `x-findings` at the document's root. The document explains every other code once, under `x-error-codes` at its root: its status, whether the refused request had no effect (`no_effect`) and, as `pre_lookup: true`, whether the server answered before reading any kept answer, so the answer says nothing about an earlier send under the same key.
- On a write that is not `Keyed`, `Wire-Version` names the version the caller was built for, the document's `info.version`. A server that no longer serves it answers `wire_mismatch` (409), and nothing ran; every later server with the same first number runs it. A write that names none is never refused for its version, so a caller that leaves it out runs at its own risk after the first number changed. `GET <prefix>/version` answers the server's version without a sign-in: ask it at the start and stop when it does not fit. When its answer is lost, send it again only where `x-resend` says `tag`, with the same tag, for up to 2 minutes; otherwise read the outcome instead.
- A `Keyed` write sends `Idempotency-Key` and the `Wire-Version` of the document the caller was built from on every transmission, the first included. One naming none is refused with `wire_mismatch`. One naming a version the server no longer serves gets its kept answer when there is one, and `wire_mismatch` when there is none; that refusal ran nothing, and says nothing about an earlier request with the key. One key stands for one intent: a person's resend of the same request within `window_s` reuses it, and a changed request takes a new one. A client sends a `Keyed` write that may have run again by itself, as the same captured request (the same key, the body bytes it sent first, the same query, declared headers and `If-Match`), only while less than half of `window_s` has passed since its first send. The document's concept "Sending a write again" gives the pauses and what each answer means then. A repeat that finds the record its run committed gets that run's kept answer without running the action again, and the half-window bound keeps a slow replay from arriving after the record expires. A request arriving while another on its row and key is looked up or run answers `idempotency_in_flight` at once, with `retry_after_ms`, and a resend after `outcome_unknown` replays the record its run committed or runs once more.

## The OpenAPI document

`WithOpenAPIFiles` writes the table as an OpenAPI 3.1 document, in the JSON Schema 2020-12 dialect:

- each row is an operation, `operationId` its name, with its `Summary`, `Description`, `tags` holding its area (its name's first segment) and the `x-` members [A table's access and headers](#a-tables-access-and-headers) lists.
- the root `tags` list holds each of the derived table's `Areas` with its description, in name order, and the root `x-concepts` list holds each shared concept the rows use, `id`, `title` and its Markdown `description`: httpwire's, then wiregen's `client-answers`. Every description is held to [the Markdown subset](reference.md#the-markdown-subset).
- its path, query and header parameters (a query list as an array with `maxItems`, `style: form` and `explode: true`), and its request body: a reference to the request form of its `Request` type, or one entry per `RequestTypes` media type with the empty schema, any bytes passing.
- its success responses, each at its status: a JSON schema with optional `Location` and `ETag` headers, which httpwire's `Status[T]` may set, one content entry per media type of a raw body (a `Conditional` row's 200 with its required `ETag` header), `text/event-stream` with `x-events` naming each event's data schema, a redirect's `Location` header, or no content for a bodiless success.
- its errors grouped by status, each with `x-error-codes`, the codes the row answers at that status. Its schema is a `$ref` to `Envelope`, with `code` narrowed to those codes and `detail` to none beside it, or a `oneOf` of `Envelope.<code>` variants where a code at that status declares a detail type ([Typed error detail](#typed-error-detail)). `x-error-codes` at the document's root maps each code to its catalog entry.
- `security` from the row's `Access.Schemes`, one Security Requirement Object per typed scheme, each with the row's scope as its role list (`[{"session": ["chats:read"]}, {"key": ["chats:read"]}]`), `[]` for a public row, and the typed `Schemes` the rows name as `components.securitySchemes`. A role list may name roles for every scheme type in OAS 3.1.

[Type mapping](type-mapping.md#null-and-presence) covers how each type becomes a component.
