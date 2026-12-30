# Migrating

Each breaking release of wiregen v3 lists here what to change before upgrading to it, newest first, in three parts: your source, the wire, and stored state. An additive release lists what it lets you do. To see the steps between two pins, run `git diff wiregen/v3.0.0-dev.<old>..wiregen/v3.0.0-dev.<new> -- wiregen/docs/migrating.md`.

## A required list of a query states that it needs an entry

You have to do nothing but generate again. The document gives a required list of a query a `minItems` of at least 1, also where its `Count` starts at 0. The server has always refused such a list with no entry. If this changes your document, `apiversion` asks for a new first number, since a caller reads a new limit.

## A page checks what it sends

The client now refuses a value that the server would refuse: a number past its limits, a text past its `Bytes`, a word that its enum does not list, or a value of another type, in the path, the query or a header. It checks the integers of a JSON body too. The call answers `invalid` and nothing is sent, as for a body that breaks a rule.

1. Generate again.
2. Where a page sent such a value and showed the server's refusal, handle `invalid` too.
3. If you call a descriptor's `request()` yourself, handle `undefined`: each row that takes an argument can now answer it.
4. A client imports `ENUM_VALUES` from `types.gen.ts` as a value where a row takes an enum in the path or the query.

A value of the wrong type is refused also where its text would pass, such as `"5"` for a number.

## Every field name is snake_case

`Generate` refuses a table with a JSON member, a query parameter or a path parameter that is not snake_case. The error lists all of them, each with its Go field and the right spelling.

1. Change the `json` tag of each field the error names. For a path parameter, change the `{name}` in the row's `Path` too. Give a field that has no tag one.
2. A new name is another name for every caller, so raise the first number of the table's `Version`.
3. If you store JSON that is written from the same type, rename the key in the stored data too.

The keys of a map and the names of headers stay as they are. A registry with no `Table` is not checked.

## The reference begins with an index of the calls

You have to do nothing but generate again. In the contents list of `api-reference.md` and `api-reference.html`, the line of each call now ends with its `Summary`, so a reader finds a call without reading the page.

## A whole number needs no Range of its own

You have to do nothing. `Generate` takes an `int`, `int64`, `uint`, `uint64` or `uintptr` with no `Range`, and gives it the limits of a JavaScript number: -(2^53-1) to 2^53-1, or 0 to 2^53-1 for an unsigned one. The document states them as `minimum` and `maximum`, and the client checks every answer by them. httpwire's binder holds the value to the same limits, so take the httpwire release this one builds on.

- You can delete a type that exists only to declare exactly these limits, and use the plain Go type. The document stays the same.
- A `Range` you keep counts as before, and one that passes ±(2^53-1) is refused as before.
- A number that can be larger still needs `,string`.
- Every integer type also works as a path, query or header value with no `Range`. A smaller one, such as an `int32`, has the limits of its kind there.

## A document says which fields a list searches

This release goes with httpwire's [one form for searched, sorted and counted lists](https://github.com/cplieger/go/blob/dev/httpwire/docs/binder.md#a-list-that-is-searched-sorted-and-counted). An operation with `Searches` has `x-searches`, and the document explains the form in the concept "Searching, sorting and counting a list". Register the type of your `sort` with `wiregen.StringEnum`. `apiversion` counts a field that a search no longer looks into as a change of the first number.

## A client no longer speaks of a change feed

This release goes with httpwire's [live lists](https://github.com/cplieger/go/blob/dev/httpwire/docs/live-lists.md), whose [own steps](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md) come first.

1. A generated client has no `KINDS`, `LOGGED_SOURCES`, `CHANGES` and `FEED_VERSION` any more, and a document no `x-feed`. `x-changes` stays on each read that names lists.
2. The rows `lists.live` and `lists.now` are in the client like any other. Hand `listsLiveEndpoint.path` and `listsNowEndpoint.path` to `liveLists` of `@cplieger/httpwire/lists`.
3. `apiversion` counts a list that a read no longer names as a change of the first number, since an open page would miss its changes.

## A WebSocket is in the document, and the client gives its address

