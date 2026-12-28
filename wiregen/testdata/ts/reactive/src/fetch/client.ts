import type { ErrorEnvelope } from "@cplieger/httpwire";

import {
  ceremony,
  currentGeneration,
  fresh,
  sessionLost,
  signIn,
  _resetAccountForTest,
  type Generation,
} from "./account.js";
import { newIdempotencyKey } from "./key.js";
import {
  accountHintOf,
  callHook,
  envelopeOf,
  errMsg,
  fromApi,
  isStoppedRedirect,
  isWireVersion,
  KEEPALIVE_MAX_BYTES,
  mediaType,
  readEnvelope,
  releaseQuietly,
  sfString,
  WIRE_HEADERS,
} from "./request.js";
import { parseRetryAfter } from "./retry-after.js";
import { API_TIMEOUT_MS, requestSignal, type AbortSource } from "./timeout.js";

/** What a declared success status's body is. A `types` entry carries no parameters. */
export type AnswerShape =
  | { readonly body: "none" }
  | { readonly body: "json" }
  | { readonly body: "bytes"; readonly types: readonly string[] };

/** How the server knows a call it is sent again. By a key it keeps the answer of for `windowMs`,
 *  or by the `If-Match` the call carries: a `PUT` or `DELETE` whose tag it made old itself. Only
 *  one strong tag does that: `*` matches again after the call has run. */
export type Replay =
  | { readonly windowMs: number; readonly tag?: undefined; readonly gone?: undefined }
  | {
      readonly tag: true;
      /** On a `DELETE`, and only there: the code that says on a repeat that it is done, such as
       *  `job_missing`. */
      readonly gone?: string | undefined;
      readonly windowMs?: undefined;
    };

/**
 * One request of a generated client: what its row declares and what this call sends. `S` is the
 * row's declared 2xx statuses and `M` its method (GET, HEAD, POST, PUT, PATCH or DELETE), as literals.
 */
export interface EndpointSpec<S extends number = number, M extends string = string> {
  readonly method: M;
  /** The `WIRE_VERSION` of the API document the spec was generated from: such as `3.4`. */
  readonly wire: string;
  /** Prefix and row path, each argument percent-encoded, query folded in: a path on the page's origin, never a URL. */
  readonly path: string;
  /** The row's operationId. */
  readonly operation: string;
  /** The operation's method and path pattern, as `POST /api/jobs/{id}`. */
  readonly route: string;
  /** Row headers and If-Match, already formatted; never a header the transport sets. */
  readonly headers?: Readonly<Record<string, string>>;
  readonly body?:
    | { readonly kind: "json"; readonly value: unknown }
    | { readonly kind: "bytes"; readonly value: Blob; readonly type: string };
  /** Each declared success status, all 2xx, and its body. */
  readonly answers: Readonly<Record<S, AnswerShape>>;
  /** On a request whose answer can set or clear the session. Never with `replay`. */
  readonly setsAccount?: true;
  readonly ifNoneMatch?: undefined;
  /** The row's error union. */
  readonly codes: readonly string[];
  /** The codes of `codes` the server marks as having had no effect. */
  readonly noEffect: readonly string[];
  /** The codes of `codes` answered before any key state was read. */
  readonly preLookup: readonly string[];
  /** How the server knows the call when it is sent again. {@link clientRequest} sends such a write
   *  again by itself, and every other call once. */
  readonly replay?: Replay;
}

/** A conditional GET: `ifNoneMatch` is sent as If-None-Match, and a 304 answers {@link NotModified}. */
export type ConditionalSpec<S extends number = number> = Omit<
  EndpointSpec<S, "GET">,
  "ifNoneMatch"
> & {
  readonly ifNoneMatch?: string;
};

/** A 304 to a {@link ConditionalSpec} sent with its validator. */
export interface NotModified {
  readonly ok: true;
  readonly status: 304;
  readonly notModified: true;
  readonly headers: Headers;
}

/** Every outcome of {@link clientRequest}. `S` is the spec's declared 2xx statuses. */
export type ClientResult<T, E extends string, S extends number = number> =
  | { readonly ok: true; readonly status: S; readonly data: T; readonly headers: Headers }
  | ClientFailure<E>;

/** A call without a success, and whether it may have run all the same. */
export type ClientFailure<E extends string> = Refusal<E> & {
  /**
   * On a write, whether it may have run. `false` is certain: each sending was refused with a code
   * the server marks as having had no effect. On `true`, say that it is not known and read what is
   * there now. Always `false` on a read.
   */
  readonly mayHaveRun: boolean;
};

