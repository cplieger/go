# @cplieger/httpwire

> Typed error envelope and request headers for the cplieger web APIs. The TypeScript half of httpwire.

The TypeScript half of [github.com/cplieger/go/httpwire](https://github.com/cplieger/go/tree/dev/httpwire). It reads the wire a Go `httpwire` API answers: the error envelope every refusal carries and the instants in a body. It writes the `If-Match` value a conditional write sends; a Keyed write's `Idempotency-Key` is the caller's own key, quoted as an RFC 9651 String. The `./testing` entry holds the fixtures both halves are tested against and a fake server that answers only what a generated endpoint list can answer. It has no runtime dependencies.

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

- `decodeEnvelope(body)` reads an error body's bytes (an `ArrayBuffer` or a view, as `res.arrayBuffer()` answers) by the rules of [the error envelope](https://github.com/cplieger/go/blob/dev/httpwire/docs/concepts/envelope.md), which the Go `DecodeEnvelope` holds too, and answers `undefined` for a body that breaks one. A proxy's HTML error page, for example, is never read as a refusal. A number in `detail` whose token rounds onto an integer it does not spell (`9007199254740993`, `503.00000000000001`) reads as `NaN`, which a generated detail decoder refuses as `decode`. `upstream` names the other service behind a failure, never its text, and `detail` holds facts the server checked: show a detail string as text under your own sentence, never as markup. `MAX_ENVELOPE_BYTES` and `MAX_DETAIL_BYTES` are the envelope's and its detail's byte bounds, `RANGE_UNITS` the units a `range` field's bound names, and `SCHEMA_FIELD_CODES` errcode's eight field codes. `WIRE_CODES` lists the codes the Go catalog holds at its start, with the `httpserver/v3` version this release requires.
- `ifMatchHeader(tag)` writes the `If-Match` value for a tag a read answered, the tag in double quotes, and answers `undefined` for a tag holding a `"` or a character outside visible ASCII, which no server tag holds.
- `parseInstant(text)` reads an RFC 3339 `date-time` as a Go server writes it, with 0 to 9 fraction digits, into Unix milliseconds, the same number for two instants in the same millisecond; any other text throws a `SyntaxError` that names none of it. ECMAScript's date-time format, which `Date.parse` is specified for, has no fraction or exactly three fraction digits, so compare instants through `parseInstant`, never as text, and give a `<time datetime>` `new Date(parseInstant(text)).toISOString()`.
- `parseApiVersion(text)` reads a `Wire-Version` value or a generated client's `WIRE_VERSION` as `{ major, minor }`, and answers `undefined` for any other text. `apiVersionServes(server, built)` says whether an API of the first version serves a client built for the second: the same major, and no lower minor ([The wire version](https://github.com/cplieger/go/blob/dev/httpwire/docs/concepts/wire-version.md)).
- `WIRE_VERSION_HEADER`, `PASSIVE_HEADER`, `CLIENT_VERSION_HEADER`, `IDEMPOTENCY_HEADER` and `REQUEST_ID_HEADER` are the header names both halves use.

The package calls no member a non-secure context lacks (`crypto.randomUUID`, `crypto.subtle`, `navigator.locks`, `navigator.clipboard`), and a test over its published sources fails on one.

## Testing a client (`@cplieger/httpwire/testing`)

- `ENVELOPE_FIXTURES` holds the envelopes both decoders accept or refuse, each `{ name, body, valid }`.
- `PAGE_FIXTURES` holds three page tables with the answer a listener gives for each path, which a client-side router is held to. A case marked `refused` is a path the listener's gates answer with 400 `non_canonical_path` before any page matches. Every other case is what `httpserver.PageMatcher` gives: a page with its params, a redirect, or no page. A case marked `serverOnly` holds a dot segment a browser's URL parser removes before a router sees the path.
- `createFakeServer({ endpoints, wireVersion, errorCodes })` (`errorCodes` a generated client's `ERROR_CODES`, or a map of `ErrorCodeSpec` entries: `status`, `remediation`, `noEffect` and `preLookup`) returns a `fetch` that answers only what the generated rows can answer. `answer(ep, data, { status })` runs the row's own decoder on what the client will read first, `refuse(ep, code, { reason, fields, retryAfterMs, upstream, detail })` registers a refusal of a code of the row's union and checks, with a placeholder request id, that `decodeEnvelope` accepts its envelope, `stream()` serves the `events.stream` row where no answer is registered for it and returns a handle whose `push(event, data)` sends one frame to every open connection, and `calls` lists what the client sent. `account` is the signed-in session's hint (`""` signed out, settable as another tab would sign in or out), `setsCredential` the rows that set it and `publicRows` the table's `Public` rows: a request to a row not in `publicRows` whose `Account-Expect` is malformed or names another account, or a write naming none by a session or to a `setsCredential` row, is refused `account_mismatch`, and `answer(ep, data, { accountHint })` on a `setsCredential` row signs in or out, and with no `accountHint` keeps the session. An answer or refusal the test registers carries, by default, `Wire-Version`, `X-Request-Id`, `Cache-Control: no-store` and `Account-Hint`, which a `publicRows` row carries only on a `setsCredential` answer given an `accountHint`; an answer's own `headers` are laid over them. A request to no row, or to a row with no answer that the fake's own checks let through (the account check above, and a `HEAD` on a `setsCredential` row, which answers 405 `method_not_allowed`), rejects and is reported through `reportError` where the runtime has it (browsers, Deno and Bun, not Node.js), so there a client that swallows the rejection still fails its test.
- `refuse` sends a refusal's wait as `retry_after_ms` and as `Retry-After` in whole seconds rounded up. The wait is `retryAfterMs` when it is positive, else the fake's built-in default for the 429s `held_limit`, `rate_limited` and `too_many_auth_failures` and httpwire's retryable 503s. It throws for a wait that is not a safe integer of milliseconds and for a 429 with no wait, so a test gives an app's own 429 its wait. It also throws for a positive wait on `internal_error`, which the catalog writes with no other member.
- `RESEND_CASES` holds writes whose answer may be lost, for a client that sends them again as [Sending a write again](https://github.com/cplieger/go/blob/dev/httpwire/docs/concepts/resend.md) says. Each case gives what every sending gets back, how many sendings there are, and how the write has to end.
- `TRANSPORT_FIXTURE` is the contract every transport over this wire passes, built from httpwire's `testdata/transport.json` with each parameterized case expanded into one case per entry, named `<case> (<entry>)`. Each case (`TransportCase`) gives the spec and options the transport is called with, the `key` its request carries on a `Keyed` row, the requests it must send in order and what the server does with each (`TransportExchange`), the result it must give (`TransportWant`, a `ClientResult` arm or `notModified`), and how often it calls its hooks and `console.error`. `serveTransportCase(c)` serves one case and records the requests, rejecting one off the next exchange's sequence, method or path, or not sent with `mode: "same-origin"`, `cache: "no-store"`, `redirect: "manual"` and `credentials: "same-origin"`. It does not compare the sent headers with the case, so a test compares them itself. An `answer` or `refuse` exchange is served by `createFakeServer` with the exchange's `account` as its session, so a request its account check refuses gets `account_mismatch` in place of the case's answer. A transport makes the key of a call itself and sends a write again by itself, so the test puts `c.key` in place of the random key and ends the call at its first pause. A test looks like this:

```ts
import { serveTransportCase, TRANSPORT_FIXTURE } from "@cplieger/httpwire/testing";

for (const c of TRANSPORT_FIXTURE.cases) {
  it(c.name, async () => {
    const served = serveTransportCase(c);
    const result = await callTransport(served.fetch, c.spec, c.opts, c.key); // your transport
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

- **Browsers**: its tests run in Chromium, Firefox and WebKit. It needs `String.prototype.isWellFormed` (Chrome 111, Firefox 119, Safari 16.4); every other API it calls is older.
- **Node.js**: both entries run under a TypeScript-aware toolchain (a bundler, vitest, tsx), and a test runs both entries in Node.js with no DOM. It needs Node.js 22, the first release with all of ES2024. The source uses only syntax Node.js's type stripping erases (`erasableSyntaxOnly`), and a test loads both entries that way with a resolve hook mapping each `.js` specifier to its `.ts` file. Node.js does not strip types from a file under `node_modules`, so plain `node` cannot load the npm package.
- **Deno**: install from JSR, which rewrites the source's `.js` import specifiers to its `.ts` files at publish.
- **Bun**: reads the source from either registry as it is.
- **Cloudflare Workers**: not tested, and listed as unsupported on JSR.

## Full documentation

The Go API is in the [module README](https://github.com/cplieger/go/tree/dev/httpwire#readme). The headers, the cursor and the tag are in [The wire](https://github.com/cplieger/go/blob/dev/httpwire/docs/wire.md), the envelope's members and bounds in [The error envelope](https://github.com/cplieger/go/blob/dev/httpwire/docs/concepts/envelope.md), and the fixtures and the Go test helpers in [Testing](https://github.com/cplieger/go/blob/dev/httpwire/docs/testing.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
