# @cplieger/httpwire

> Typed error envelope and request headers for the cplieger web APIs. The TypeScript half of httpwire.

The TypeScript half of [github.com/cplieger/go/httpwire](https://github.com/cplieger/go/tree/dev/httpwire). It reads the wire a Go `httpwire` API answers: the error envelope every refusal carries and the instants in a body. It writes the `If-Match` value a conditional write sends; a Keyed write's `Idempotency-Key` is the caller's own key, quoted as an RFC 9651 String. The `./lists` entry keeps the lists on a page the same as on the server. The `./testing` entry holds the fixtures both halves are tested against and a fake server that answers only what a generated endpoint list can answer. It has no runtime dependencies.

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

## Live lists (`@cplieger/httpwire/lists`)

A list on the page changes as soon as it changes on the server, in a background tab too. The server says at which version each list is, and the page reads a list again when that is another version than the one it shows. After sleep, a lost connection or a restart of the server the page compares versions again, so nothing has to be caught up on.

```ts
import { liveLists } from "@cplieger/httpwire/lists";
import { listsLiveEndpoint, listsNowEndpoint } from "./api/client.gen.ts";

const live = liveLists({
  live: listsLiveEndpoint.path,
  now: listsNowEndpoint.path,
  worker: BUNDLE_URLS.lists_worker,
  onAccount: () => location.reload(),
});

const tasks = live.show({
  read: (o) => api.tasksList({ limit: 50 }, o),
  draw: (data) => render(data.items),
  clear: () => render([]),
  onState: (s) => header.asOf(s),
});
await tasks.now();
```

- `live` and `now` are the paths of the API's `lists.live` and `lists.now`. `worker` is the served address of `@cplieger/httpwire/lists/worker`, a script that all tabs of the browser share, so that they use one connection. List it as an entry of your bundle and serve it under a name that changes with its content. A page that cannot start it asks every 3 seconds.
- `read` makes one call of a generated client and passes `o` on, which holds a `signal` and, on a read the page makes by itself, `passive`. Its answer names the lists it shows in the header `List-Version`. An answer without that header is reported as an error and counts as failed.
- `draw` gets the data of a read that still counts. A read that was stopped, took over 10 seconds or was made for another account is never drawn.
- `clear` is called when the server refuses the list with 401, 403, 404 or 410, when the caller may no longer read it, and when the account changes.
- `onState` is called with `{ is, since }` when a list goes from one state to another, and when `since` changes while it is not `current`. `current` means that the page shows what the server has. `behind` means that the page has not been able to say so for 5 seconds, and `since` is when it last could. `refused` means that the list was cleared because it may not be read. `state()` gives the same at any time. A page that has nothing to show yet looks at `now()`, which answers as soon as the first read has ended.
- `now()` reads the list at once. It resolves to `{ ok: true }` when that read is drawn, or to `{ ok: false, why }` with `refused`, `failed` or `stopped`. It never rejects.
- `stop()` ends one list, and `close()` ends all of them.
- `onAccount` is called once when another account signs in or somebody signs out, in any tab. Every list is cleared and stopped by then, so start the page again.

A list with "Load more" reads through `pages(n, one)`. `n()` says how many pages are open. `one` reads the page after `last`, or answers `undefined` when `last` was the end. `draw` then gets all pages. When the list changes between two pages, the read begins again, twice at most.

```ts
import { pages } from "@cplieger/httpwire/lists";

let open = 1;
const tasks = live.show({
  read: pages(
    () => open,
    (last, o) => {
      if (last !== undefined && last.next_cursor === undefined) return undefined;
      return api.tasksList({ limit: 50, cursor: last?.next_cursor }, o);
    },
  ),
  draw: (all) => render(all.flatMap((page) => page.items)),
  clear: () => render([]),
});
more.onclick = () => {
  open++;
  void tasks.now();
};
```

## Testing a client (`@cplieger/httpwire/testing`)

- `ENVELOPE_FIXTURES` holds the envelopes both decoders accept or refuse, each `{ name, body, valid }`.
- `PAGE_FIXTURES` holds three page tables with the answer a listener gives for each path, which a client-side router is held to. A case marked `refused` is a path the listener's gates answer with 400 `non_canonical_path` before any page matches. Every other case is what `httpserver.PageMatcher` gives: a page with its params, a redirect, or no page. A case marked `serverOnly` holds a dot segment a browser's URL parser removes before a router sees the path.
- `createFakeServer({ endpoints, wireVersion, errorCodes })` (`errorCodes` a generated client's `ERROR_CODES`, or a map of `ErrorCodeSpec` entries: `status`, `remediation`, `noEffect` and `preLookup`) returns a `fetch` that answers only what the generated rows can answer. `answer(ep, data, { status })` runs the row's own decoder on what the client will read first, `refuse(ep, code, { reason, fields, retryAfterMs, upstream, detail, challenge })` registers a refusal of a code of the row's union and checks, with a placeholder request id, that `decodeEnvelope` accepts its envelope, `stream()` serves the `events.stream` row where no answer is registered for it and returns a handle whose `push(event, data)` sends one frame to every open connection, and `calls` lists what the client sent. `account` is the signed-in session's hint (`""` signed out, settable as another tab would sign in or out), `setsCredential` the rows that set it and `publicRows` the table's `Public` rows: a request to a row not in `publicRows` whose `Account-Expect` is malformed or names another account, or a write naming none by a session or to a `setsCredential` row, is refused `account_mismatch`, and `answer(ep, data, { accountHint })` on a `setsCredential` row signs in or out, and with no `accountHint` keeps the session. An answer or refusal the test registers carries, by default, `Wire-Version`, `X-Request-Id`, `Cache-Control: no-store` and `Account-Hint`, which a `publicRows` row carries only on a `setsCredential` answer given an `accountHint`; an answer's own `headers` are laid over them. A request to no row, or to a row with no answer that the fake's own checks let through (the account check above, and a `HEAD` on a `setsCredential` row, which answers 405 `method_not_allowed`), rejects and is reported through `reportError` where the runtime has it (browsers, Deno and Bun, not Node.js), so there a client that swallows the rejection still fails its test.
- `refuse` sends `challenge` as `WWW-Authenticate`. A 401 without one carries `Cookie realm="fake"`, since a real server never sends a 401 without a challenge.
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

- **Browsers**: its tests run in Chromium, Firefox and WebKit. It needs `String.prototype.isWellFormed` (Chrome 111, Firefox 119, Safari 16.4); every other API it calls is older. The `./lists` entry runs in a page, and uses a shared worker with a module script where the browser has one (Chrome 80, Chrome for Android 148, Firefox 114, Safari 16).
- **Node.js**: the main and `./testing` entries run under a TypeScript-aware toolchain (a bundler, vitest, tsx), and a test runs both in Node.js with no DOM. It needs Node.js 22, the first release with all of ES2024. The source uses only syntax Node.js's type stripping erases (`erasableSyntaxOnly`), and a test loads every entry but the worker script that way with a resolve hook mapping each `.js` specifier to its `.ts` file. Node.js does not strip types from a file under `node_modules`, so plain `node` cannot load the npm package.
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