/** What one sending came back with, other than a success. */
type Refusal<E extends string> =
  | {
      readonly ok: false;
      readonly failure: "http";
      readonly status: number;
      readonly code: E;
      readonly noEffect: boolean;
      readonly preLookup: boolean;
      readonly envelope: ErrorEnvelope;
      readonly headers: Headers;
      readonly retryAfterMs?: number;
      /** The envelope's `upstream`: the other service that answered, and its status when the envelope names one. */
      readonly upstream?: ErrorEnvelope["upstream"];
      /** The envelope's `detail`, the code's typed detail. Untrusted. */
      readonly detail?: ErrorEnvelope["detail"];
    }
  | {
      readonly ok: false;
      /** An envelope whose code the row does not list: a newer server's refusal. */
      readonly failure: "refused";
      readonly status: number;
      readonly code: string;
      readonly envelope: ErrorEnvelope;
      readonly headers: Headers;
      readonly retryAfterMs?: number;
    }
  | {
      readonly ok: false;
      /** An answer not from this API, or a write's answer under a version that does not serve it. */
      readonly failure: "unexpected";
      readonly status: number;
      readonly headers: Headers;
      readonly retryAfterMs?: number;
    }
  | {
      readonly ok: false;
      readonly failure: "decode";
      readonly status: number;
      readonly headers?: Headers;
      /** What did not fit, or the message `decode` threw, for a log and never for a reader. The
       *  library's own words quote nothing of the body. */
      readonly reason: string;
    }
  | {
      readonly ok: false;
      /** The body read failed after the headers arrived. */
      readonly failure: "truncated";
      readonly status: number;
      readonly headers: Headers;
      readonly retryAfterMs?: number;
    }
  | {
      readonly ok: false;
      readonly failure: "network" | "timeout" | "cancelled";
      readonly status: 0;
      /** Whether `fetch` was called. */
      readonly sent: boolean;
    }
  | { readonly ok: false; readonly failure: "invalid"; readonly status: 0 };

/** One call's options. */
export interface ClientOpts {
  readonly signal?: AbortSignal;
  /** The transport's own timeout for this call, {@link API_TIMEOUT_MS} by default; 0 has already fired. */
  readonly timeoutMs?: number;
  /** Called before each pause after which the write is sent again, with what the last sending came
   *  back with: the moment for "No connection, trying again". */
  readonly onAgain?: (failure: ClientFailure<string>) => void;
  /** The account hint of the answer that filled the view this call acts on, unquoted as `accountHintOf` reads it, `""` signed out, sent as `Account-Expect`. */
  readonly expect?: string;
  /** Sent with `keepalive`, so the request outlives the page; a body over 64 KiB is `invalid`.
   *  The browser counts every keepalive body still in flight against the limit, and fails a
   *  request past it as `network` with `sent: true`. */
  readonly keepalive?: true;
  /** Sent as `Wire-Passive: ?1` on a GET or HEAD: the mark for a read the page starts on its own,
   *  such as a feed's re-read, which a server tracking activity does not count. On a write it is
   *  `invalid`. */
  readonly passive?: true;
}

/** The realm's one transport configuration. */
export interface ClientConfig {
  /** Called once per spec version and each `Wire-Version` of an answer that does not serve it. */
  readonly onWireChanged?: (specWire: string, answerWire: string) => void;
  /**
   * Called with a refusal's code when `authLostCodes` lists it, for a request begun since the last
   * account change; after `accountChanged()` when the session it lost was seen signed in.
   */
  readonly onAuthLost?: (code: string) => void;
  /** The codes that mean the session is gone (access's `AUTH_LOST_CODES`). */
  readonly authLostCodes?: readonly string[];
  /** Returns the `Response` it got, or its `clone()`: a built object loses an opaque redirect's type. */
  readonly fetchFn?: typeof fetch;
}

interface Realm {
  readonly onWireChanged: ((specWire: string, answerWire: string) => void) | undefined;
  readonly onAuthLost: ((code: string) => void) | undefined;
  readonly authLostCodes: ReadonlySet<string>;
  readonly fetchFn: typeof fetch | undefined;
  /** By spec version, every other version `onWireChanged` was called with. */
  readonly announced: Map<string, Set<string>>;
}

const unconfigured = (): Realm => ({
  onWireChanged: undefined,
  onAuthLost: undefined,
  authLostCodes: new Set(),
  fetchFn: undefined,
  announced: new Map(),
});

let realm = unconfigured();
let configured = false;

/**
 * Set the transport's hooks, at most once per realm; a second call throws. Without it the
 * transport calls no hook and uses the global `fetch`. Each setting is read once, as an own
 * property of `config`. Throws a `TypeError` on a malformed setting.
 */
export function configureClient(config: ClientConfig): void {
  if (configured) {
    throw new Error("configureClient: the client is already configured");
  }
  const own = Object.assign(Object.create(null) as Partial<ClientConfig>, config);
  const { authLostCodes = [] } = own;
  if (!Array.isArray(authLostCodes) || !authLostCodes.every((c) => typeof c === "string")) {
    throw new TypeError("configureClient: authLostCodes must be an array of strings");
  }
  for (const name of ["onWireChanged", "onAuthLost", "fetchFn"] as const) {
    if (own[name] !== undefined && typeof own[name] !== "function") {
      throw new TypeError(`configureClient: ${name} must be a function`);
    }
  }
  realm = {
    onWireChanged: own.onWireChanged,
    onAuthLost: own.onAuthLost,
    authLostCodes: new Set(authLostCodes),
    fetchFn: own.fetchFn,
    announced: new Map(),
  };
  configured = true;
}

/** @internal Test-only. */
export function _resetClientForTest(): void {
  realm = unconfigured();
  configured = false;
  _resetAccountForTest();
}

/** Header names a spec's `headers` may not carry: the transport sets or owns each. */
const TRANSPORT_HEADERS = new Set([
  "accept",
  "content-type",
  "if-none-match",
  "idempotency-key",
  ...WIRE_HEADERS,
  "authorization",
  "proxy-authorization",
  "cookie",
]);
const METHODS = new Set(["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"]);

