import { describe, expect, it } from "vitest";
import transportFile from "../../testdata/transport.json?raw";
import { decodeEnvelope } from "../envelope.js";
import { idempotencyKeyHeader } from "../headers.js";
import {
  createFakeServer,
  serveTransportCase,
  TRANSPORT_FIXTURE,
  type TransportAccount,
  type TransportCase,
  type TransportCredential,
  type TransportNone,
  type TransportSession,
  type TransportWant,
} from "./index.js";

const corpus = JSON.parse(transportFile) as {
  readonly wireVersion: string;
  readonly errorCodes: unknown;
  readonly rows: readonly {
    readonly name: string;
    readonly method: string;
    readonly path: string;
    readonly codes: readonly string[];
    readonly statuses: readonly number[];
  }[];
  readonly cases: readonly unknown[];
};

const ORIGIN = "https://app.invalid";
// What the contract has every request go with, in a `none` realm, credentialed or not; a
// `session` realm's credentials are "same-origin".
const INIT = {
  mode: "same-origin",
  cache: "no-store",
  redirect: "manual",
  credentials: "omit",
} as const;
// "The hint": 128 random bits as base64url, or "" signed out.
const CANONICAL_HINT = /^(?:[A-Za-z0-9_-]{22})?$/;
const UNKNOWN = "unknown";
const WIRE = /^[0-9a-f]{16}$/;
// RFC 9110 section 5.6.7 IMF-fixdate, the HTTP-date form a sender generates.
const IMF_DATE = /^[A-Z][a-z]{2}, (\d{2}) ([A-Z][a-z]{2}) (\d{4}) (\d{2}):(\d{2}):(\d{2}) GMT$/;
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
// Rule 1's transport-set names.
const TRANSPORT_HEADERS_NAMED = [
  "Content-Type",
  "If-None-Match",
  "Idempotency-Key",
  "Wire-Version",
  "Account-Expect",
  "Authorization",
  "Proxy-Authorization",
  "Cookie",
];
const TRANSPORT_HEADERS = TRANSPORT_HEADERS_NAMED.map((n) => n.toLowerCase());
const SENT_HEADERS = [
  "Content-Type",
  "Wire-Version",
  "If-Match",
  "If-None-Match",
  "Idempotency-Key",
  "Account-Expect",
  "Authorization",
];

function mediaType(h: Headers): string {
  return (h.get("Content-Type") ?? "").split(";")[0]?.trim().toLowerCase() ?? "";
}

function retryAfterHeader(h: Headers): number | undefined {
  const v = h.get("Retry-After");
  if (v === null) {
    return undefined;
  }
  if (/^\d+$/.test(v)) {
    return Number(v) * 1000;
  }
  const m = IMF_DATE.exec(v);
  const month = MONTHS.indexOf(m?.[2] ?? "");
  if (m === null || month < 0) {
    return undefined;
  }
  const [day, year, hour, min, sec] = [m[1], m[3], m[4], m[5], m[6]].map(Number);
  const at = Date.UTC(year ?? 0, month, day, hour, min, sec);
  return Math.max(0, at - Date.now());
}