This release builds on httpwire v1.0.0-dev.116 and changes nothing for a table with no `Socket` row. Such a row is a `GET` that answers 101, with `x-check` naming the call that says why it did not open. The client gets both: `terminalsOpenAddress` for `new WebSocket()`, and `terminalsOpenCheck` ([Endpoints](http-client.md#transport-module)).

## The document names a save's check, and marks a secret

This release builds on httpwire v1.0.0-dev.115 and changes nothing for a table that uses neither.

- A row with a `Check` carries `x-check` with the name of its check and the codes it warns with, and the client gets the check as a call of its own ([A table's access and headers](http-client.md#a-tables-access-and-headers)).
- A field of type `httpwire.Secret` is a `string` in the client, with `format: password` and `writeOnly: true` in the document. `apiversion` counts a text that became a secret as no change.

## The document says how a write is sent again after a lost answer

### Source

This release builds on httpwire v1.0.0-dev.112 and `@cplieger/reactive` v3.0.0-dev.21. Follow [httpwire's steps](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md#a-client-sends-a-save-again-by-itself-after-a-lost-answer) in the same change.

This release builds on httpwire v1.0.0-dev.112 and `@cplieger/reactive` v3.0.0-dev.21. Follow [httpwire's steps](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md#a-client-sends-a-save-again-by-itself-after-a-lost-answer) in the same change.

### Wire

Every operation that writes carries `x-resend`, and the document has the concept "Sending a write again". `apiversion` counts a write that may no longer be sent again, by its key or its tag, and another `gone` as a change for the first number.

### Client

The spec of a `PUT` or a `DELETE` under a tag carries `replay: { tag: true }`, with `gone` on a `DELETE`. A transport of your own that tells a `Keyed` write by `replay` reads `replay.windowMs` instead.

`ClientOpts` loses `key` and gets `onAgain`. The transport makes the key of a `Keyed` call and sends it again under that key by itself, so take `key` out of each call, and with it the code that kept a key for a second press. After a failure with `mayHaveRun`, read what is there now before the person acts again. `onAgain` is called before each pause, for a line such as "No connection, trying again". A type of your own named `ClientFailure` needs another name.

### Tools

The new command `cmd/apiversion` holds the version of an API's document to what changed since the last release ([The version check](http-client.md#the-version-check)).

## An answer can say what can be done with a thing now

This release builds on httpwire v1.0.0-dev.108, whose `Offers` is new, and changes nothing for a table that does not use it. A field of that type crosses as a list whose members are told apart by `call` ([What can be done with a thing](type-mapping.md#what-can-be-done-with-a-thing)).

## The document and the client carry the API's version number

### Source

1. This release builds on httpwire v1.0.0-dev.107 and sse v3.0.0-dev.46, where an API has [a version number in place of a fingerprint](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md#an-api-has-a-version-number-in-place-of-a-fingerprint). Take the three together.
2. `OpenAPIInfo.Version` is removed: `info.version` is `httpwire.Table.Version`, 1.0 for a table that names none. Set the table's `Version` where you set this one.
3. `httpwire.Derive` now refuses a union as a `Query` or `Params`, so `Generate` no longer does.
4. The new package `apiversion` holds the version to what changed since the last release ([The version check](http-client.md#the-version-check)).
5. An enum may declare `Open() bool`, for a list whose values will grow in answers ([An enum whose values will grow](type-mapping.md#an-enum-whose-values-will-grow)). The types file then also exports `<Name>Listed`, so another type or enum of that TypeScript name is refused.

### Wire

1. `WIRE_VERSION` is the table's number, such as `3.4`, in place of 16 hex characters, and `info.version` the same number in place of `OpenAPIInfo.Version`.
2. An operation with a body states its limit as `x-max-body-bytes`, and a read that serves change kinds lists them in `x-changes`. The feed's `x-feed` also holds each kind's source and the sources that keep a log. `Wire-Version`'s schema has a pattern of its own.
3. Every error is written once. `x-error-codes` at the document's root explains each code, and a response lists its codes by name, where it held an object of them with their entries. The envelope is the component `Envelope` again, to which a response refers with its codes unless one of them declares a detail type, and a response's description is the status's name alone. A code without a detail says so with `{"not": {}}`, where it had an empty `enum`, which the validator Ajv refuses to compile. The document of an app with 42 calls falls from 1,340 to about 480 KB. Read a code's entry at the root in a program that reads the document. The reference page explains the codes in a section of their own, "Errors", so a heading of that text in a description of yours is refused: rename it.
4. The reference page names its document in a `document-digest` meta tag. Regenerate the document, the reference and the clients, and deploy server and client together.

### Client

1. `decodeEventFrame` answers `undefined` for an event name the client does not know, where it threw. Skip such a frame.
2. A refusal that carries a detail its code does not declare keeps its code, where the client answered `decode`. The detail stays under `envelope.detail`, so giving a code its first detail stops no client.

## A row its adapter admits has no generated client

### Source

1. This release builds on httpwire v1.0.0-dev.104, where an adapter can admit its own rows ([httpwire's migration](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md#an-adapter-can-admit-its-own-rows)). A table that lists no such adapter changes nothing here.
2. Such a row stands in the document and the reference, with `x-admitted-by`. The TypeScript files leave it out, with every type and enum that only such rows reach. Where you called it through the generated client, call it with the client of the library that brings the adapter, and hand that client the app's `WIRE_VERSION`.

### Wire

1. httpwire's concept texts on bodies, accounts and idempotency changed in v1.0.0-dev.103 and v1.0.0-dev.104, so the document, the reference and `Wire-Version` move for every table that uses one of them, which is nearly every table. Regenerate the document, the reference and the clients, and deploy server and client together.

## The document and the client carry the headers only the guard reads

### Source

1. This release builds on httpwire v1.0.0-dev.102, where a table declares the headers only its guard reads in `Table.GuardHeaders` ([httpwire's migration](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md#a-table-declares-the-headers-only-its-guard-reads)). A table that declares none gets no new parameter and no new argument.
2. `Derive` refuses a `Headers` field naming a header the transport sets, so `Generate` no longer does.

### Wire

1. A row the guard reads a declared header on lists it as a header parameter, with `x-principal-kinds` where a session and a key differ ([A table's access and headers](http-client.md#a-tables-access-and-headers)).
2. One of httpwire's concept texts changed too, so the document, the reference and `Wire-Version` move for every table, one with no such header included. Regenerate the document, the reference and the clients, and deploy server and client together.

### Client

1. Each such header is an argument of the row's `request()` and of its function where it has one, so a client can drop code that set it by hand. An argument is required when every caller of the row must send the header.

## request() sends a copy of each query list it checked

### Source

1. The client module declares `sentList`, so an endpoint whose TypeScript name is `sentList`, such as `sent.list`, is refused. Rename it before you regenerate.

### Client

1. `request()` reads each query list once, copies it, checks the copy and sends it, so what is checked is what is sent.
2. `request()` answers `undefined`, and the generated function `invalid`, with nothing sent, for:
   - a required list that is empty or `undefined`, which the binder refused as missing;
   - a list that is not an array, or that holds an item that is not a string, number or boolean. A hole in a list was sent as the text `undefined` before.
3. An empty optional list still sends nothing and meets no `Count`.

## A decoder's error names the place, never the input's text

### Client

1. An error the generated decoders and validators throw names where a check failed, never a value read from the input, which can carry a secret or a forged log line. Each of these texts loses its value:
   - `reqOneOf`, for an enum, a `wiregen:"const"` field and a union's tag: `$.a.kind: expected one of a|b, got "c"` reads `$.a.kind: expected one of a|b`.
   - An enum list item or map value: `invalid enum value: c` reads `invalid enum value`.
   - `decodeEventFrame`: `unknown event "c"` reads `$.event: unknown event name`.
   - A descriptor's `decode` given a status the row does not declare: `$: expected status 200, got 202` reads `$: expected status 200`. The transport's decode failure keeps the status.
   - `checkRange` and `checkDecimal`: `expected an integer from 0 to 255, got 256` reads `expected an integer from 0 to 255`. Text `BigInt` cannot read, which only a hand-written caller passes, reads `expected decimal integer text`.
   - A map key reads `[*]` in every path: `$.labels.a: $.item.name: ...` reads `$.labels[*]: $.item.name: ...`, and `checkKeys` and `checkInstantKeys` name the key the same way.
2. A test or log alert that matches one of the old texts needs the new one, and a test is better served by the outcome it needs, such as a refusal at a path, than by the text. Among the cplieger repositories that generate a client with wiregen, marotte's `static-src/wire/validators.test.ts` matches `reqOneOf`'s old text.

## A time.Time crosses in one grammar, the one Go writes

### Source

1. Before a client's spelling of an instant changes, let any pending `Keyed` write it made finish, since its replay must carry the same bytes.
2. This release builds on httpwire v1.0.0-dev.101. The grammar came with v1.0.0-dev.92: do the steps of its migration first ([httpwire's migration](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md#a-timetime-crosses-in-one-grammar-the-one-go-writes)). Make every program that writes a `time.Time` your server reads write the text Go's writer gives.
3. When a `time.Time` crosses, `validators.gen.ts` imports `parseInstant` from `@cplieger/httpwire`, so install a release of that package that exports it, 1.0.0-dev.85 or later. A registry with no `time.Time` imports nothing new.
4. `Generate` refuses a type other than `time.Time` wherever httpwire's binder reads or writes it through a method of `time.Time`'s, promoted through embedded values, such as `struct{ time.Time }`. That covers a path or query argument, a query list's item, a header, a member, an item, a map value and a map key. A member a union holds as a `json.RawMessage` stays unchecked here, as before. httpwire's binder holds its text to the instant grammar, which wiregen plans for `time.Time` alone. Use `time.Time` or an alias of it ([What Generate refuses](type-mapping.md#what-generate-refuses)).
5. The validators module exports `checkInstant` and `checkInstantKeys`, so a registered type's TypeScript name can no longer be either. Rename one that is.

### Wire

1. Every `time.Time` schema carries `maxLength` 35 and `httpwire.PatternInstant`, on requests and answers alike. A map keyed by `time.Time` publishes that schema as its `propertyNames`, and a `time.Time` header takes the date-time schema httpwire states. httpwire's binder now holds every `time.Time` to that text ([Instants](https://github.com/cplieger/go/blob/dev/httpwire/docs/binder.md#instants)).
2. Regenerate the document, the reference and the clients, and commit them.
3. Deploy server and client together, since `Wire-Version` moves wherever the document carries a `time.Time`.

### Client

1. The generated decoders check every `time.Time` an answer carries, a map key's name included, with `checkInstant`, and throw on any other text. The value they return is the text as sent, every fraction digit kept.
2. `request()` answers `undefined`, and the generated function `invalid`, with nothing sent, for a `time.Time` that `parseInstant` refuses. That holds in a body member, list item, map value or key, union case member, path or query argument, query list item or header. The one exception is a member a union holds as a `json.RawMessage`, other than its typed payload. It stays `unknown`, and only the server checks it. `Date.prototype.toISOString()` for a year from 0 to 9999 passes, and so does Go's writer for a year from 0 to 9999 and an offset within ±23:59.

## A method with type parameters under a name wiregen reads is refused

### Source

1. `Generate` refuses a type that declares, or embeds a type that declares, a method with type parameters named `Range`, `Bytes`, `Count`, `Set`, `Values`, `Cases` or `Pattern`, or a writer or reader `encoding/json` calls in the type's role: `MarshalJSONTo`, `MarshalJSON`, `AppendText`, `MarshalText`, `UnmarshalJSONFrom`, `UnmarshalJSON` and `UnmarshalText` for a value, `AppendText`, `MarshalText` and `UnmarshalText` for a map key. It refuses one wherever it reads the type from source: a registered type, a registered enum, a field, a base64 slice's element, a member a named union case struct types and a map key, once for each declaration, under the type declaring it; a registered enum's is reported under each registration. A row's `Headers` and a member only an anonymous case struct types are not read from source, so this refusal does not reach them: wiregen takes httpwire's reflected reading of them, as the binder does. Before, it read a generic `Range`, `Bytes`, `Count`, `Set` or `Pattern` as a rule the binder never checks, and planned a type with a generic stream method by its kind. Rename the generic method; where you meant a rule or a codec, give it its ordinary signature ([What Generate refuses](type-mapping.md#what-generate-refuses)). If a generic `Range` was all that held a field written as a JSON number within ±(2^53 - 1), as for an `int64`, give it an ordinary `Range` within that range, or the field's `,string` option ([Field rules](type-mapping.md#field-rules)).

### Client

1. Regenerate after the source fix: the ordinary methods then decide the document, client and reference, and `WIRE_VERSION` moves where the document changes.

## A base64 slice's element is judged by its declarations alone

### Source

1. Where a slice of a `uint8` type crosses as base64, `Generate` takes its element's `Bytes`, `Count`, `Set`, `Values` and `Cases`, as httpwire's binder does. It refused the field before, for a rule on a form base64 text never takes or for a closed set no enum or union registered.
2. The element's declarations are still judged ([Byte slices](type-mapping.md#byte-slices)). A `Values` there that lists no value or one twice, sits on the pointer receiver, or does not return `nil` or one unkeyed slice literal of constant strings is refused with that reason, so a test that matches the old refusal's text needs updating.
3. An enum's `Bytes`, which only checks its members and is never published, may end past 2^53 - 1, as a field and as a map key.
4. This release requires httpwire `v1.0.0-dev.87`, whose binder judges such an element the same way. Take httpwire's own steps in its `docs/migrating.md` up to that release first.

### Client

1. Regenerate your document, client and reference and deploy them with the server: httpwire's concepts in them change, so `WIRE_VERSION` moves. A field wiregen now takes is a base64 `string`, as `encoding/json` writes it; no other field's schema changes.

## wiregen runs on Linux only

### Source

1. Run your generator program on Linux. wiregen's path rules for Windows (a drive letter, a rooted path, `..` resolved before the path is opened) are gone; a program that must run on another system keeps its current pin.

### Wire

Nothing changes: on Linux the same inputs generate the same files.

## A request's union case sends its payload as the binder reads it, and request draws keep every value rule

### Source

1. `Generate` refuses a set whose `Count` needs more items than its element takes values, such as three distinct bools, wherever it is reached ([What Generate refuses](type-mapping.md#what-generate-refuses)), which it generated before. No value of the set exists: lower the `Count`.
2. It refuses a request union whose every case requires a payload of its own type, or a member the union holds as raw JSON and the case types as the union itself, which it generated before. No finite request value exists: let a case leave the member out.
3. With arbitraries on, it refuses a member a request draws that the union holds as raw JSON and a case types otherwise, where wiregen cannot plan the case's member: an anonymous case struct, a struct or map the registry does not list, a member it refuses, or a field the member reaches whose reader need not read what the client sends. The refusal names the union, the case and the member. List the type, declare the case struct at package scope, or change the member; or type the member `json.RawMessage` in its case struct, or generate without arbitraries.
4. A refusal of a type with no finite value now names one chain of required fields that never ends, such as `(Dir.subs[] holds Dir)`, and says "in its request form" for a type that crosses only in requests. Update a test that matches the whole text.
5. A union both directions carry whose case now requires its payload declares its request form as `<Name>Input`, so a registered type of that name is refused beside it ([Identifiers](type-mapping.md#identifiers)), with arbitraries on or off. Rename one with a `TSNames` entry.
6. With arbitraries on, the arbitraries module reserves `utf8Scalar`, `utf8Text`, `distinctItems`, `utf8Counts` and `utf8Unrank`, whether or not it writes them, so a type or enum of one of those TypeScript names is refused. Rename it with a `TSNames` entry.

### Client

1. A request's union case types its payload as its case struct's member reads it ([Unions](type-mapping.md#unions)). Where that member has no pointer and no omit option, the request type declares `payload: T`, where it declared `payload?: T`, and the document's request component lists it in `required`; a struct payload is never `null` there. Code that built such a request without the payload now fails to compile, where the binder refused it at run time with `400 invalid_body`. Send the payload in that case.
2. The document names a type's request component apart, `<Name>Input`, wherever its request schema differs from its answer schema, as before. A payload made required is such a difference, so the types declare the union again as `<Name>Input` where an answer also carries it, and the request types and components that hold it name `<Name>Input`.
3. `arb<Type>` draws what the binder takes, by the rules [Property-test arbitraries](arbitraries.md#how-values-are-drawn) states: a text within its `Bytes` at either end, a set at its `Count` with distinct items, a union case's payload as its case struct reads it, and a raw member as its case types it. A string draws any Unicode scalar text, where it drew printable ASCII, so a property that assumed ASCII text now meets any scalar. Drop a filter that kept request draws within those rules; keep one for the limits that page lists, such as a row's `MaxBody`, which a text drawn at the top of a large `Bytes` can now pass. A type both directions carry keeps `arb<Type>` for its answer form.
4. Regenerate the client and the document. The types and the document change where your registry has such a union, and the wire version moves with the document; `arbitraries.gen.ts` changes for every registry that writes it.

## The arbitraries draw each type's declared form

### Source

1. `Generate` refuses a type with no finite value in a form it is written in ([What Generate refuses](type-mapping.md#what-generate-refuses)), which it generated before. Break the cycle in the form it names: lower a `Count`'s least items to zero, or let that form leave a field of the cycle out or send it as `null`.

### Client

1. Install fast-check 5 beside `arbitraries.gen.ts`, which imports `import * as fc from "fast-check"`; it imported fast-check's default export, which fast-check 5 lacks.
2. `arb<Type>` of a type only a request carries draws its request form ([Property-test arbitraries](arbitraries.md#the-module)). It drew the answer form, which the strict tsconfig refused where an answer value does not fit the request type, such as a pointer member the answer may send as `null`. A `time.Time` draws RFC 3339 text, where it drew any string, and the capped draw of a list whose `Count` needs items holds that many, where it held none. A property test that sends drawn request values to the server needs no filter for these.
3. Regenerate the client.

## A request byte slice's element reads and writes alike

### Source

1. Take httpwire's steps up to `v1.0.0-dev.78` first: `git diff httpwire/v1.0.0-dev.77..httpwire/v1.0.0-dev.78 -- httpwire/docs/migrating.md` lists them. wiregen requires that version.
2. For a request slice that [Byte slices](type-mapping.md#byte-slices) refuses because its element has a reader and no writer, which the client sent as base64: remove the element's read methods to keep base64, or, to send an array of strings, give the element `MarshalText` and `UnmarshalText` and remove any `UnmarshalJSON` or `UnmarshalJSONFrom`.

### Client

1. A request slice that moves from base64 to an array of text crosses in that new form: regenerate the client and deploy it with the server.

## wiregen reads the JSON rules from httpwire's jsonshape

Take httpwire's own steps up to `v1.0.0-dev.77` first: `git diff httpwire/v1.0.0-dev.76..httpwire/v1.0.0-dev.77 -- httpwire/docs/migrating.md` lists them.

### Source

1. Require `github.com/cplieger/go/httpwire` at `v1.0.0-dev.77` beside wiregen. wiregen reads the JSON rules from its `jsonshape` package (`github.com/cplieger/go/httpwire/jsonshape`), so the two move together.

### Client

1. Pin npm `@cplieger/httpwire` to `1.0.0-dev.77`, then regenerate your document, client and reference.

## A request body's readers, and Range bounds

### Source

1. The reader refusals, such as a type that writes its plain shape but reads through `UnmarshalJSON`, now apply where a request body reaches the type alone: a `Params` or `Query` type, which the binder reads from URL text, may hold one.
2. An integer type's `Range`, a decimal map key's type's included, must lie within its kind's range, as the binder holds it: one that passes it is refused, where a field's was narrowed to the kind. Narrow the `Range`.

### Client

1. A decimal key's names are checked against its type's `Range`, before sending and when decoding, where they were checked against its kind's range alone, and the arbitraries draw within it.

## A union's case members carry the union's types

### Source

1. A case struct's member must have the type the union type's member of that name has under its pointers, a `Required` member's included; one of another type is refused. Give the case struct the union's member type.
2. A case member's `,string` quoting is held to the union's on the sides the union crosses alone: read where a request reaches it, written where an answer does. A member the union holds as a `json.RawMessage`, behind a pointer or not, is held to none.

## A type that lists a closed set is registered

### Source

1. A type that declares `Values() []string` and is not a registered enum, or `Cases() (string, map[string]reflect.Type)` and is not a registered union, is refused wherever a value of it is reached, a registered type included, where it was a plain value; a map key keeps its own key rules. Register it with `StringEnum`, `TextEnum` or a `Union`, or drop the method.

### Client

1. Regenerate: such a field is typed by its enum or union, whose decoder checks its members or cases.

## A writer that needs an address is taken where encoding/json addresses it

### Source

1. A type whose preferred writer, `AppendText` or `MarshalText`, is on its pointer receiver alone is now a `string` behind a pointer and as a slice item, where it was refused. Held by value, as a struct member, a map value or an `httpwire.Null`'s value, it stays refused: hold a pointer, or move the method to a value receiver.
2. A writer, or a map key's text method, that an embedded pointer or interface promotes is refused, since it may run on nil. Hold the embedded type as a named member, embed a concrete type by value, or declare the method on the type itself.
3. A `TextEnum` whose value has an `AppendText` beside its `MarshalText`, or whose `MarshalText` is on the pointer alone, is refused, since `encoding/json` would not write the names `MarshalText` gives. Drop the other writer, or move `MarshalText` to a value receiver.
4. A stream method with a type parameter, such as `MarshalJSONTo[T]`, was then no writer, as for `encoding/json`, and the type was planned by its kind. A later release refuses it ([A method with type parameters under a name wiregen reads is refused](#a-method-with-type-parameters-under-a-name-wiregen-reads-is-refused)).

### Client

1. Regenerate: a field of such a type behind a pointer or in a slice is typed `string`.

## One Client-Version header

Take httpwire's own steps for this change, "One Client-Version header" in its `docs/migrating.md`, first.

### Client

1. Regenerate your document, client and reference. On a table whose `ClientVersion` is set, `x-client-floor` and every row's header parameter name `Client-Version`, and `WIRE_VERSION` moves.
2. Have each client you ship send its version in the `Client-Version` request header where it sent the table's old one.

## Upstream carries no message

Take httpwire's own steps for this change, "Upstream carries no message" in its `docs/migrating.md`, first.

### Client

1. Regenerate your document, client and reference. The `Upstream` type holds `service` and `status`, with no `message`, and `WIRE_VERSION` moves. Drop a read of `upstream.message`, and ship the regenerated client with the server: a client on an older `@cplieger/httpwire` refuses an `upstream` member with no `message`.

## A scheme for an admission the request does not carry

Additive. httpwire's steps for this change are "A scheme for an admission the request does not carry" in its `docs/migrating.md`.

### Client

1. Nothing to change: a `SchemeAmbient` scheme writes no `components.securitySchemes` entry and no requirement in a row's `security`, so a regenerated document, client and reference are unchanged and no `WIRE_VERSION` moves.

## A listener's refusals carry the API's Wire-Version

Take httpwire's own steps for this change, "A listener's refusals carry the API's Wire-Version" in its `docs/migrating.md`, first.

### Client

1. Regenerate your document, client and reference. Every row's error codes gain the codes httpserver's gates answer before any route, `loopback_only`, `auth_https_required`, `forwarded_proto_required`, and `cross_origin_refused` where it was missing, and `WIRE_VERSION` moves. Behind `api.Responder()` those refusals carry the API's `Wire-Version`, so the client reads each as `http` with its code, where it read `unexpected`.

## wiregen reads the json/v2 and TextAppender methods

Take httpwire's own steps for this change, "An answer is checked as encoding/json writes it" in its `docs/migrating.md`, first.

### Source

1. A type with `MarshalJSONTo` is refused where a `MarshalJSON` one is, since `encoding/json` writes that method's output, whose shape is unchecked. Drop the method.
2. A type that writes its plain shape or its text but reads through `UnmarshalJSON` or `UnmarshalJSONFrom` is refused where a request body carries it: the client sends the form `encoding/json` writes, which that method need not read. Drop the reader, or move the type out of the request.
3. A map key follows the key plan `jsonshape.PlanKey` answers (`github.com/cplieger/go/httpwire/jsonshape`), as the binder does. A pointer, interface, float or bool key, a bool with text methods included, and a key whose type holds an interface are refused wherever the map crosses. A key whose value writes text with no `UnmarshalText`, and an integer key read through `UnmarshalText` with no text writer on its value, are refused where a request carries them. A string key read through `UnmarshalText` is no longer refused: it is its string on both sides.

### Client

1. A type that writes its text through `AppendText` alone is a string, as `encoding/json` writes it, where it was planned by its kind. A type that reads through `UnmarshalJSONFrom` counts as one that decodes itself.
2. A map key written through `AppendText` is its text, not a decimal integer, so its keys carry no decimal pattern. (A request carrying one with no `UnmarshalText` is refused at generation: Source item 3.)
3. A signed decimal key's names, and a `,string` signed integer, carry the pattern `^(?:0|-?[1-9][0-9]*)$`, which refuses `-0`, in the document and in the client's checks.

## A request sends a member an embedded pointer promotes

Take httpwire's own steps for this change, "The binder reads every member encoding/json writes" in its `docs/migrating.md`, first.

### Source

1. A union whose `Required` lists a member an embedded pointer promotes is refused, since an answer leaves that member out when the pointer is nil. Move the field into the case struct, or embed its owner by value.
2. A field whose json tag has the `embed` option and no name is refused, since the default Go 1.27 build flattens it and classic `encoding/json` keeps it one member. Embed the field, or drop the option.
3. A type with a tagged embedded pointer to an unexported struct is refused, since `encoding/json` cannot allocate it to decode into. Export the type, or embed it by value.
4. In a request, the `,string` option on a type with a marshaler or an unmarshaler without the other is refused, since `encoding/json` applies the option on one side only. Drop the option, or give the type both methods.

### Client

1. A request form now requires a member an embedded pointer promotes, unless its own field is a pointer or under an omit option that applies (`omitempty` never omits a struct), as httpwire's binder always did: a call that left it out compiled and was refused with `invalid_body` and the field code `required`. Send it.
2. A request type's members follow httpwire's selection: a tagged unexported embedded struct is one member, and a struct reached twice at one depth keeps the members of the struct it embeds. Two fields sharing a name at one depth across embedded subtrees drop the name, as `encoding/json` does.

### Wire

1. Regenerate your document, client and reference. A request schema's `required` lists gain the members an embedded pointer promotes, and `WIRE_VERSION` moves where they change.

## The document names Wire-Passive

Take httpwire's own steps for this change, "Wire-Passive marks a read the client starts on its own" in its `docs/migrating.md`, first.

### Wire

1. Regenerate your document, client and reference. httpwire's concepts in them name `Wire-Passive`, so `WIRE_VERSION` moves.

## A path argument holding / or \ is refused locally

### Client

1. A path argument holding `/` or `\` is refused locally as an invalid argument: the descriptor's `request()` answers `undefined` and the call answers `invalid` with nothing sent. It previously reached the listener, which answered `400 non_canonical_path` without `Wire-Version`, so the call answered `unexpected`. A caller that handled `unexpected` for such a value handles `invalid` instead. Literal `%2F` text is still escaped and sent.

## Every row lists non_canonical_path

Take httpwire's own steps for this change, "Every row lists non_canonical_path" in its `docs/migrating.md`, first.

### Wire

1. Regenerate your document, client and reference. Every row's error codes gain `non_canonical_path`, and `WIRE_VERSION` moves.

## A /.well-known/ row is named at the path it is served at

### Wire

1. Regenerate your document, client and reference. A row under `/.well-known/`, such as the API catalog row, is now named at the path the API serves it at, `/.well-known/api-catalog`, rather than under the table's `Prefix` (`/api/.well-known/api-catalog`, which nothing served). wiregen reads each row's path from httpwire's `Table.Path`. Only a table with such a row and a nonempty `Prefix` sees a change: that row's path and `WIRE_VERSION` move, and nothing else in the output does.

## NoEffect and PreLookup on httpserver's pre-handler refusals

This change requires httpserver/v3 `v3.0.0-dev.43`. Take httpwire's own steps for this change, "NoEffect and PreLookup on httpserver's pre-handler refusals" in its `docs/migrating.md`, first.

### Wire

1. Regenerate your document, client and reference. Every row's `host_not_allowed` entry gains `no_effect` and `pre_lookup`, and its `not_found` entry `no_effect`; each generated endpoint's `noEffect` and `preLookup` lists name them, and `WIRE_VERSION` moves.

## Upgrading to v3.0.0-dev.54

This release requires httpwire `v1.0.0-dev.56`, which serves `Keyed` rows, and httpserver/v3 `v3.0.0-dev.37` and filesafe `v1.3.0-dev.5`. Take httpwire's own steps, "Upgrading to v1.0.0-dev.56" in its `docs/migrating.md`, first.

### Source

1. Fix the table where `Derive` names it before you regenerate: `Generate` reads only the table `Derive` answers, so a row on a reserved verb of another shape, a `PATCH` row, `PersonActions` on a `Keyed` row that is not `PersonOnly` or a `RecentAuth` past `RecentFullSignIn` stops it as it stops `Derive`.
2. Rename your imports of each renamed row: a row's operation id and every TypeScript name the client writes for it follow its name. For example, `items.drop` renamed to `items.delete` turns `itemsDrop`, `itemsDropEndpoint`, `ItemsDropArgs` and `ItemsDropError` into `itemsDelete`, `itemsDeleteEndpoint`, `ItemsDeleteArgs` and `ItemsDeleteError`.
3. Drop `idempotency_record_stale` and `idempotency_record_expired` from any switch over a row's `codes` or `ERROR_CODES`, since the generated client no longer lists them.

### Wire

1. `x-access.recent_auth` is `"step_up"` or `"full_sign_in"`, the row's `Access.RecentAuth`, where it was `true`. The API reference says "after a recent step-up" or "after a recent full sign-in" where it said "authenticated recently".
2. `x-idempotency` carries `window_s` only: `scope`, `concurrent`, `kept` and `result` are gone from it and from the reference's Idempotency line.
3. `idempotency_record_stale` and `idempotency_record_expired` leave every `Keyed` row's union, `x-error-codes` entry, `ERROR_CODES` entry and reference row.
4. A row that lists `action_unresolved` carries it at 409 with its detail `ActionUnresolved` (`action_id`, `since`), which the client decodes with `decodeActionUnresolved`.
5. The shared concepts (`x-concepts`, and the reference's concept sections) carry httpwire's new text on idempotency, the envelope and the request id, and `idempotency_credential_changed` and `idempotency_store_full` carry new remediations. Every document's `WIRE_VERSION` moves, so deploy the regenerated document, reference and client together.
6. On a table with a `SchemeMutualTLS` scheme, every write row's union now holds `cross_origin_refused`, which httpserver's gate answers. A cookie table's write rows hold it as before.

### Stored state

None. Regenerate every output and commit it.

## Upgrading to v3.0.0-dev.50

This release is additive: a registry with no `TSNames` generates the same files.

### Source

- To register two packages' types or enums of one Go name, such as `forges.Kind` and `subject.Kind`, register both and give one a `TSNames` entry keyed by its `TypeRef`: `TSNames: map[wiregen.Type]string{wiregen.TypeRef[forges.Kind](): "ForgeKind"}`. Its TypeScript type, decoder, member list, arbitrary, OpenAPI component and decoder error path all take the new name.

## Upgrading to v3.0.0-dev.48

This release requires httpwire `v1.0.0-dev.49`, which adds `Table.Areas`, the shared concepts and the reference row.

### Source

- Add `WithReferenceFiles(htmlPath, markdownPath)` to every `Generate` with a `Table`; it is required there, and refused without one. Commit both files beside the document (`docs/api-reference.html`, `docs/api-reference.md`), add them to your CI's regenerate-and-diff, and serve the HTML page with httpwire's `ReferenceEndpoint`, `ReferenceBinding` and `WithReference` ([The API reference](reference.md)).
- Hold every `Description` (rows, areas, `OpenAPIInfo`) to [the Markdown subset](reference.md#the-markdown-subset): paragraphs, `-` and `1.` lists with blank lines around them, fenced code, `` `code` ``, `_emphasis_`, `**strong**`, `[text](https://…)` and `<https://…>` links, `#` links to the page's anchors, and `#` and `##` headings outside row descriptions, a `##` only under a `#`. `Generate` names each refused construct with its line, column and fix; most fixes are a backslash (`\_`, `\*`, `\<`), the other emphasis style, or angle brackets around a bare URL. It also refuses what would fail markdownlint or html-validate over the pages: a bare URL or e-mail address, a skipped heading level, two sibling headings with one text, a heading ending in punctuation, a paragraph that is only emphasis, a code span with an edge space, an empty link, trailing white space, a heading holding a combining mark (write the composed form), and a title over 70 UTF-16 code units with its version.
- Keep long prose in `.md` files inside a Go package and embed them (`//go:embed`); a pattern may not climb with `..`. A file with several `#` headings opens with a paragraph (markdownlint MD025).
- A link to `http-client.md#rule-N` moves to `concepts/client-answers.md#rule-N`; each rule is now a heading `Rule N`.
- Pin `@cplieger/reactive` 3.0.0-dev.2 or later. The generated `ClientOpts` takes `keepalive?: true`, which sends the request with fetch's `keepalive`, so it can outlive the page, and refuses a body over 64 KiB with nothing sent. A hand-written transport that `@cplieger/reactive/fetch` resolves to honours it the same way ([the transport module](http-client.md#transport-module)).

### Wire

- Each operation carries `tags: [<area>]`, and the document carries a root `tags` list from `Table.Areas` and a root `x-concepts` list of httpwire's and wiregen's shared concepts. Regenerate; `WIRE_VERSION` moves, so deploy the regenerated document, reference and client together.

### Stored state

None. Regenerate every output and commit it.

## Upgrading to v3.0.0-dev.43

This release builds on httpwire `v1.0.0-dev.46`, which accepts snake-case row names, answers errcode's field facts natively, folds an HTTP adapter's rows, codes and topics into a table, refuses `null` on a request's pointer member, adds `httpwire.Null[T]` and reads a list's `Set()`, and on errcode `v1.0.0-dev.6`, httpserver/v3 `v3.0.0-dev.25` and sse/v3 `v3.0.0-dev.17`.

### Source

- A row name's TypeScript name now splits on `_` as well as `.`, so `toasts.mark_seen` gives `toastsMarkSeen`, `ToastsMarkSeenArgs` and `toastsMarkSeenEndpoint` where it gave `toastsMark_seen`. Rename your imports of a row whose name holds `_`. A name with an empty `_`-separated part, such as `a.b__c` or `__proto__`, is refused, and so are two rows that give one TypeScript name, such as `toasts.mark_seen` and `toasts.mark.seen`.
- The generated `FieldError` and `FieldRange` types and components are now `EnvelopeField` and `EnvelopeRange`, and `RangeUnit` is errcode's: rename imports of them, and rename an app type colliding with the new names. Each row's client also exports `<Row>FieldCode`, the codes its refusal's fields may carry.
- An `httpwire.Null[T]` field is published as `T` that may be `null`, in both directions, with `T`'s bounds (TS `T | null`). wiregen refuses one whose `T` can itself encode as `null` (a pointer, slice, map, `[]byte`, `json.RawMessage` or another `Null`), and httpwire's Derive refuses one in a row's `Params` or `Query`.
- A type only a request carries, a row's `Request`, `Params` or `Query` and the types only they reach, has no decoder: `decode<Name>` is gone for it, since decoders read answers and the client never decodes a body it sends. Drop imports of such a decoder; check a request value with the type itself.
- httpwire's Derive now refuses a row name outside `<area>.<verb>` snake case, such as `toasts.markSeen`, and refuses the `ClientHeader` the [Fetch standard](https://fetch.spec.whatwg.org/#forbidden-request-header) forbids a script to set, which wiregen refused after it. Fix the table where `Derive` names it.
- A slice type declaring `Set() bool` that answers true is a set: its schema states `uniqueItems: true`, its decoder refuses a repeated item through the new `checkUnique`, and its arbitrary draws distinct items. wiregen refuses a `Set` answering false, one on a type that is no slice, and one over members that are not a string, integer or bool kind written as themselves.

### Wire

- A request's pointer member is now optional and never `null`, as httpwire's binder refuses `null` on it: its TypeScript type drops `| null` (`ref?: Tag`), its request schema drops the `null` alternative, and a type whose request form now equals its response form loses its `<Name>Input` form. Send no member where you sent `null`.
- A document records each adapter's provenance: `x-adapter` on an operation an adapter brought, `adapter` on each `x-error-codes` entry an adapter's code set gave, and a root `x-topics` list of every declared topic family with its adapter (`toasts:{receiver}` for a per-receiver one).

### Stored state

None. Regenerate the client.

## Upgrading to v3.0.0-dev.33

### Source

- Hand `Registry.Table` the table `httpwire.Derive` returned: `Generate` refuses a copy of it, or a table Derive never saw, with `pass the table through httpwire.Derive`. An edit made to the table after `Derive` is never checked, so derive the table again after changing it. `Generate` no longer repeats Derive's checks of names, methods, paths, kinds, successes, content types, schemes, codes, `Params` and URL arguments.

### Wire

- Each success of a JSON row declares optional `Location` and `ETag` response headers, which httpwire's `Status[T]` sets when its handler gives them. Regenerate the document; `WIRE_VERSION` moves with it.

### Stored state

None. Regenerate every output and commit it, and deploy the regenerated document and client together.

## Upgrading to v3.0.0-dev.30

### Source

- Drop `WithDeadsetEdges` and `WithDeadsetEdgesFile`, and delete the `deadset-edges.json` they wrote, or its `wiregen/` edges when it also holds edges of your own. Every run with `WithTSDir` now writes `wiregen-manifest.json` beside the TypeScript, pairing each generated export with its Go symbol, and deadset reads it from there ([The manifest](generated-files.md#the-manifest)). Commit it with the other generated files.
- Move any `.gen.ts` file that the run does not write out of the TS directory, and delete an output your registry no longer produces, such as `client.gen.ts` once its table is gone: Generate now refuses a TS directory holding one. Two `Generate` calls sharing a TS directory get one directory each.
- In chartdata, `contract/wiregen-manifest.json` replaces `deadset-edges.json`; update vendor scripts that copy `contract/`.

### Wire

None.

### Stored state

None. Regenerate every output and commit it.

## Upgrading to v3.0.0-dev.27

This release builds on httpwire's response-ownership tag (Go `v1.0.0-dev.34`, npm `1.0.0-dev.29` or later), httpserver/v3 `v3.0.0-dev.15` and errcode `v1.0.0-dev.4`. Follow httpwire's own migrating guide for the server half; these steps cover the generator.

### Source

- Replace `MaxBytes() int` on a string type with `Bytes() (lo, hi int)`, and `MaxItems() int` on a query list with `Count() (lo, hi int)`. Both state both ends, `0 <= lo <= hi` with `hi` at least 1. One `Count` now bounds a JSON array and a query list alike, so a list type no longer needs two methods.
- Give every registered enum type `Values() []string` on the value receiver, listing its members in the order the document lists them. Its members now come from that method, not from its constants. An enum with no `Values`, an empty one or one listing a member twice is refused ([Enums](type-mapping.md#enums)).
- Give every union's type `Cases() (tag string, cases map[string]reflect.Type)` on the value receiver. It names the tag and, per tag value, the struct whose JSON members that case takes besides the tag, with the payload member typed as its `PayloadTypes` entry. A `Union` that disagrees with it, or names a type without it, is refused ([Unions](type-mapping.md#unions)).
- Name an enum's and a union's `Type` with `TypeRef` or `TypeOf`. A `Type{PkgPath, Name}` spelled by hand carries no Go type to call `Values` or `Cases` on, and is refused in those two roles.
- Catalogs in tests and fixtures are built with httpwire's `NewCatalog` in one call, and the server-side `Guard` is httpwire's two-method value Guard. Follow httpwire's guide for both.

### Wire

- A string's schema states `x-min-bytes` when `Bytes`' lower end is above 0, and every list's schema states both `minItems` and `maxItems`. The generated `checkBytes` takes both ends.
- A JSON row may answer a 202 with no body. The document's 202 has no content, and the client reads it as it reads a 204.
- The error-code unions follow httpwire's table: `maintenance`, `accounts_unavailable` and `store_unavailable` leave the rows that cannot answer them, and `http11_required` joins the rows that refuse an HTTP/1.0 request. Regenerate `ERROR_CODES` and the per-row unions.
- `WIRE_VERSION` is httpwire's hash of the document's bytes, so any change to the document, a summary or a description included, moves it.

### Stored state

None. Regenerate every output and commit it, and deploy the regenerated document and client together: the wire version moves.

## Upgrading to v3.0.0-dev.23

v3.0.0-dev.19 to v3.0.0-dev.22 carry v3.0.0-dev.18's API with newer dependencies, so these steps apply from any of them. This release builds on httpwire v1.0.0-dev.20.

### Source

- Update an annotation naming as `ClientResult<…>` the result of a row whose error union holds a code with a detail type (`httpwire.SetDetail`): it is now `Detailed<ClientResult<…>>`, whose `http` arm carries `detail?` typed by its code, and a detail that breaks its type answers `decode` ([Typed error detail](http-client.md#typed-error-detail)). Such a client claims `ErrorDetails`, `Detailed`, `DetailArm` and `withDetail`; rename an app type of one of those names.
- Give every integer field whose range can pass ±(2^53-1) a type with a `Range` within it, or tag it `json:",string"`: an `int64` or `uint64` with no `Range`, and an `int`, `uint` or `uintptr` on a 64-bit target, are refused, since a JavaScript number past 2^53-1, its maximum safe integer, does not hold every integer exactly. Only a signed type takes a `Range`, as httpwire's `Derive` requires: move an unsigned type with a `Range` to its signed kind. A `,string` field is a TypeScript `string` holding the decimal text, checked against its kind's range and a signed type's `Range`, which it keeps. Give a wide slice element or map value a struct of its own holding a `,string` member, since `,string` does not reach into a collection ([Type mapping](type-mapping.md#field-rules)).
- Give a `Const` whose value is past ±(2^53-1) a value within it, or send it another way: `Generate` refuses it, since a TypeScript number literal cannot hold it exactly.
- Update an annotation of a request body built in TypeScript whose type a response also carries and whose request form differs: the body argument now takes `<Type>Input`, in which a pointer is optional and a nilable field admits `null`. Such a client claims `<Type>Input`; rename an app type of that name.

### Wire

- A status where one of a row's codes declares a detail type answers a `oneOf` of one `Envelope.<code>` component per code at that status, discriminated by `code`, in place of `Envelope`: read a detailed code's error body as its variant, whose `detail` is the code's type.
- Every other error status's body is the envelope's schema inline, its `code` an `enum` of the codes the row answers at that status, in place of a `$ref` to `Envelope`, and the document has no `Envelope` component. A code that declares no detail type states `detail` as `{"enum": []}`, since httpwire's binder never writes one, and the client leaves one that comes all the same under `envelope.detail`.
- A struct's response component states `additionalProperties: true`, and only its request form stays closed: a validator reading answers admits a member it does not know. A type that crosses one way is one component under its own name, with no `Input` suffix; only a type that crosses both ways keeps an `Input` request form. Update a reference to a one-way `<Type>Input` component.
- The generated decoders and the client refuse an integer map key outside its kind's range or two keys naming one integer, as httpwire's binder does.
- The generated decoders refuse an integer past ±(2^53-1) (`Number.isSafeInteger`), and httpwire's own integers carry the ranges `httpwire.Bounds` states: `retry_after_ms` from 0, an upstream `status` from 100 to 599, a list's `offset` and `total` from 0 to 999,999,999,999,999.

### Stored state

None. Regenerate every output and commit it. A field promoted from a standard-library struct no longer carries its doc comment as JSDoc.

## Upgrading to v3.0.0-dev.18

v3.0.0-dev.2 to v3.0.0-dev.17 carry v3.0.0-dev.1's API with newer dependencies, so these steps apply from any earlier v3 tag. This release builds on httpwire v1.0.0-dev.20.

### Source

- Drop `Registry.Check` and the `Drift` types (`Drift`, `DriftKind`, `DriftStale`, `DriftMissing`, `DriftExtra`): run your generator in CI and fail when the committed `*.gen.*` files differ from its output, as cplieger/ci's wiregen drift step does for any `package main` that imports wiregen directly.
- Call `httpwire.WireVersion(doc)` in place of `wiregen.WireVersion`.
- Drop `Registry.DocumentOnly`: every row now gets its client function, so give a row the browser must not call an access rule that refuses it.
- Drop `Registry.TSNameOverride`, `Registry.EnumTSNameOverride` and `Registry.PathNameOverride`: rename the Go type to change its TypeScript name, component name and decoder error path. A type or enum named as a TypeScript reserved word is refused; rename it.
- Drop `Registry.Mappings` and the `Mapping` type: a field whose type only writes itself through `MarshalJSON` is refused, so give it a plain wire type of your own and convert at the handler. `time.Time` and `json.RawMessage` still generate.
- Drop `WithServers`, `Server` and `ServerVariable`, and `OpenAPIInfo.SecuritySchemes` and `SecurityScheme`: declare each scheme in `httpwire.Table.Schemes` and name the ones a row accepts in its `Access.Schemes`.
- Drop the file, import and header options (`WithTypesFile`, `WithDecodersFile`, `WithValidatorsFile`, `WithEventsFile`, `WithConstantsFile`, `WithClientFile`, `WithTypesImport`, `WithValidatorsImport`, `WithArbitrariesImport`, `WithTransportImport`, `WithHeaderComment`). Every TypeScript output takes its fixed name under `WithTSDir` (`types.gen.ts`, `decoders.gen.ts`, `validators.gen.ts`, `events.gen.ts`, `constants.gen.ts`, `client.gen.ts`), so update the imports that named the old files. Replace `WithArbitrariesFile(name)` with `WithArbitraries(true)`, which writes `arbitraries.gen.ts`.
- Point a hand-written transport at the client by resolving `@cplieger/reactive/fetch` to it with a bundler alias, in place of `WithTransportImport`. It reads keyedness and the window from the spec's `replay: {windowMs}`, sends `opts.key` as `Idempotency-Key` and `opts.expect` as `Account-Expect`, and handles the spec's `route`, `noEffect`, `preLookup`, `setsAccount`, `headers` and a `{kind: "bytes", value, type}` body, as [the transport module](http-client.md#transport-module) states. `ERROR_CODES` entries carry `noEffect` and `preLookup`.
- Pass a `Keyed` row's idempotency key as `opts.key` in place of `{attempt: {state, request}}`; `KeyedOpts`, `KeyedResult`, `ActionState`, `Prepared` and `Expect` are gone. Pass the expected account as `opts.expect`, a string, in place of `Expect {account, generation}`. Read a `Keyed` row's window from its `request()` spec as `replay.windowMs`; descriptors drop `idempotencyWindowMs`.
- On a `Public` conditional row, pass the validator as the second argument, then the options: `coversGet({id}, etag, opts)` in place of `coversGet({id, ifNoneMatch: etag})`, and `coversGetEndpoint.request({id}, etag)` likewise. A conditional row that is not `Public` takes no validator and its result has no `NotModified` arm, since its answers are `no-store`: drop the argument.
- Pass each `Headers` field of a row as its own argument, named from the header in camel case (`Fixture-As` is `fixtureAs`), and the body of a `RequestTypes` row as a `Blob`, with `bodyType` when the row lists more than one media type.
- Drop a `HEAD` row, which Generate refuses as httpwire's `Derive` does: its GET row answers HEAD with no body. A hand-written transport treats a HEAD spec built from a GET descriptor as a read: it sends no `Wire-Version` and matches the GET row's `route`.
- Mark the change feed row with httpwire's `Feed`: the row name `events.stream` no longer yields `x-feed` and `FEED_VERSION`. A `ClientHeader` naming a header httpwire or the transport sets is refused.
- Set `WithTSDir` to write TypeScript: a run without it now writes only the document, and a run that sets neither `WithTSDir` nor `WithOpenAPIFiles` is refused. `WithArbitraries(true)`, `WithDeadsetEdges`, `Registry.Constants` and a registry with no `Table` are refused without `WithTSDir`.
- Drop from `Types` every struct or named map a row, event or union reaches: it is generated as if listed. Two reached types with one generated name are refused naming both import paths; rename one.
- Pin npm `@cplieger/httpwire` to `1.0.0-dev.20` and the `@cplieger/reactive` release whose `/fetch` exports `EndpointSpec<S, M>` and `ConditionalSpec<S>` with type parameters, takes an `undefined` spec in `clientRequest` (answering `invalid` with nothing sent) and sends each spec's `wire`. That reactive release lands after this tag and pins it. On httpwire dev.20, leave `erasableSyntaxOnly` off, and turn `exactOptionalPropertyTypes` on in a project importing `@cplieger/httpwire/testing`, until httpwire's next tag.
- Configure the transport once at startup with its hooks alone, `configureClient({ onWireChanged, onAuthLost, authLostCodes })`, imported from `@cplieger/reactive/fetch`, before the first generated call: a call made with no configuration answers `invalid` and sends nothing. Pass it no version: every spec carries its own client's `WIRE_VERSION` as `wire`, so a page importing two generated clients, a product table's and a host's, sends each table's writes under that table's version.
- In a hand-written transport, send a write's `Wire-Version` from `spec.wire` and judge its answer by that value, answer `invalid` for an `undefined` spec or a `wire` that is not 16 lowercase hex digits, keep the one exception (a write's JSON 409 `wire_mismatch` under another well-formed version is `http`), handle the `refused` and `truncated` results, `sent` on `network`, `timeout` and `cancelled`, and the `noEffect` and `preLookup` flags, and decode envelopes with dev.20's `decodeEnvelope(bytes)`, in mocks too.
- Navigate to a `SetsCredential` GET row (a `Raw` sign-in link or a `Redirect` callback) and open a `Stream` row's feed in place of calling a function: those rows get a descriptor and no function. Every other row's descriptor and function are as before.
- On a `Public` conditional call, pass options without a validator as `coversGet(args, undefined, opts)`, and on such a row taking no arguments pass `coverList(undefined, etag, opts)` and `coverListEndpoint.request(undefined, etag)`. Remove an `<Name>Args` import whose only member was `ifNoneMatch`. A `Public` conditional row also claims `<name>Request`; rename an app type of that name.
- Pass a `Keyed` row's key as the raw 22 to 255 base64url characters in `opts.key`: the transport quotes it once. Reuse the same key when a person resends the same request, and pass `expect: ""` for a signed-out screen, which differs from leaving `expect` out.
- `FieldRange.of` narrows from `string` to `RangeUnit`: update fixtures that build one, and rename an app type colliding with the new generated name. Make an optional query value an own property of the arguments object: one a prototype getter supplies is not sent.
- Declare an integer row header whose range passes 2^53 - 1 as a decimal string type, and drop a row header a browser's Fetch forbids a script to set (`Accept-Encoding`, `Origin`, any `Sec-` or `Proxy-` name): both are refused. A text header argument outside visible ASCII and interior spaces now answers `invalid` with nothing sent.
- Delete the outputs the removed file options wrote under other names. Resolve `fast-check` in a project using `arbitraries.gen.ts`, whose sibling imports are fixed `.js` specifiers. Give the OpenAPI document a `.gen.` name (`api/openapi.gen.json`) so CI's drift step diffs it, and update its `go:embed`. Deploy the regenerated document and client together: the wire version can change.
- In chartdata, import `contract/types.gen.ts` in place of `contract/frame.ts` and update vendor scripts that copy it. Regenerate it with `go run ./cmd/gen` from `chartdata/internal/gen`, then sync the vendored copy. The JSON fixtures update separately.

### Wire

- The document has no `servers`: serve it beside the API it describes, since its paths resolve against where it is served.
- Every struct component states `additionalProperties: false`, as httpwire's binder reads it.
- `components.securitySchemes` holds only the schemes some row names, and each operation's `security` lists its row's schemes.
- `x-error-codes` entries carry `pre_lookup: true` where the catalog flags the code.
- A conditional read's 200 declares a required `ETag` header, and a `RequestTypes` row a required `requestBody` with one entry per media type.
- Every write declares an `Account-Expect` header parameter, required on a `SetsCredential` row.
- Every spec a descriptor builds carries `wire`, its document's `WIRE_VERSION`, which the transport sends as a write's `Wire-Version`.
- `WIRE_VERSION` is the API document's `httpwire.WireVersion`, so it changes only when the document does: a deploy that changes only the front-end bundle keeps it, and an app that offers a reload on a new bundle compares a build id of its own.

### Stored state

None. Regenerate every output and commit it.

## Upgrading to v3.0.0-dev.1

### Source

- Replace every `github.com/cplieger/go/wiregen/v2` import with `github.com/cplieger/go/wiregen/v3` and run `go get github.com/cplieger/go/wiregen/v3`.
- Move your routes from `Registry.Endpoints` to a derived httpwire table in `Registry.Table`: `Registry.Endpoints`, `Registry.ErrorEnvelope` and the `Endpoint`, `Header`, `Kind`, `Success`, `ErrorRef` and `SecurityRequirement` types are removed, and every error body is `httpwire.Envelope`.
- Pass `WithServers` for the document's servers in place of `Endpoint.Servers`, and add `WithOpenAPIFiles`, which a registry with a table needs.
- Replace a `Pattern() string` method on a wire type, which wiregen now refuses: a fixed set of values becomes a `StringEnum` or `TextEnum`, any other shape an `encoding.TextUnmarshaler` with a `MaxBytes` bound, and a `Mappings` schema keeps to the keywords `httpwire.ParseSchema` reads.
- Point a hand-written transport named by `WithTransportImport` at the new contract, or drop `WithTransportImport` to use `@cplieger/reactive/fetch`: it exports `ClientResult<T, E>` in place of `ApiResult<T, E>`, reads `spec.answers[status]` to pick the body reader and `spec.body.value` for a JSON body, and for a `Keyed` row exports `Expect`, `ActionState`, `Prepared` and `KeyedResult` and sends `Idempotency-Key` from the attempt's state.
- Pass the answer's status as the second argument where your code calls a descriptor's `decode` itself.
- Call a `Keyed` row's function with the attempt, `{attempt: {state, request}}`, in place of an idempotency key.

### Wire

- Stop reading `x-personal` and `x-events-access` from the document, which no longer carries them.

### Stored state

None. Regenerate every output and commit it.