/** @internal The request {@link clientRequest} sends, built before any send. */
export interface Prepared {
  readonly url: string;
  readonly init: RequestInit;
  /** Every method but GET and HEAD. */
  /** The spec's wire version, sent on a write, whose answer's has to serve it. */
  readonly wire: string;
  readonly write: boolean;
  readonly signal: AbortSignal | undefined;
  readonly timeoutMs: number;
  /** Sent with If-None-Match. */
  readonly conditional: boolean;
  readonly answers: ReadonlyMap<number, AnswerShape>;
  readonly codes: ReadonlySet<string>;
  readonly noEffect: ReadonlySet<string>;
  readonly preLookup: ReadonlySet<string>;
  readonly setsAccount: boolean;
  /** For how long after its first sending it is sent again; 0 is never. */
  readonly againMs: number;
  /** The code that means done on a repeat, and the status it is then answered with. */
  readonly gone: { readonly code: string; readonly status: number } | undefined;
  readonly onAgain: ClientOpts["onAgain"];
}

type Fields<K extends string> = Partial<Readonly<Record<K, unknown>>>;

/** A null-prototype copy of `v`'s own enumerable properties, each read once; `undefined` for a non-object. */
function ownCopy(v: unknown): Fields<string> | undefined {
  return typeof v === "object" && v !== null
    ? Object.assign(Object.create(null) as Record<string, unknown>, v)
    : undefined;
}

/** @internal Whether `v` is an array of strings. */
export function isStrings(v: unknown): v is readonly string[] {
  return Array.isArray(v) && v.every((s) => typeof s === "string");
}

function decodeSegment(segment: string): string | undefined {
  try {
    return decodeURIComponent(segment);
  } catch {
    return undefined;
  }
}

/**
 * Whether `method` and `pathname` match `route`, `METHOD /pattern` in Go's ServeMux path syntax:
 * `{name}` takes one non-empty segment, a final `{name...}` the rest, a final `{$}` only a
 * trailing slash; a literal segment compares with the path's segment, both percent-decoded.
 */
function routeMatches(route: string, method: string, pathname: string): boolean {
  const space = route.indexOf(" ");
  const routeMethod = route.slice(0, space);
  const pattern = route.slice(space + 1);
  if (space < 0 || !pattern.startsWith("/")) {
    return false;
  }
  if (routeMethod !== method && !(method === "HEAD" && routeMethod === "GET")) {
    return false;
  }
  const want = pattern.split("/");
  const got = pathname.split("/");
  for (const [i, w] of want.entries()) {
    const last = i === want.length - 1;
    if (last && /^\{\w+\.\.\.\}$/.test(w)) {
      return got.length >= want.length;
    }
    if (last && w === "{$}") {
      return got.length === want.length && got[i] === "";
    }
    const g = got[i];
    if (g === undefined) {
      return false;
    }
    const literal = decodeSegment(w);
    if (/^\{\w+\}$/.test(w) ? g === "" : literal === undefined || decodeSegment(g) !== literal) {
      return false;
    }
  }
  return got.length === want.length;
}

/** A copy of an answer shape, each field read once; `undefined` for an unknown shape. */
function shapeOf(v: unknown): AnswerShape | undefined {
  const s: Fields<"body" | "types"> | undefined = ownCopy(v);
  const types: unknown = Array.isArray(s?.types) ? [...(s.types as unknown[])] : undefined;
  if (s?.body === "none" || s?.body === "json") {
    return { body: s.body };
  }
  return s?.body === "bytes" && isStrings(types) ? { body: "bytes", types } : undefined;
}

/** One strong entity tag. */
const STRONG_TAG = /^"[\x21\x23-\x7e\x80-\xff]*"$/;

/**
 * @internal httpwire's client contract, rule 1, in wiregen's "Transport module" section: build
 * the request `spec` and `opts` describe, or answer `undefined` when it cannot be built or breaks
 * a rule of the contract, so nothing is sent. Reads the spec and the options once, own properties
 * only; a throwing getter throws here, and `clientRequest` catches it and sends nothing.
 * https://github.com/cplieger/go/blob/wiregen/v3.0.0-dev.33/wiregen/docs/http-client.md#rule-1
 */