// The exact value of a JSON number token when it is an integer, so a token rounding onto a safe
// integer is told apart from the integer itself.
function exactInteger(source: string): bigint | undefined {
  const m = /^(-?)(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(source);
  if (m === null) {
    return undefined;
  }
  const frac = m[3] ?? "";
  const digits = BigInt((m[2] ?? "") + frac);
  const exp = Number(m[4] ?? "0") - frac.length;
  if (Math.abs(exp) > 400) {
    return digits === 0n ? 0n : undefined;
  }
  let n: bigint;
  if (exp >= 0) {
    n = digits * 10n ** BigInt(exp);
  } else {
    const p = 10n ** BigInt(-exp);
    if (digits % p !== 0n) {
      return undefined;
    }
    n = digits / p;
  }
  return m[1] === "-" ? -n : n;
}

function parseJSON(buf: ArrayBuffer): unknown {
  const text = new TextDecoder("utf-8", { fatal: true }).decode(buf);
  return JSON.parse(text, (_key, value: unknown, context?: { readonly source?: string }) => {
    const source = context?.source;
    if (typeof value !== "number" || source === undefined) {
      return value;
    }
    // An integer token past the safe range rounds onto a neighbour, as 9007199254740993 does.
    if (/^-?\d+$/.test(source) && !Number.isSafeInteger(value)) {
      throw new SyntaxError(`${source} is not a safe integer`);
    }
    if (Number.isSafeInteger(value) && exactInteger(source) !== BigInt(value)) {
      throw new SyntaxError(`${source} is not the integer ${String(value)}`);
    }
    return value;
  }) as unknown;
}

function sessionOf(c: TransportCase): TransportSession | undefined {
  const realm = c.opts?.account;
  return realm?.mode === "session" ? realm : undefined;
}

function noneOf(c: TransportCase): TransportNone | undefined {
  const realm = c.opts?.account;
  return realm?.mode === "none" ? realm : undefined;
}

// "The expected account", `none`: a principal is `<issuer>:<id>`, the issuer holding no `:`.
const PRINCIPAL = /^[^:]+:.+$/;

// What `credential()` answers, read as the transport reads it: a throw, `null`, an empty field or
// a malformed principal is no credential.
function wellFormed(
  cred: TransportCredential,
): { readonly principal: string; readonly authorization: string } | undefined {
  const call = (): TransportCredential => {
    if (cred !== null && "throws" in cred) {
      throw new Error("credential() threw");
    }
    return cred;
  };
  let got: TransportCredential;
  try {
    got = call();
  } catch {
    return undefined;
  }
  return got !== null &&
    !("throws" in got) &&
    got.authorization !== "" &&
    PRINCIPAL.test(got.principal)
    ? got
    : undefined;
}

// Rule 1's checks that a case's spec and options can fail.
function invalid(c: TransportCase): boolean {
  const { spec, opts } = c;
  const url = new URL(spec.path, ORIGIN);
  const names = Object.keys(spec.headers ?? {}).map((n) => n.toLowerCase());
  const read = spec.method === "GET" || spec.method === "HEAD";
  const session = sessionOf(c);
  const none = noneOf(c);
  try {
    new Headers(spec.headers);
  } catch {
    return true;
  }
  return (
    (spec.setsAccount !== undefined && (session === undefined || spec.replay !== undefined)) ||
    (session !== undefined &&
      !read &&
      (session.expect === undefined || session.expect.account === UNKNOWN)) ||
    (none !== undefined &&
      (wellFormed(none.credential) === undefined || (!read && none.expect === undefined))) ||
    url.origin !== ORIGIN ||
    url.username !== "" ||
    url.password !== "" ||
    new Set(names).size !== names.length ||
    names.some((n) => TRANSPORT_HEADERS.includes(n)) ||
    (spec.ifNoneMatch !== undefined && spec.method !== "GET") ||
    (spec.replay !== undefined &&
      (read ||
        spec.ifNoneMatch !== undefined ||
        spec.body?.kind === "bytes" ||
        Object.values(spec.answers).some((a) => a.body === "bytes"))) ||
    Object.keys(spec.answers).some((s) => Number(s) < 200 || Number(s) > 299) ||
    !routeMatches(spec.route, spec.method, url.pathname) ||
    (opts?.key !== undefined) !== (spec.replay !== undefined)
  );
}

function routeMatches(route: string, method: string, path: string): boolean {
  const [rm, pattern] = route.split(" ");
  // A synthesized HEAD descriptor carries its GET row's route.
  if ((rm !== method && !(method === "HEAD" && rm === "GET")) || pattern === undefined) {
    return false;
  }
  const want = pattern.split("/");
  const got = path.split("/");
  return (
    want.length === got.length &&
    want.every((w, i) => (/^\{\w+\}$/.test(w) ? (got[i] ?? "") !== "" : w === got[i]))
  );
}

/** How often the reference transport called each hook, and reported a throwing one. */
interface Calls {
  onWireChanged: number;
  onAuthLost: number;
  onAccountChanged: number;
  reported: number;
}

function call(
  c: TransportCase,
  calls: Calls,
  name: "onWireChanged" | "onAuthLost" | "onAccountChanged",
): void {
  calls[name]++;
  try {
    if (c.opts?.throwingHooks === true) {
      throw new Error(`${name} threw`);
    }
  } catch {
    calls.reported++;
  }
}

/** A `session` realm's `D` and `G`, the request's expectation, and what its answer did to them. */
interface Account {
  readonly expect: TransportAccount;
  state: { account: string; generation: number };
  // G before this request's own answer moved it.
  before: number;
  moved: boolean;
  hint: string | undefined;
}

function known(account: string): boolean {
  return account !== UNKNOWN;
}

function accountHint(h: Headers): string | undefined {
  const v = h.get("Account-Hint");
  const m = v === null ? null : /^"([\x20\x21\x23-\x5b\x5d-\x7e]*)"$/.exec(v);
  const hint = m?.[1];
  return hint !== undefined && CANONICAL_HINT.test(hint) ? hint : undefined;
}

function superseded(a: Account, status: number, sent: boolean): TransportWant {
  const { expect, state } = a;
  const otherAccount =
    expect.generation === a.before &&
    known(expect.account) &&
    known(state.account) &&
    expect.account !== state.account;
  return { ok: false, failure: "superseded", status, sent, otherAccount };
}

// "The expected account", the checks at answer: an answer from this API naming another account
// is adopted or moves D, only for a request of the current generation.
function atAnswer(c: TransportCase, a: Account | undefined, res: Response, calls: Calls): void {
  if (a === undefined) {
    return;
  }
  const { expect, state } = a;
  a.before = state.generation;
  a.hint = accountHint(res.headers);
  if (a.hint === undefined || a.hint === state.account || expect.generation !== state.generation) {
    return;
  }
  if (!known(state.account)) {
    state.account = a.hint;
  } else if (expect.account === state.account) {
    state.account = a.hint;
    state.generation++;
  } else {
    return;
  }
  a.moved = true;
  call(c, calls, "onAccountChanged");
}

// The checks at delivery, after the arm is chosen and any move.
function deliver(c: TransportCase, a: Account | undefined, got: TransportWant): TransportWant {
  if (a === undefined) {
    return got;
  }
  const { expect, state } = a;
  const status = got.status;
  if (
    !got.ok &&
    (got.failure === "http" || got.failure === "refused") &&
    got.code === "account_mismatch" &&
    a.hint !== undefined &&
    a.hint !== expect.account
  ) {
    return superseded(a, status, true);
  }
  if (a.moved && c.spec.setsAccount === true) {
    return got;
  }
  const named = a.hint === undefined || a.hint === state.account;
  if (
    expect.generation === state.generation &&
    (expect.account === state.account || (!known(expect.account) && named))
  ) {
    return got;
  }
  return superseded(a, status, true);
}

// A transport written from the client contract's rules 1 to 10, "Reading a body", "Media types
// and Retry-After" and "The expected account", so each case's want is checked against what the
// fixture really serves.
async function clientRequest(
  c: TransportCase,
  fetchFn: typeof fetch,
  calls: Calls,
): Promise<{ readonly got: TransportWant; readonly account?: TransportAccount }> {
  const realm = sessionOf(c);
  const start = { account: realm?.account ?? UNKNOWN, generation: realm?.generation ?? 0 };
  const a: Account | undefined =
    realm === undefined
      ? undefined
      : {
          expect: realm.expect ?? { ...start },
          state: start,
          before: start.generation,
          moved: false,
          hint: undefined,
        };
  const got = await send(c, fetchFn, calls, a);
  return a === undefined ? { got } : { got, account: { ...a.state } };
}

async function send(
  c: TransportCase,
  fetchFn: typeof fetch,
  calls: Calls,
  a: Account | undefined,
): Promise<TransportWant> {
  const { spec } = c;
  const opts = c.opts ?? {};
  const ep = TRANSPORT_FIXTURE.endpoints[spec.operation];
  if (ep === undefined) {
    throw new Error(`no row ${spec.operation}`);
  }
  if (invalid(c)) {
    return { ok: false, failure: "invalid", status: 0 };
  }
  const headers = new Headers(spec.headers);
  const write = spec.method !== "GET" && spec.method !== "HEAD";
  if (write) {
    headers.set("Wire-Version", TRANSPORT_FIXTURE.wireVersion);
  }
  if (spec.ifNoneMatch !== undefined) {
    headers.set("If-None-Match", spec.ifNoneMatch);
  }
  if (opts.key !== undefined) {
    const h = idempotencyKeyHeader(opts.key);
    if (h === undefined) {
      return { ok: false, failure: "invalid", status: 0 };
    }
    headers.set("Idempotency-Key", h);
  }
  let body: string | undefined;
  if (spec.body?.kind === "json") {
    body = JSON.stringify(spec.body.value);
    headers.set("Content-Type", "application/json");
  } else if (spec.body?.kind === "bytes") {
    body = spec.body.value;
    headers.set("Content-Type", spec.body.type);
  }
  if (opts.abort === "beforeSend") {
    return { ok: false, failure: "cancelled", status: 0, sent: false };
  }
  if (opts.timeoutMs !== undefined && opts.timeoutMs <= 0) {
    return { ok: false, failure: "timeout", status: 0, sent: false };
  }
  if (a !== undefined) {
    const { expect, state } = a;
    if (
      expect.generation !== state.generation ||
      (known(expect.account) && known(state.account) && expect.account !== state.account)
    ) {
      return superseded(a, 0, false);
    }
    if (known(expect.account)) {
      headers.set("Account-Expect", `"${expect.account}"`);
    }
  }
  const none = noneOf(c);
  const cred = none === undefined ? undefined : wellFormed(none.credential);
  if (none !== undefined && cred !== undefined) {
    if (none.expect !== undefined && none.expect !== cred.principal) {
      return { ok: false, failure: "superseded", status: 0, sent: false, otherAccount: true };
    }
    headers.set("Authorization", cred.authorization);
  }
  const ctrl = new AbortController();
  let source: "timeout" | "cancelled" | undefined;
  const timer =
    opts.timeoutMs === undefined
      ? undefined
      : setTimeout(() => {
          source ??= "timeout";
          ctrl.abort();
        }, opts.timeoutMs);
  try {
    let res: Response;
    try {
      res = await fetchFn(new URL(spec.path, ORIGIN).href, {
        method: spec.method,
        headers,
        signal: ctrl.signal,
        ...INIT,
        ...(a === undefined ? {} : { credentials: "same-origin" }),
        ...(body === undefined ? {} : { body }),
      });
    } catch {
      return deliverNone(
        c,
        answeredAt(c, a, { ok: false, failure: source ?? "network", status: 0, sent: true }),
      );
    }
    if (opts.abort === "duringBody") {
      source ??= "cancelled";
      ctrl.abort();
    }
    return deliverNone(c, deliver(c, a, await choose(c, res, write, () => source, calls, a)));
  } finally {
    clearTimeout(timer);
  }
}

// An exit after send with no answer meets the realm's state when the answer would have arrived.
function answeredAt(c: TransportCase, a: Account | undefined, got: TransportWant): TransportWant {
  arrive(c, a);
  return deliver(c, a, got);
}

// A `none` realm's check on every exit after send: only the principal sent as is delivered, and
// only another well-formed principal is otherAccount.
function deliverNone(c: TransportCase, got: TransportWant): TransportWant {
  const none = noneOf(c);
  const sentAs = none === undefined ? undefined : wellFormed(none.credential);
  if (none === undefined || sentAs === undefined) {
    return got;
  }
  const now = none.then === undefined ? sentAs : wellFormed(none.then);
  if (now?.principal === sentAs.principal) {
    return got;
  }
  return {
    ok: false,
    failure: "superseded",
    status: got.status,
    sent: true,
    otherAccount: now !== undefined,
  };
}

function arrive(c: TransportCase, a: Account | undefined): void {
  const then = sessionOf(c)?.then;
  if (a !== undefined && then !== undefined) {
    a.state = { ...then };
  }
  if (a !== undefined) {
    a.before = a.state.generation;
  }
}

async function choose(
  c: TransportCase,
  res: Response,
  write: boolean,
  aborted: () => "timeout" | "cancelled" | undefined,
  calls: Calls,
  a: Account | undefined,
): Promise<TransportWant> {
  arrive(c, a);
  const { spec } = c;
  const { status } = res;
  const retry = retryAfterHeader(res.headers);
  const after = retry === undefined ? {} : { retryAfterMs: retry };
  if (res.type === "opaqueredirect") {
    return { ok: false, failure: "unexpected", status: 0 };
  }
  const wire = res.headers.get("Wire-Version");
  if (wire !== null && WIRE.test(wire) && wire !== TRANSPORT_FIXTURE.wireVersion) {
    call(c, calls, "onWireChanged");
  }
  if (wire === null || !WIRE.test(wire) || (write && wire !== TRANSPORT_FIXTURE.wireVersion)) {
    await res.body?.cancel();
    return { ok: false, failure: "unexpected", status, ...after };
  }
  atAnswer(c, a, res, calls);
  if (status === 304) {
    await res.body?.cancel();
    return spec.method === "GET" && spec.ifNoneMatch !== undefined
      ? { ok: true, status: 304, notModified: true }
      : { ok: false, failure: "decode", status };
  }
  let buf: ArrayBuffer;
  try {
    buf = await res.arrayBuffer();
  } catch {
    const src = aborted();
    return src === undefined
      ? { ok: false, failure: "truncated", status, ...after }
      : { ok: false, failure: src, status: 0, sent: true };
  }
  const shape = spec.answers[status];
  if (shape !== undefined) {
    return answered(c, res, buf, shape);
  }
  if (status >= 400 && status <= 599) {
    let env;
    try {
      env =
        mediaType(res.headers) === "application/json" ? decodeEnvelope(parseJSON(buf)) : undefined;
    } catch {
      env = undefined;
    }
    if (env === undefined) {
      return { ok: false, failure: "unexpected", status, ...after };
    }
    const ms = env.retry_after_ms ?? retry;
    const envAfter = ms === undefined ? {} : { retryAfterMs: ms };
    if (c.opts?.authLostCodes?.includes(env.code) === true) {
      call(c, calls, "onAuthLost");
    }
    if (!spec.codes.includes(env.code)) {
      return { ok: false, failure: "refused", status, code: env.code, ...envAfter };
    }
    return {
      ok: false,
      failure: "http",
      status,
      code: env.code,
      noEffect: spec.noEffect.includes(env.code),
      preLookup: spec.preLookup.includes(env.code),
      ...envAfter,
    };
  }
  return { ok: false, failure: "decode", status };
}

function answered(
  c: TransportCase,
  res: Response,
  buf: ArrayBuffer,
  shape: TransportCase["spec"]["answers"][number],
): TransportWant {
  const { status } = res;
  const ep = TRANSPORT_FIXTURE.endpoints[c.spec.operation];
  try {
    switch (shape.body) {
      case "none":
        if (buf.byteLength !== 0) {
          return { ok: false, failure: "decode", status };
        }
        return { ok: true, status };
      case "json":
        if (mediaType(res.headers) !== "application/json" || ep === undefined) {
          return { ok: false, failure: "decode", status };
        }
        return { ok: true, status, data: ep.decode(parseJSON(buf), status) };
      case "bytes":
        if (!shape.types.includes(mediaType(res.headers))) {
          return { ok: false, failure: "decode", status };
        }
        return { ok: true, status, data: new TextDecoder("utf-8", { fatal: true }).decode(buf) };
    }
  } catch {
    return { ok: false, failure: "decode", status };
  }
}

// A raw body's text, throwing where the bytes are not UTF-8, which no fake answer writes.
function rawText(a: { readonly body: string; readonly base64?: true }): string {
  if (a.base64 !== true) {
    return a.body;
  }
  const bytes = Uint8Array.from(atob(a.body), (ch) => ch.charCodeAt(0));
  return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
}

function catalogStatus(code: string): number | undefined {
  return Object.hasOwn(TRANSPORT_FIXTURE.errorCodes, code)
    ? TRANSPORT_FIXTURE.errorCodes[code]?.status
    : undefined;
}

describe("TRANSPORT_FIXTURE", () => {
  it("holds the shared corpus the Go parse checks", () => {
    expect(TRANSPORT_FIXTURE.wireVersion).toBe(corpus.wireVersion);
    expect(TRANSPORT_FIXTURE.errorCodes).toEqual(corpus.errorCodes);
    expect(TRANSPORT_FIXTURE.cases).toEqual(corpus.cases);
    const rows = Object.values(TRANSPORT_FIXTURE.endpoints).map(
      ({ name, method, path, codes, statuses }) => ({ name, method, path, codes, statuses }),
    );
    expect(rows).toEqual(corpus.rows);
  });

  it("keys each endpoint by its row name", () => {
    for (const [name, ep] of Object.entries(TRANSPORT_FIXTURE.endpoints)) {
      expect(ep.name).toBe(name);
    }
  });

  it("gives each case a spec its row declares, an invalid one aside", () => {
    for (const c of TRANSPORT_FIXTURE.cases) {
      const ep = TRANSPORT_FIXTURE.endpoints[c.spec.operation];
      expect(ep, c.name).toBeDefined();
      if (!c.want.ok && c.want.failure === "invalid") {
        continue;
      }
      expect(c.spec.method === "HEAD" ? "GET" : c.spec.method, c.name).toBe(ep?.method);
      expect(c.spec.route, c.name).toBe(`${ep?.method ?? ""} ${ep?.path ?? ""}`);
      expect(c.spec.codes, c.name).toEqual(ep?.codes);
      expect(Object.keys(c.spec.answers).map(Number).sort(), c.name).toEqual(
        [...(ep?.statuses ?? [])].sort(),
      );
      expect(
        c.spec.preLookup.every((code) => c.spec.noEffect.includes(code)),
        c.name,
      ).toBe(true);
      expect(
        c.spec.noEffect.every((code) => c.spec.codes.includes(code)),
        c.name,
      ).toBe(true);
    }
  });

  it("covers each row, an If-Match row, a Keyed row and both two-status rows", () => {
    const rows = new Set(TRANSPORT_FIXTURE.cases.map((c) => c.spec.operation));
    expect([...rows].sort()).toEqual(Object.keys(TRANSPORT_FIXTURE.endpoints).sort());
    const statuses = (row: string) =>
      new Set(
        TRANSPORT_FIXTURE.cases.flatMap((c) =>
          c.spec.operation === row && c.want.ok ? [c.want.status] : [],
        ),
      );
    expect(statuses("events.wait")).toEqual(new Set([200, 204]));
    expect(statuses("users.register")).toEqual(new Set([200, 201]));
    expect(
      TRANSPORT_FIXTURE.cases.some((c) => c.spec.headers?.["If-Match"] !== undefined && c.want.ok),
    ).toBe(true);
    expect(TRANSPORT_FIXTURE.cases.some((c) => c.opts?.key !== undefined && c.want.ok)).toBe(true);
    const names = TRANSPORT_FIXTURE.cases.map((c) => c.name);
    expect(new Set(names).size).toBe(names.length);
  });

  // client-contract "What pins it", the arms and their order: each item a fake fetch can build.
  it("names a case for each arm a fake fetch can build", () => {
    const wire = ["absent", "malformed", "doubled", "another"].flatMap((v) =>
      ["read", "write"].flatMap((op) =>
        ["success", "refusal"].map((kind) => `a ${op}'s ${kind} with Wire-Version ${v}`),
      ),
    );
    const named = TRANSPORT_HEADERS_NAMED.map((n) => `a row header named ${n} is invalid`);
    const want = [
      "a lost reply resent with the same key replays 200",
      "a second request under a key in flight is idempotency_in_flight",
      "changed input under one key is idempotency_key_reused",
      "a write's wire_mismatch under another version is unexpected",
      ...wire,
      "a listed preLookup code is http with noEffect and preLookup",
      "a code the catalog does not flag is http with neither",
      "a proxy's HTML 502 is unexpected",
      "HTML on a JSON row's 200 is decode",
      "a 304 to a read sent without If-None-Match is decode",
      "a 304 to a write is decode",
      "a JSON row's 200 as text/plain is decode",
      "a JSON row's 200 that does not parse is decode",
      "read answering a note with no tag is decode",
      "a download in another media type is decode",
      "held wait answering an undeclared 202 is decode",
      "a 300 is decode",
      "register refused with a code outside its union is refused",
      "a Public conditional read's 304 is notModified",
      "a 304 without Wire-Version is unexpected",
      "swapped routes are invalid",
      "a dot-segment path resolving to another row is invalid",
      "replay on a GET is invalid",
      "a Raw descriptor with replay is invalid",
      "replay beside ifNoneMatch is invalid",
      "a synthesized HEAD descriptor reads its GET route",
      "a path on another origin is invalid",
      "a path with userinfo is invalid",
      "a row header named twice in any case is invalid",
      ...named,
      "ifNoneMatch on a PUT is invalid",
      "setsAccount with replay is invalid",
      "setsAccount in a none realm is invalid",
      "an answer status outside 2xx is invalid",
      "replay with a bytes body is invalid",
      "a header value Headers refuses is invalid",
      "a key on a spec without replay is invalid",
      "a Keyed spec without a key is invalid",
      "a download's JSON refusal is http",
      "a download cut after its headers is truncated",
      "a zero-byte download is ok",
      "read cancelled before it is sent is cancelled, not sent",
      "a timeout already fired is timeout, not sent",
      "a cancel and a fired timeout before send is cancelled, not sent",
      "read redirected is unexpected at status 0",
      "a write redirected is unexpected at status 0",
      "read with no answer is network, sent",
      "a write with no answer is network, sent",
      "read cut after its headers is truncated",
      "read cancelled during its body is cancelled, sent",
      "read answered after its timeout is timeout, sent",
      "a body stalled past its timeout is timeout, sent",
      "a cancel during the body with a timeout pending is cancelled, sent",
      "invalid UTF-8 in a JSON success is decode",
      "invalid UTF-8 in an envelope is unexpected",
      "9007199254740993 in a JSON success is decode",
      "1.00000000000000001 in a JSON success is decode",
      "9007199254740991 in a JSON success is ok",
      "a 5xx labelled JSON that does not parse is unexpected",
      "onAuthLost on an http code in authLostCodes",
      "onAuthLost on a refused code in authLostCodes",
      "a 401 outside authLostCodes calls no onAuthLost",
      "a throwing onAuthLost is reported and its result kept",
      "a throwing onWireChanged is reported and its result kept",
      "Retry-After in seconds",
      "Retry-After as a past HTTP-date is 0",
      "an unreadable Retry-After is absent",
      "retry_after_ms wins over Retry-After",
      "a download as text/plain; charset=utf-8 is ok",
    ];
    const names = new Set(TRANSPORT_FIXTURE.cases.map((c) => c.name));
    expect(want.filter((n) => !names.has(n))).toEqual([]);
  });

  // client-contract "What pins it", the expected account: each item a fake fetch can build.
  it("names a case for each expected-account item a fake fetch can build", () => {
    const want = [
      "a first read signed out adopts signed out",
      "a first read signed in adopts its account",
      "a first read after a sibling adopted the same account is delivered",
      "a first read after a sibling adopted another account is superseded",
      "a session write without expect is invalid",
      "a session write expecting an unknown account is invalid",
      "a sign-in moves the account and returns its own arm",
      "a sign-in sent before another move is superseded",
      "a send suspended across a restore is superseded, not sent",
      "a signed-out write after a restore, before the re-read, is not sent",
      "a signed-out write after the re-read meeting B's account_mismatch is superseded",
      "a write under A meeting B's account_mismatch after a read moved to B has no otherAccount",
      "a frozen first read restored after a sign-in never adopts its answer",
      "account_mismatch naming the request's own account is http",
      "a signed-in read of a Public row is delivered",
      "a hintless refusal to a first read after a sibling adopted B is http",
      "a write carrying A after another tab signed in as B is otherAccount",
      "a write queued under A sent after the move is not sent",
      "a late answer from before the move is superseded",
      "a sign-out moves the account to signed out",
      "a sign-in whose body fails to decode still moves the account",
      "a read after a lost sign-in meets account_mismatch and is superseded",
      "a read after its own session was revoked moves to signed out",
      "a malformed Account-Hint moves nothing",
      "a throwing onAccountChanged is reported and the account still moves",
    ];
    const names = new Set(TRANSPORT_FIXTURE.cases.map((c) => c.name));
    expect(want.filter((n) => !names.has(n))).toEqual([]);
  });

  // client-contract "What pins it", the `none` realm and its credential: each item a fake fetch can build.
  it("names a case for each none-realm item a fake fetch can build", () => {
    const bad = [
      "throwing",
      "answering null",
      "with an empty principal",
      "with an empty authorization",
      "with a principal without a colon",
      "with a principal without an issuer",
      "with a principal without an id",
    ];
    const want = [
      "a credentialed read sends its Authorization and no Account-Expect",
      "a credentialed write expecting its principal is delivered",
      "a credentialed write without expect is invalid",
      "setsAccount in a credentialed none realm is invalid",
      "a principal changed before the first send is superseded, not sent",
      "a principal changed across a reload is superseded, not sent",
      "a principal changed during the body read is otherAccount",
      "a principal changed before a send's network failure is otherAccount",
      "a rotated authorization under one principal is delivered",
      ...bad.map((b) => `a credential() ${b} at send is invalid`),
      ...bad.map((b) => `a credential() ${b} after fetch is superseded without otherAccount`),
    ];
    const names = new Set(TRANSPORT_FIXTURE.cases.map((c) => c.name));
    expect(want.filter((n) => !names.has(n))).toEqual([]);
  });

  // A raw answer is one the decoder-checked fake cannot write, so it never stands in for an
  // answer the fake can check.
  it.each(
    TRANSPORT_FIXTURE.cases.flatMap((c) =>
      c.exchanges.flatMap((x) => (x.answer.kind === "raw" ? [{ c, a: x.answer }] : [])),
    ),
  )("$c.name answers what the fake cannot", ({ c, a }) => {
    const ep = TRANSPORT_FIXTURE.endpoints[c.spec.operation];
    if (ep === undefined) {
      throw new Error("no row");
    }
    if (a.status >= 200 && a.status < 300) {
      const fake = createFakeServer(TRANSPORT_FIXTURE);
      let writable: boolean;
      try {
        const data: unknown = JSON.parse(rawText(a));
        fake.answer(ep, data, { status: a.status });
        writable =
          a.headers["Content-Type"] === "application/json" &&
          a.base64 !== true &&
          JSON.stringify(data) === a.body;
      } catch {
        writable = false;
      }
      expect(writable).toBe(false);
      return;
    }
    let env;
    try {
      env = decodeEnvelope(JSON.parse(rawText(a)));
    } catch {
      env = undefined;
    }
    expect(env === undefined || !ep.codes.includes(env.code)).toBe(true);
  });

  it.each(TRANSPORT_FIXTURE.cases)("$name", async (c) => {
    const served = serveTransportCase(c);
    const calls = { onWireChanged: 0, onAuthLost: 0, onAccountChanged: 0, reported: 0 };
    const { got, account } = await clientRequest(c, served.fetch, calls);
    expect(got).toEqual(c.want);
    expect(calls).toEqual({
      onWireChanged: c.calls?.onWireChanged ?? 0,
      onAuthLost: c.calls?.onAuthLost ?? 0,
      onAccountChanged: c.calls?.onAccountChanged ?? 0,
      reported: c.calls?.reported ?? 0,
    });
    const realm = sessionOf(c);
    const arrived = realm?.then ?? {
      account: realm?.account ?? UNKNOWN,
      generation: realm?.generation ?? 0,
    };
    expect(account).toEqual(c.account ?? (realm === undefined ? undefined : arrived));
    expect(served.sent).toHaveLength(c.exchanges.length);
    for (const [i, x] of c.exchanges.entries()) {
      const req = served.sent[i];
      if (req === undefined) {
        continue;
      }
      expect(req.method).toBe(x.request.method);
      expect(new URL(req.url).pathname).toBe(x.request.path);
      for (const name of SENT_HEADERS) {
        expect(req.headers.get(name) ?? undefined, name).toBe(x.request.headers[name]);
      }
      const body = await req.text();
      const want = c.spec.body;
      expect(body === "" ? undefined : body).toBe(
        want === undefined
          ? undefined
          : want.kind === "json"
            ? JSON.stringify(want.value)
            : want.value,
      );
    }
  });
});

describe("serveTransportCase", () => {
  const byName = (name: string): TransportCase => {
    const c = TRANSPORT_FIXTURE.cases.find((x) => x.name === name);
    if (c === undefined) {
      throw new Error(name);
    }
    return c;
  };
  const read = byName("read answers the tag a save sends");
  const withAnswer = (answer: TransportCase["exchanges"][number]["answer"]): TransportCase => ({
    ...read,
    exchanges: [{ request: { method: "GET", path: "/api/notes/n1", headers: {} }, answer }],
  });
  const reported: unknown[] = [];
  const listen = (e: ErrorEvent) => {
    e.preventDefault();
    reported.push(e.error);
  };
  const raw = {
    kind: "raw",
    status: 200,
    headers: { "Content-Type": "application/json", "Wire-Version": TRANSPORT_FIXTURE.wireVersion },
    body: '{"id":"n1","text":"first","tag":"t"}',
  } as const;

  it("rejects and reports a request past the case's exchanges", async () => {
    reported.length = 0;
    globalThis.addEventListener("error", listen);
    try {
      const served = serveTransportCase(read);
      await (await served.fetch(`${ORIGIN}/api/notes/n1`, INIT)).arrayBuffer();
      await expect(served.fetch(`${ORIGIN}/api/notes/n1`, INIT)).rejects.toThrow();
      expect(reported).toHaveLength(1);
      expect(served.sent).toHaveLength(2);
    } finally {
      globalThis.removeEventListener("error", listen);
    }
  });

  it("rejects and reports a request the exchange does not name", async () => {
    reported.length = 0;
    globalThis.addEventListener("error", listen);
    try {
      await expect(
        serveTransportCase(withAnswer(raw)).fetch(`${ORIGIN}/api/notes/n2`, INIT),
      ).rejects.toThrow();
      const put = serveTransportCase(read).fetch(`${ORIGIN}/api/notes/n1`, {
        ...INIT,
        method: "PUT",
      });
      await expect(put).rejects.toThrow();
      expect(reported).toHaveLength(2);
    } finally {
      globalThis.removeEventListener("error", listen);
    }
  });

  it("answers a raw exchange's status, headers and body as written", async () => {
    const res = await serveTransportCase(withAnswer(raw)).fetch(`${ORIGIN}/api/notes/n1`, INIT);
    expect(res.status).toBe(200);
    expect(res.headers.get("Wire-Version")).toBe(TRANSPORT_FIXTURE.wireVersion);
    expect(await res.text()).toBe(raw.body);
  });

  it("answers a refusal with the catalog's envelope", async () => {
    const save = byName("save over a newer tag is stale");
    const res = await serveTransportCase(save).fetch(`${ORIGIN}/api/notes/n1`, {
      ...INIT,
      method: "PUT",
    });
    const env = decodeEnvelope(await res.json());
    expect(res.status).toBe(catalogStatus("stale_version"));
    expect(env?.code).toBe("stale_version");
    expect(env?.remediation).toBe(TRANSPORT_FIXTURE.errorCodes["stale_version"]?.remediation);
  });

  it("rejects a network exchange with a TypeError", async () => {
    await expect(
      serveTransportCase(withAnswer({ kind: "network" })).fetch(`${ORIGIN}/api/notes/n1`, INIT),
    ).rejects.toBeInstanceOf(TypeError);
  });

  it("answers an opaque redirect as status 0 with no headers", async () => {
    const res = await serveTransportCase(withAnswer({ kind: "opaqueRedirect" })).fetch(
      `${ORIGIN}/api/notes/n1`,
      INIT,
    );
    expect(res.type).toBe("opaqueredirect");
    expect(res.status).toBe(0);
    expect([...res.headers]).toEqual([]);
  });

  it("cuts a body after its bytes", async () => {
    const cut = { ...raw, kind: "cutAfter", bytes: 4 } as const;
    const res = await serveTransportCase(withAnswer(cut)).fetch(`${ORIGIN}/api/notes/n1`, INIT);
    expect(res.status).toBe(200);
    const reader = (res.body as ReadableStream<Uint8Array>).getReader();
    let got = 0;
    await expect(
      (async () => {
        for (;;) {
          const r = await reader.read();
          if (r.done) {
            return;
          }
          got += r.value.byteLength;
        }
      })(),
    ).rejects.toThrow();
    expect(got).toBe(4);
  });

  it("delays an answer, and rejects with the signal's reason when it aborts first", async () => {
    const start = Date.now();
    const res = await serveTransportCase(withAnswer({ kind: "delay", ms: 30, answer: raw })).fetch(
      `${ORIGIN}/api/notes/n1`,
      INIT,
    );
    expect(Date.now() - start).toBeGreaterThanOrEqual(25);
    expect(res.status).toBe(200);
    const ctrl = new AbortController();
    const late = serveTransportCase(withAnswer({ kind: "delay", ms: 10_000, answer: raw })).fetch(
      `${ORIGIN}/api/notes/n1`,
      { ...INIT, signal: ctrl.signal },
    );
    ctrl.abort(new DOMException("stop", "AbortError"));
    await expect(late).rejects.toMatchObject({ name: "AbortError" });
  });

  it("fails a body's read once the request signal aborts", async () => {
    const ctrl = new AbortController();
    const res = await serveTransportCase(withAnswer(raw)).fetch(`${ORIGIN}/api/notes/n1`, {
      ...INIT,
      signal: ctrl.signal,
    });
    ctrl.abort();
    await expect(res.arrayBuffer()).rejects.toThrow();
  });

  it("writes an answer's headers over the fake's, a null removing one", async () => {
    const res = await serveTransportCase(
      withAnswer({
        kind: "answer",
        status: 200,
        data: { id: "n1", text: "first", tag: "t" },
        headers: { "Wire-Version": null, "Retry-After": "3" },
      }),
    ).fetch(`${ORIGIN}/api/notes/n1`, INIT);
    expect(res.headers.has("Wire-Version")).toBe(false);
    expect(res.headers.get("Retry-After")).toBe("3");
    expect(res.headers.get("Content-Type")).toBe("application/json");
  });

  it("serves a base64 body as its bytes, and an empty one on a 304 as none", async () => {
    const bytes = await (
      await serveTransportCase(withAnswer({ ...raw, body: "/wA=", base64: true })).fetch(
        `${ORIGIN}/api/notes/n1`,
        INIT,
      )
    ).arrayBuffer();
    expect([...new Uint8Array(bytes)]).toEqual([0xff, 0x00]);
    const res = await serveTransportCase(withAnswer({ ...raw, status: 304, body: "" })).fetch(
      `${ORIGIN}/api/notes/n1`,
      INIT,
    );
    expect(res.status).toBe(304);
    expect(res.body).toBeNull();
  });

  it("stalls a cut body until the request signal aborts", async () => {
    const ctrl = new AbortController();
    const stall = { ...raw, kind: "cutAfter", bytes: 4, stall: true } as const;
    const res = await serveTransportCase(withAnswer(stall)).fetch(`${ORIGIN}/api/notes/n1`, {
      ...INIT,
      signal: ctrl.signal,
    });
    const read = res.arrayBuffer();
    let settled = false;
    void read.then(
      () => (settled = true),
      () => (settled = true),
    );
    await new Promise((r) => setTimeout(r, 30));
    expect(settled).toBe(false);
    ctrl.abort();
    await expect(read).rejects.toThrow();
  });

  it("serves a session realm's request sent with same-origin credentials as its exchange's account", async () => {
    const c = byName("a first read signed in adopts its account");
    const res = await serveTransportCase(c).fetch(`${ORIGIN}/api/notes/n1`, {
      ...INIT,
      credentials: "same-origin",
    });
    expect(res.status).toBe(200);
    expect(res.headers.get("Account-Hint")).toBe(`"${c.exchanges[0]?.account ?? ""}"`);
    reported.length = 0;
    globalThis.addEventListener("error", listen);
    try {
      await expect(serveTransportCase(c).fetch(`${ORIGIN}/api/notes/n1`, INIT)).rejects.toThrow();
      expect(reported).toHaveLength(1);
    } finally {
      globalThis.removeEventListener("error", listen);
    }
  });

  it.each([
    { mode: "cors" },
    { cache: "default" },
    { redirect: "follow" },
    { credentials: "same-origin" },
  ] as const)("rejects and reports a request sent with %o", async (other) => {
    reported.length = 0;
    globalThis.addEventListener("error", listen);
    try {
      const served = serveTransportCase(withAnswer(raw));
      await expect(served.fetch(`${ORIGIN}/api/notes/n1`, { ...INIT, ...other })).rejects.toThrow();
      expect(reported).toHaveLength(1);
    } finally {
      globalThis.removeEventListener("error", listen);
    }
  });
});
