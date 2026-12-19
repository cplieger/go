# @cplieger/httpwire

> Typed error envelope and request headers for the cplieger web APIs. The TypeScript half of httpwire.

The TypeScript half of [github.com/cplieger/go/httpwire](https://github.com/cplieger/go/tree/main/httpwire). It reads the wire a Go `httpwire` API answers: the error envelope every refusal carries and the instants in a body. It writes the `If-Match` value a conditional write sends; a Keyed write's `Idempotency-Key` is the caller's own key, quoted as an RFC 9651 String. The `./testing` entry holds the fixtures both halves are tested against and a fake server that answers only what a generated endpoint list can answer. It has no runtime dependencies.

## Install

```sh
npx jsr add @cplieger/httpwire
# or
npm i @cplieger/httpwire
```

The package ships TypeScript source written to ES2024 (it calls `String.prototype.isWellFormed`), so the project compiling it needs `target` and `lib` at ES2024 or later; a lower `lib` fails with TS2550. It type-checks with `exactOptionalPropertyTypes` and `noUncheckedIndexedAccess` each on or off. It runs on Node.js 22 or later.

## Usage

```ts
import { decodeEnvelope, ifMatchHeader, parseInstant } from "@cplieger/httpwire";

const ifMatch = ifMatchHeader(item.tag);
if (ifMatch === undefined) throw new Error("not a tag a read answered");
const res = await fetch(`/api/items/${item.id}`, {
  method: "PUT",
  headers: { "Content-Type": "application/json", "If-Match": ifMatch },
  body: JSON.stringify({ name }),
});
if (!res.ok) {
  const env = decodeEnvelope(await res.arrayBuffer().catch(() => new ArrayBuffer(0)));
  showRefusal(env?.code ?? "unknown", env?.remediation, env?.request_id);
}

addRow(item.name, parseInstant(item.created_at));
```

## The main entry

- `decodeEnvelope(body)` reads an error body's bytes (an `ArrayBuffer` or a view, as `res.arrayBuffer()` answers) by the rules the Go `DecodeEnvelope` holds, an object naming a member twice refused as Go refuses it, and answers `undefined` for anything else, so a body from a proxy is never read as a refusal. `code`, `message`, `remediation` and `request_id` are always present; `reason`, `fields`, `retry_after_ms`, `upstream` and `detail` only when the server sent them. A `range` field carries `range`, the bound it broke (`min`, `max`, and `of`, one of `RANGE_UNITS`). `detail` is the code's typed detail, one object whose strings are single lines of at most 512 bytes and whose JSON is at most `MAX_DETAIL_BYTES`; a number in it whose token rounds onto an integer it does not spell (`9007199254740993`, `503.00000000000001`) is `NaN`, which a generated detail decoder refuses as `decode`. `upstream` names the other service behind a failure and the status it answered, never its text, and `detail` holds facts the server checked: show a detail string as text under your own sentence, never as markup. `WIRE_CODES` lists the codes the Go catalog holds at its start, with the `httpserver/v3` version this release requires, and `SCHEMA_FIELD_CODES` errcode's eight field codes, each written with a fixed `message`; a field's `code` may also be a code of its row's error union, whose remediation is then its `message`. A field's `path` is dotted members in the case the row declares, each with optional `[...]` elements (a list index, an item's id or a map key).
- `ifMatchHeader(tag)` writes the `If-Match` value for a tag a read answered, the tag in double quotes, and answers `undefined` for a tag holding a `"` or a character outside visible ASCII, which no server tag holds.
- `parseInstant(text)` reads an RFC 3339 `date-time` as a Go server writes it (uppercase `T`, 0 to 9 fraction digits, `Z` or a `±hh:mm` offset) as Unix milliseconds, truncating past the third fraction digit; any other text throws a `SyntaxError` that names none of it. `Date.parse` is specified only for exactly three fraction digits, so compare instants through `parseInstant`, never as text, and give a `<time datetime>` `new Date(parseInstant(text)).toISOString()`.
- `WIRE_VERSION_HEADER`, `PASSIVE_HEADER`, `CLIENT_VERSION_HEADER`, `IDEMPOTENCY_HEADER` and `REQUEST_ID_HEADER` are the header names both halves use.

The package calls no member a non-secure context lacks (`crypto.randomUUID`, `crypto.subtle`, `navigator.locks`, `navigator.clipboard`), and a test over its published sources fails on one.

## Testing a client (`@cplieger/httpwire/testing`)

- `ENVELOPE_FIXTURES` holds the envelopes both decoders accept or refuse, each `{ name, body, valid }`.
- `PAGE_FIXTURES` holds three page tables with the answer a listener gives for each path, which a client-side router is held to. A case marked `refused` is a path the listener's gates answer with 400 `non_canonical_path` before any page matches: an encoded `/` or `\` in a segment, an encoded dot segment, or a path the router would clean. Every other case is the match `httpserver.PageMatcher` gives. A case marked `serverOnly` holds a dot segment a browser's URL parser removes before a router sees the path.
- `createFakeServer({ endpoints, wireVersion, errorCodes })` (`errorCodes` each code's `status`, `remediation`, `noEffect` and `preLookup`, as `x-error-codes` publishes them) returns a `fetch` that answers only what the generated rows can answer. `answer(ep, data, { status })` runs the row's own decoder on `data` first (a `Blob` for a bytes row is passed to the decoder as it is and answered as its bytes and media type), `refuse(ep, code, { reason, fields, retryAfterMs, upstream, detail })` writes an envelope for a code of the row's union as httpwire's `Catalog.WriteError` does, a wait also as `Retry-After` in whole seconds rounded up, `stream()` pushes frames to the `events.stream` row's connections, and `calls` lists what the client sent. `account` is the signed-in session's hint (`""` signed out, settable as another tab would sign in or out), `setsCredential` the rows that set it and `publicRows` the table's `Public` rows: every answer carries `Cache-Control: no-store` and, but on a `publicRows` row, `Account-Hint`; a request to a row not in `publicRows` whose `Account-Expect` is malformed or names another account, or a write naming none by a session or to a `setsCredential` row, is refused `account_mismatch` as httpwire's server refuses it; and `answer(ep, data, { accountHint })` on a `setsCredential` row signs in or out as `SetAccountHint` does, and with no `accountHint` keeps the session, as the binder keeps the admitted hint. A request to a row with no answer, or to no row, rejects and is reported through `reportError` where the runtime has it (browsers, Deno and Bun, not Node.js), so a client that swallows the rejection still fails its test.
- `refuse` writes a refusal's wait as the server's writer does: a positive `retryAfterMs`, a safe integer of milliseconds, else the built-in default of the 429s `held_limit`, `rate_limited` and `too_many_auth_failures` and of httpwire's retryable 503s. It throws for a 429 with neither, so a test gives an app's own 429 its wait.
- `TRANSPORT_FIXTURE` is the contract every transport over this wire passes, built from httpwire's `testdata/transport.json` with each parameterized case expanded into one case per entry, named `<case> (<entry>)`: each case gives the `EndpointSpec` and options the transport is called with, the requests it must send in order (none when it must send nothing), what the server does with each (an answer, a refusal, a raw answer, no answer, an opaque redirect, a body cut or stalled after some bytes, or a delay), the `ClientResult` arm the transport must give, and how often it calls `onWireChanged`, `onAuthLost` and `console.error` (`calls`, an absent count being 0; `opts.authLostCodes` and `opts.throwingHooks` set up the hooks). Every answer and refusal is one the Go binder writes for the same request, at its status, `Wire-Version`, media type and code, before a case's `headers` are laid over it; anything else a server would not write is a `raw` answer. `opts.account.expect` is the call's `opts.expect`, which the transport sends as `Account-Expect`; each exchange's `account` is the server's session for that request; and a case's `hint` is the `Account-Hint` the answer names (`null` when it names none or a malformed one), which the caller reads to re-read who is signed in. `serveTransportCase(c)` serves one case and records the requests, rejecting one not sent with `mode: "same-origin"`, `cache: "no-store"`, `redirect: "manual"` and `credentials: "same-origin"`:

```ts
import { serveTransportCase, TRANSPORT_FIXTURE } from "@cplieger/httpwire/testing";

for (const c of TRANSPORT_FIXTURE.cases) {
  it(c.name, async () => {
    const served = serveTransportCase(c);
    const result = await callTransport(served.fetch, c.spec, c.opts); // your transport
    expect(result).toMatchObject(c.want);
    expect(served.sent).toHaveLength(c.exchanges.length);
    for (const [i, x] of c.exchanges.entries()) {
      const req = served.sent[i];
      expect(req?.method).toBe(x.request.method);
      for (const [name, value] of Object.entries(x.request.headers)) {
        expect(req?.headers.get(name)).toBe(value);
      }
    }
  });
}
```

## Runtime compatibility

The package ships TypeScript source and calls only web-platform APIs, so it runs wherever that source is compiled or read as TypeScript:

- **Browsers**: its tests run in Chromium, Firefox and WebKit. It needs `String.prototype.isWellFormed` (Chrome 111, Firefox 119, Safari 16.4); every other API it calls is older. `decodeEnvelope` refuses an integer member's rounded token only where a `JSON.parse` reviver receives the token's source (Chrome 114, Firefox 135, Safari 18.4, Node.js 21); an older browser skips that one check.
- **Node.js**: both entries run under a TypeScript-aware toolchain (a bundler, vitest, tsx), and a test runs both entries in Node.js with no DOM. It needs Node.js 22, the first release with all of ES2024. The source uses only syntax Node.js's type stripping erases (`erasableSyntaxOnly`), and a test loads both entries that way with a resolve hook mapping each `.js` specifier to its `.ts` file. Node.js does not strip types from a file under `node_modules`, so plain `node` cannot load the npm package.
- **Deno**: install from JSR, which rewrites the source's `.js` import specifiers to its `.ts` files at publish.
- **Bun**: reads the source from either registry as it is.
- **Cloudflare Workers**: not tested, and listed as unsupported on JSR.

## Full documentation

The Go API is in the [module README](https://github.com/cplieger/go/tree/main/httpwire#readme). The headers, the envelope's bounds, the cursor and the tag are in [The wire](https://github.com/cplieger/go/blob/main/httpwire/docs/wire.md), and the fixtures and the Go test helpers are in [Testing](https://github.com/cplieger/go/blob/main/httpwire/docs/testing.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