export function prepare(
  spec: EndpointSpec | ConditionalSpec,
  opts: ClientOpts | undefined,
): Prepared | undefined {
  const s: Fields<keyof ConditionalSpec> | undefined = ownCopy(spec);
  const o: Fields<keyof ClientOpts> | undefined =
    opts === undefined ? (Object.create(null) as Fields<keyof ClientOpts>) : ownCopy(opts);
  if (s === undefined || o === undefined) {
    return undefined;
  }
  const {
    method,
    wire,
    path,
    operation,
    route,
    setsAccount,
    ifNoneMatch,
    codes,
    noEffect,
    preLookup,
  } = s;
  const answers = ownCopy(s.answers);
  const body: Fields<"kind" | "value" | "type"> | undefined =
    s.body === undefined ? undefined : ownCopy(s.body);
  const replay: Fields<"windowMs" | "tag" | "gone"> | undefined =
    s.replay === undefined ? undefined : ownCopy(s.replay);
  const rowHeaders = s.headers === undefined ? {} : ownCopy(s.headers);
  const { signal, timeoutMs, expect, keepalive, passive, onAgain } = o;
  if (
    typeof method !== "string" ||
    !METHODS.has(method) ||
    !isWireVersion(wire) ||
    typeof path !== "string" ||
    typeof operation !== "string" ||
    typeof route !== "string" ||
    answers === undefined ||
    rowHeaders === undefined ||
    (s.body !== undefined && body === undefined) ||
    (s.replay !== undefined && replay === undefined) ||
    !isStrings(codes) ||
    !isStrings(noEffect) ||
    !isStrings(preLookup) ||
    (setsAccount !== undefined && setsAccount !== true) ||
    (signal !== undefined && !(signal instanceof AbortSignal)) ||
    (timeoutMs !== undefined &&
      !(typeof timeoutMs === "number" && Number.isSafeInteger(timeoutMs) && timeoutMs >= 0)) ||
    (expect !== undefined && typeof expect !== "string") ||
    (keepalive !== undefined && keepalive !== true) ||
    (passive !== undefined && passive !== true) ||
    (onAgain !== undefined && typeof onAgain !== "function")
  ) {
    return undefined;
  }
  const write = method !== "GET" && method !== "HEAD";
  const shapes = new Map<number, AnswerShape>();
  for (const [status, v] of Object.entries(answers)) {
    const shape = shapeOf(v);
    if (!/^2\d\d$/.test(status) || shape === undefined) {
      return undefined;
    }
    shapes.set(Number(status), shape);
  }
  if (
    (ifNoneMatch !== undefined && (method !== "GET" || typeof ifNoneMatch !== "string")) ||
    (body !== undefined && !write) ||
    (passive === true && write)
  ) {
    return undefined;
  }
  let againMs = 0;
  let key: string | undefined;
  let done: Prepared["gone"];
  if (replay?.tag !== undefined) {
    const { tag, gone, windowMs } = replay;
    const tags = Object.entries(rowHeaders)
      .filter(([name]) => name.toLowerCase() === "if-match")
      .map(([, value]) => value);
    if (
      tag !== true ||
      windowMs !== undefined ||
      !(method === "PUT" || method === "DELETE") ||
      tags.length !== 1 ||
      typeof tags[0] !== "string" ||
      !STRONG_TAG.test(tags[0]) ||
      setsAccount === true ||
      body?.kind === "bytes" ||
      (method === "DELETE") !== (gone !== undefined)
    ) {
      return undefined;
    }
    if (gone !== undefined) {
      const status = [...shapes].find(([, shape]) => shape.body === "none")?.[0];
      if (typeof gone !== "string" || !codes.includes(gone) || status === undefined) {
        return undefined;
      }
      done = { code: gone, status };
    }
    againMs = TAG_AGAIN_MS;
  } else if (replay !== undefined) {
    if (
      replay.gone !== undefined ||
      typeof replay.windowMs !== "number" ||
      !Number.isSafeInteger(replay.windowMs) ||
      replay.windowMs <= 0 ||
      !write ||
      setsAccount === true ||
      ifNoneMatch !== undefined ||
      body?.kind === "bytes" ||
      [...shapes.values()].some((shape) => shape.body === "bytes")
    ) {
      return undefined;
    }
    // One call is one press: a key kept for a second one would outlive the time counted here.
    key = newIdempotencyKey();
    againMs = replay.windowMs / 2;
  }

  // A row path only: a scheme or an authority, `\` read as `/`, is a URL, and URL parsing
  // drops a tab or a newline, so `/\t/host` would be one too.
  if (!/^\/(?![/\\])[^\t\n\r]*$/.test(path)) {
    return undefined;
  }
  const page = (globalThis as { location?: Location }).location;
  let url: URL;
  try {
    url = new URL(path, page?.href);
  } catch {
    return undefined;
  }
  if (
    url.origin !== page?.origin ||
    url.username !== "" ||
    url.password !== "" ||
    !routeMatches(route, method, url.pathname)
  ) {
    return undefined;
  }

  let payload: BodyInit | null = null;
  const headers = new Headers();
  const names = new Set<string>();
  try {
    for (const [name, value] of Object.entries(rowHeaders)) {
      const lower = name.toLowerCase();
      if (typeof value !== "string" || names.has(lower) || TRANSPORT_HEADERS.has(lower)) {
        return undefined;
      }
      names.add(lower);
      headers.append(name, value);
    }
    if (body?.kind === "json") {
      const text: unknown = JSON.stringify(body.value);
      if (typeof text !== "string") {
        return undefined;
      }
      payload = text;
      headers.set("Content-Type", "application/json");
    } else if (body?.kind === "bytes") {
      if (!(body.value instanceof Blob) || typeof body.type !== "string" || body.type === "") {
        return undefined;
      }
      payload = body.value;
      headers.set("Content-Type", body.type);
    } else if (body !== undefined) {
      return undefined;
    }
    // The declared media types, then the error envelope's, so a proxy can tell what the page reads.
    const accept = new Set<string>();
    for (const shape of shapes.values()) {
      if (shape.body === "bytes") {
        shape.types.forEach((t) => accept.add(t));
      }
    }
    accept.add("application/json");
    headers.set("Accept", [...accept].join(", "));
    if (write) {
      headers.set("Wire-Version", wire);
    }
    if (passive === true) {
      headers.set("Wire-Passive", "?1");
    }
    if (key !== undefined) {
      headers.set("Idempotency-Key", `"${key}"`);
    }
    if (ifNoneMatch !== undefined) {
      headers.set("If-None-Match", ifNoneMatch);
    }
    if (expect !== undefined) {
      const value = sfString(expect);
      if (value === undefined) {
        return undefined;
      }
      headers.set("Account-Expect", value);
    }
  } catch {
    // JSON.stringify threw (a cycle, a BigInt, a throwing toJSON) or Headers refused a name or value.
    return undefined;
  }
  if (keepalive === true && byteLength(payload) > KEEPALIVE_MAX_BYTES) {
    return undefined;
  }
  const init: RequestInit = Object.assign(Object.create(null) as RequestInit, {
    method,
    headers,
    body: payload,
    mode: "same-origin",
    cache: "no-store",
    redirect: "manual",
    credentials: "same-origin",
    ...(keepalive === true && { keepalive }),
  } satisfies RequestInit);
  return {
    url: url.href,
    init,
    wire,
    write,
    signal: signal instanceof AbortSignal ? signal : undefined,
    timeoutMs: typeof timeoutMs === "number" ? timeoutMs : API_TIMEOUT_MS,
    conditional: ifNoneMatch !== undefined,
    answers: shapes,
    codes: new Set(codes),
    noEffect: new Set(noEffect),
    preLookup: new Set(preLookup),
    setsAccount: setsAccount === true,
    againMs,
    gone: done,
    onAgain: onAgain as ClientOpts["onAgain"],
  };
}

/** The bytes `payload` sends: a JSON text as UTF-8, a Blob's size. */
function byteLength(payload: BodyInit | null): number {
  if (typeof payload === "string") {
    return new TextEncoder().encode(payload).byteLength;
  }
  return payload instanceof Blob ? payload.size : 0;
}

const INVALID = Object.freeze({
  ok: false,
  failure: "invalid",
  status: 0,
  mayHaveRun: false,
} as const);

/**
 * Send one request a generated client built, and answer how it went; never throws. An `undefined`
 * spec, a generated builder's answer to arguments it cannot send, is `invalid` and sends nothing.
 * A write with `replay` whose answer does not come is sent again, the same request each time, until
 * an answer ends it, its time is over, `signal` aborts or the account changes; the answer is then one,
 * as for a call sent once. A spec that is or may be a {@link ConditionalSpec} answers
 * {@link NotModified} too. An answer begun before an `accountChanged()` in any tab is `cancelled`,
 * unseen by `decode`, except a write's refusal, which keeps only its status, code and flags. An
 * `authLostCodes` refusal calls `onAuthLost`, after `accountChanged()` when the lost session was
 * seen signed in.
 */
export function clientRequest<T, E extends string, S extends number = number>(
  spec: EndpointSpec<S> | undefined,
  decode: (value: unknown, status: number) => T,
  opts?: ClientOpts,
): Promise<ClientResult<T, E, S>>;
export function clientRequest<T, E extends string, S extends number = number>(
  spec: EndpointSpec<S> | ConditionalSpec<S> | undefined,
  decode: (value: unknown, status: number) => T,
  opts?: ClientOpts,
): Promise<ClientResult<T, E, S> | NotModified>;
export async function clientRequest<T, E extends string>(
  spec: EndpointSpec | ConditionalSpec | undefined,
  decode: (value: unknown, status: number) => T,
  opts?: ClientOpts,
): Promise<ClientResult<T, E> | NotModified> {
  const cfg = realm;
  const generation = currentGeneration();
  let p: Prepared | undefined;
  try {
    p = spec === undefined ? undefined : prepare(spec, opts);
  } catch {
    // A throwing getter on the spec or the options: nothing was sent.
  }
  if (p === undefined) {
    return INVALID;
  }
  if (p.signal?.aborted === true) {
    return { ...noAnswer("cancelled", false), mayHaveRun: false };
  }
  // AbortSignal.timeout(0) fires on a later task, after fetch was called.
  if (p.timeoutMs === 0) {
    return { ...noAnswer("timeout", false), mayHaveRun: false };
  }
  const { result, mayHaveRun } = await sendings<T, E>(cfg, p, decode, generation);
  if (!fresh(generation)) {
    const kept = p.write ? settlement(result) : CANCELLED;
    // Of a success nobody is told, since it was for the account before.
    return { ...kept, mayHaveRun: mayHaveRun || (p.write && result.ok) };
  }
  if (p.setsAccount && result.ok) {
    ceremony(generation, accountHintOf(result.headers) ?? "");
  }
  if (
    !result.ok &&
    (result.failure === "http" || result.failure === "refused") &&
    cfg.authLostCodes.has(result.code)
  ) {
    sessionLost(generation);
    callHook("onAuthLost", cfg.onAuthLost, result.code);
  }
  return result.ok ? result : { ...result, mayHaveRun };
}

/** One sending's answer. */
type Answer<T, E extends string> =
  | { readonly ok: true; readonly status: number; readonly data: T; readonly headers: Headers }
  | NotModified
  | Refusal<E>;

/** httpwire's time for a write under a tag, and its first pause; each pause doubles. */
const TAG_AGAIN_MS = 120_000;
const PAUSE_MS = 1000;

/** What came back says that the server cannot tell yet, or cannot take the write now. */
const AGAIN_CODES: ReadonlySet<string> = new Set([
  "outcome_unknown",
  "idempotency_in_flight",
  "store_unavailable",
]);

/** Whether a write that came back with `r` is sent again: no answer, or one about this moment. */
function asksAgain(r: Refusal<string>): boolean {
  switch (r.failure) {
    case "network":
    case "timeout":
    case "truncated":
      return true;
    case "unexpected":
      return r.status === 502 || r.status === 503 || r.status === 504;
    case "http":
      return (
        AGAIN_CODES.has(r.code) ||
        ((r.status === 429 || r.status === 503) && r.noEffect && r.preLookup)
      );
    default:
      return false;
  }
}

/** Whether `r` proves that its sending ran nothing. One in flight speaks of the sending before it. */
function didNothing(r: Refusal<string>): boolean {
  return r.failure === "http" && r.noEffect && r.code !== "idempotency_in_flight";
}

/**
 * Send `p`, and send it again while the rules of httpwire's "Sending a write again" say so. Answers
 * the last result, and whether any sending of a write that failed may have run.
 * https://github.com/cplieger/go/blob/dev/httpwire/docs/concepts/resend.md
 */
async function sendings<T, E extends string>(
  cfg: Realm,
  p: Prepared,
  decode: (value: unknown, status: number) => T,
  generation: Generation,
): Promise<{ readonly result: Answer<T, E>; readonly mayHaveRun: boolean }> {
  const wall = Date.now();
  const mono = performance.now();
  // A clock can be set back, and one can stand still while the computer sleeps.
  const left = () => p.againMs - Math.max(Date.now() - wall, performance.now() - mono);
  let mayHaveRun = false;
  for (let pause = PAUSE_MS; ; pause *= 2) {
    // A write is never aborted by an account change, which could not unsend it: its answer is refused.
    const { signal, winner } = requestSignal(
      p.signal,
      p.timeoutMs,
      p.write ? undefined : generation.signal,
    );
    const result = await exchange<T, E>(cfg, p, decode, signal, winner, generation);
    if (result.ok) {
      return { result, mayHaveRun };
    }
    if (pause > PAUSE_MS && result.failure === "http" && result.code === p.gone?.code) {
      const { status } = p.gone;
      // As for a none answer, the caller's T admits undefined.
      return {
        result: { ok: true, status, data: undefined as T, headers: result.headers },
        mayHaveRun,
      };
    }
    mayHaveRun ||= p.write && !didNothing(result);
    const wait = Math.max(pause, ("retryAfterMs" in result && result.retryAfterMs) || 0);
    if (!asksAgain(result) || wait >= left()) {
      return { result, mayHaveRun };
    }
    // An answer can come although the page has ended the call, or another
    // account has come.
    if (p.signal?.aborted !== true && fresh(generation)) {
      callHook("onAgain", p.onAgain, { ...result, mayHaveRun });
      await paused(wait, [p.signal, generation.signal]);
    }
    if (p.signal?.aborted === true) {
      return { result: noAnswer("cancelled", true), mayHaveRun };
    }
    if (!fresh(generation) || left() <= 0) {
      return { result, mayHaveRun };
    }
  }
}

/** Resolves after `ms`, or as soon as one of `ends` aborts. */
function paused(ms: number, ends: readonly (AbortSignal | undefined)[]): Promise<void> {
  return new Promise((resolve) => {
    const over = new AbortController();
    const end = () => {
      clearTimeout(timer);
      over.abort();
      resolve();
    };
    const timer = setTimeout(end, ms);
    for (const s of ends) {
      if (s?.aborted === true) {
        end();
      }
      s?.addEventListener("abort", end, { signal: over.signal });
    }
  });
}

const CANCELLED = Object.freeze({
  ok: false,
  failure: "cancelled",
  status: 0,
  sent: true,
} as const);

/**
 * A write's answer across an account change: a refusal keeps what settles a keyed write (its
 * status, code and flags) and none of the envelope's text, detail, upstream or headers; anything else is
 * `cancelled`, so a success counts as sent.
 */
function settlement<E extends string>(r: Answer<unknown, E>): Refusal<E> {
  if (r.ok || (r.failure !== "http" && r.failure !== "refused")) {
    return CANCELLED;
  }
  const kept = {
    ok: false,
    status: r.status,
    envelope: { code: r.code, message: "", remediation: "", request_id: "" },
    headers: new Headers(),
  } as const;
  return r.failure === "http"
    ? { ...kept, failure: "http", code: r.code, noEffect: r.noEffect, preLookup: r.preLookup }
    : { ...kept, failure: "refused", code: r.code };
}

/** The answer to a request `fetch` was called for, read and decoded. */
async function exchange<T, E extends string>(
  cfg: Realm,
  p: Prepared,
  decode: (value: unknown, status: number) => T,
  signal: AbortSignal,
  winner: () => AbortSource | undefined,
  generation: Generation,
): Promise<Answer<T, E>> {
  let res: unknown;
  try {
    res = await (cfg.fetchFn ?? fetch)(p.url, Object.assign(p.init, { signal }));
  } catch {
    const source = winner();
    return noAnswer(source === "caller" ? "cancelled" : (source ?? "network"), true);
  }
  if (!(res instanceof Response)) {
    return unexpected(0, new Headers());
  }
  const answer = res;
  const release = () => {
    releaseQuietly(() => answer.body?.cancel());
  };
  if (isStoppedRedirect(answer)) {
    release();
    return unexpected(0, answer.headers);
  }
  const { status, headers } = answer;
  // A write's refusal is still read, for what settles it.
  const stale = !fresh(generation);
  if (stale && (!p.write || status < 400)) {
    release();
    return CANCELLED;
  }
  const { wire } = p;
  let announced = cfg.announced.get(wire);
  if (announced === undefined) {
    announced = new Set();
    cfg.announced.set(wire, announced);
  }
  const hook = cfg.onWireChanged;
  const onWireChanged =
    hook &&
    ((answerWire: string) => {
      hook(wire, answerWire);
    });
  // A stale answer announces nothing, so the next current one with its version still does.
  if (
    !fromApi(
      headers,
      p.write,
      wire,
      stale ? new Set() : announced,
      stale ? undefined : onWireChanged,
    )
  ) {
    if (
      p.write &&
      status === 409 &&
      isWireVersion(headers.get("Wire-Version")) &&
      mediaType(headers) === "application/json"
    ) {
      return wireMismatch(answer, status, headers, winner);
    }
    release();
    return unexpected(status, headers);
  }
  const hint = accountHintOf(headers);
  if (
    !stale &&
    !p.setsAccount &&
    ((hint !== undefined && hint !== "") ||
      (status < 400 && [...p.codes].some((c) => cfg.authLostCodes.has(c))))
  ) {
    // A session names its account; a key names none, but a row that can refuse it admitted it.
    signIn(generation);
  }
  const decodeFailed = (reason: string) =>
    ({ ok: false, failure: "decode", status, headers, reason }) as const;
  const undeclared = `status ${status} is not declared`;
  if (status === 304) {
    release();
    return p.conditional
      ? { ok: true, status: 304, notModified: true, headers }
      : decodeFailed(undeclared);
  }
  const readFailed = (): Refusal<never> => abortedRead(winner) ?? truncated(status, headers);
  const type = mediaType(headers);
  if (status >= 400) {
    if (type !== "application/json") {
      release();
      return unexpected(status, headers);
    }
    let bytes: ArrayBuffer;
    try {
      bytes = await readEnvelope(answer);
    } catch {
      return readFailed();
    }
    return refusal(p, status, headers, bytes);
  }
  const shape = p.answers.get(status);
  if (shape === undefined) {
    release();
    return decodeFailed(undeclared);
  }
  const types = shape.body === "bytes" ? shape.types : ["application/json"];
  if (shape.body !== "none" && !types.some((t) => t.toLowerCase() === type)) {
    release();
    return decodeFailed(`answered ${type || "no media type"}, not ${types.join(" or ")}`);
  }
  let body: Blob | ArrayBuffer;
  try {
    body = shape.body === "bytes" ? await answer.blob() : await answer.arrayBuffer();
  } catch {
    return readFailed();
  }
  // The decoder is the app's: no body of an earlier account reaches it.
  if (!fresh(generation)) {
    return CANCELLED;
  }
  try {
    let data: T;
    if (body instanceof Blob) {
      data = decode(body, status);
    } else if (shape.body === "none") {
      if (body.byteLength !== 0) {
        return decodeFailed("a body, where none is declared");
      }
      // A none answer's data is undefined; the caller's T admits it.
      data = undefined as T;
    } else {
      let value: unknown;
      try {
        value = parseJson(body);
      } catch {
        // An engine's own words quote the body, which a log must not hold.
        return decodeFailed("not JSON, a member named twice, or a number JavaScript cannot hold");
      }
      data = decode(value, status);
    }
    return { ok: true, status, data, headers };
  } catch (e) {
    return decodeFailed(errMsg(e));
  }
}

/** `cancelled` or `timeout` when an abort source ended a body read, else `undefined`. */
function abortedRead(winner: () => AbortSource | undefined): Refusal<never> | undefined {
  const source = winner();
  return source === undefined
    ? undefined
    : noAnswer(source === "caller" ? "cancelled" : "timeout", true);
}

/**
 * A write's 409 under a `Wire-Version` that does not serve it: httpwire's `wire_mismatch`, refused before
 * anything ran (its catalog flags it NoEffect and PreLookup), is `http`; any other is `unexpected`.
 */
async function wireMismatch<E extends string>(
  answer: Response,
  status: number,
  headers: Headers,
  winner: () => AbortSource | undefined,
): Promise<Refusal<E>> {
  // Read once; the body is consumed either way, so it is never cancelled after.
  let bytes: ArrayBuffer;
  try {
    bytes = await readEnvelope(answer);
  } catch {
    return abortedRead(winner) ?? truncated(status, headers);
  }
  const envelope = envelopeOf(bytes);
  if (envelope?.code !== "wire_mismatch") {
    return unexpected(status, headers);
  }
  return {
    ok: false,
    failure: "http",
    status,
    // httpwire can answer wire_mismatch on every write row, so the generated union holds it.
    code: envelope.code as E,
    noEffect: true,
    preLookup: true,
    envelope,
    headers,
    ...retryOf(headers, envelope.retry_after_ms),
    ...liftedOf(envelope),
  };
}

/**
 * httpwire's client contract, rules 7 and 8, in wiregen's "Transport module" section: a 4xx or
 * 5xx JSON body `decodeEnvelope` accepts is `http` when the row lists its code, `refused`
 * otherwise; any other body is `unexpected`.
 * https://github.com/cplieger/go/blob/wiregen/v3.0.0-dev.33/wiregen/docs/http-client.md#rule-7
 * https://github.com/cplieger/go/blob/wiregen/v3.0.0-dev.33/wiregen/docs/http-client.md#rule-8
 */
function refusal<E extends string>(
  p: Prepared,
  status: number,
  headers: Headers,
  bytes: ArrayBuffer,
): Refusal<E> {
  const envelope = envelopeOf(bytes);
  if (envelope === undefined) {
    return unexpected(status, headers);
  }
  const { code } = envelope;
  const retry = retryOf(headers, envelope.retry_after_ms);
  if (!p.codes.has(code)) {
    return { ok: false, failure: "refused", status, code, envelope, headers, ...retry };
  }
  return {
    ok: false,
    failure: "http",
    status,
    // The row's union lists the code, and E is that union.
    code: code as E,
    noEffect: p.noEffect.has(code),
    preLookup: p.preLookup.has(code),
    envelope,
    headers,
    ...retry,
    ...liftedOf(envelope),
  };
}

/** The envelope's `upstream` and `detail`, as an `http` result carries them. */
function liftedOf(envelope: ErrorEnvelope): Pick<ErrorEnvelope, "upstream" | "detail"> {
  const { upstream, detail } = envelope;
  return { ...(upstream !== undefined && { upstream }), ...(detail !== undefined && { detail }) };
}

function truncated(status: number, headers: Headers): Refusal<never> {
  return { ok: false, failure: "truncated", status, headers, ...retryOf(headers) };
}

function unexpected(status: number, headers: Headers): Refusal<never> {
  return { ok: false, failure: "unexpected", status, headers, ...retryOf(headers) };
}

/** @internal The envelope's `retry_after_ms`, else the Retry-After header's {@link parseRetryAfter}, else absent. */
export function retryOf(headers: Headers, envelopeMs?: number): { retryAfterMs?: number } {
  const retryAfterMs = envelopeMs ?? parseRetryAfter(headers.get("Retry-After"));
  return retryAfterMs === undefined ? {} : { retryAfterMs };
}

const STRING_TOKEN = /"(?:[^"\\]|\\.)*"/y;
const NUMBER_TOKEN = /-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/y;
const utf8 = new TextDecoder("utf-8", { fatal: true });

/**
 * Parse a JSON body, throwing on bytes that are not UTF-8, text that is not JSON, an object naming
 * a member twice (as Go's DecodeEnvelope refuses), or a number token {@link keepsNumber} refuses.
 */
function parseJson(bytes: ArrayBuffer): unknown {
  const text = utf8.decode(bytes);
  const value: unknown = JSON.parse(text);
  // JSON.parse keeps the last of two same-named members, so the text is scanned for them.
  const members: (Set<string> | undefined)[] = [];
  let atName = false;
  for (let i = 0; i < text.length;) {
    const c = text[i];
    const token =
      c === '"' ? STRING_TOKEN : c === "-" || /\d/.test(c ?? "") ? NUMBER_TOKEN : undefined;
    if (token !== undefined) {
      token.lastIndex = i;
      const t = token.exec(text)?.[0] ?? "";
      i += t.length;
      const names = members.at(-1);
      if (token === NUMBER_TOKEN && !keepsNumber(t)) {
        throw new SyntaxError(`number ${t} is not kept exactly`);
      }
      if (token === STRING_TOKEN && atName && names !== undefined) {
        const name = JSON.parse(t) as string;
        if (names.has(name)) {
          throw new SyntaxError(`member ${t} named twice`);
        }
        names.add(name);
        atName = false;
      }
      continue;
    }
    if (c === "{" || c === "[") {
      members.push(c === "{" ? new Set() : undefined);
    } else if (c === "}" || c === "]") {
      members.pop();
    }
    if (c === "{" || c === "," || c === "[" || c === "}" || c === "]") {
      atName = (c === "{" || c === ",") && members.at(-1) !== undefined;
    }
    i++;
  }
  return value;
}

/**
 * Whether a JSON number token survives as a number: a fraction passes, an integer value only when
 * it is a safe integer and the token's exact decimal value, so `1.00000000000000001` and
 * `9007199254740993` are refused.
 */
function keepsNumber(token: string): boolean {
  const v = Number(token);
  if (!Number.isInteger(v)) {
    return Number.isFinite(v);
  }
  if (!Number.isSafeInteger(v)) {
    return false;
  }
  const [, int = "", frac = "", exp = "0"] =
    /^-?(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(token) ?? [];
  const digits = (int + frac).replace(/0+$/, "");
  if (/^0*$/.test(digits)) {
    return true;
  }
  const e = Number(exp) - frac.length + (int + frac).length - digits.length;
  return e >= 0 && BigInt(digits) * 10n ** BigInt(e) === BigInt(Math.abs(v));
}

function noAnswer(failure: "network" | "timeout" | "cancelled", sent: boolean): Refusal<never> {
  return { ok: false, failure, status: 0, sent };
}
