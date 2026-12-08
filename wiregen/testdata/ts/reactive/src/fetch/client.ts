import { decodeEnvelope, MAX_ENVELOPE_BYTES, type ErrorEnvelope } from "@cplieger/httpwire";

import { KEY } from "./key.js";
import {
  callHook,
  fromApi,
  isStoppedRedirect,
  readChunks,
  releaseQuietly,
  sfString,
  WIRE_VERSION,
} from "./request.js";
import { API_TIMEOUT_MS, requestSignal, type AbortSource } from "./timeout.js";

/** What a declared success status's body is. A `types` entry carries no parameters. */
export type AnswerShape =
  | { readonly body: "none" }
  | { readonly body: "json" }
  | { readonly body: "bytes"; readonly types: readonly string[] };

/**
 * One request of a generated client: what its row declares and what this call sends. `S` is the
 * row's declared 2xx statuses and `M` its method (GET, HEAD, POST, PUT, PATCH or DELETE), as literals.
 */
export interface EndpointSpec<S extends number = number, M extends string = string> {
  readonly method: M;
  /** The `WIRE_VERSION` of the API document the spec was generated from: 16 lowercase hex digits. */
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
  /** The codes of `noEffect` answered before any key state was read. */
  readonly preLookup: readonly string[];
  /** A Keyed row's replay window; such a call needs `opts.key`. */
  readonly replay?: { readonly windowMs: number };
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

/**
 * Every outcome of {@link clientRequest}. `S` is the spec's declared 2xx statuses. On a write,
 * `sent: true` without an answer, `unexpected`, `decode`, `truncated` and `refused` leave the outcome
 * unknown.
 */
export type ClientResult<T, E extends string, S extends number = number> =
  | { readonly ok: true; readonly status: S; readonly data: T; readonly headers: Headers }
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
      /** The envelope's `upstream`: what another service said. Untrusted text. */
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
      /** An answer not from this API, or a write's answer under another wire version. */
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
  /** A Keyed call's idempotency key, required exactly when the spec has `replay`. */
  readonly key?: string;
  /** The account hint of the answer that filled the view this call acts on, unquoted as `accountHintOf` reads it, `""` signed out, sent as `Account-Expect`. */
  readonly expect?: string;
}

/** The realm's one transport configuration. */
export interface ClientConfig {
  /** Called once per spec version and other well-formed `Wire-Version` an answer carries. */
  readonly onWireChanged?: (specWire: string, answerWire: string) => void;
  /** Called with a refusal's code when `authLostCodes` lists it. */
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
}

/** Header names a spec's `headers` may not carry: the transport sets or owns each. */
const TRANSPORT_HEADERS = new Set([
  "accept",
  "content-type",
  "if-none-match",
  "idempotency-key",
  "wire-version",
  "account-expect",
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
  /** The spec's wire version, sent on a write and required of every answer. */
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
}

type Fields<K extends string> = Partial<Readonly<Record<K, unknown>>>;

/** A null-prototype copy of `v`'s own enumerable properties, each read once; `undefined` for a non-object. */
function ownCopy(v: unknown): Fields<string> | undefined {
  return typeof v === "object" && v !== null
    ? Object.assign(Object.create(null) as Record<string, unknown>, v)
    : undefined;
}

function isStrings(v: unknown): v is readonly string[] {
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

/**
 * @internal Rule 1: build the request `spec` and `opts` describe, or answer `undefined` when it
 * cannot be built or breaks a rule of the contract, so nothing is sent. Reads the spec and the
 * options once, own properties only.
 */
export function prepare(
  spec: EndpointSpec | ConditionalSpec,
  opts: ClientOpts | undefined,
): Prepared | undefined {
  const s: Fields<keyof ConditionalSpec> | undefined = ownCopy(spec);
  const o: Fields<keyof ClientOpts> | undefined = opts === undefined ? {} : ownCopy(opts);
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
  const replay: Fields<"windowMs"> | undefined =
    s.replay === undefined ? undefined : ownCopy(s.replay);
  const rowHeaders = s.headers === undefined ? {} : ownCopy(s.headers);
  const { signal, timeoutMs, key, expect } = o;
  if (
    typeof method !== "string" ||
    !METHODS.has(method) ||
    typeof wire !== "string" ||
    !WIRE_VERSION.test(wire) ||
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
    (expect !== undefined && typeof expect !== "string")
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
    (body !== undefined && !write)
  ) {
    return undefined;
  }
  if (replay === undefined) {
    if (key !== undefined) {
      return undefined;
    }
  } else if (
    typeof replay.windowMs !== "number" ||
    !Number.isSafeInteger(replay.windowMs) ||
    replay.windowMs <= 0 ||
    !write ||
    setsAccount === true ||
    ifNoneMatch !== undefined ||
    body?.kind === "bytes" ||
    [...shapes.values()].some((shape) => shape.body === "bytes") ||
    typeof key !== "string" ||
    !KEY.test(key)
  ) {
    return undefined;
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
    if (typeof key === "string") {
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
  const init: RequestInit = Object.assign(Object.create(null) as RequestInit, {
    method,
    headers,
    body: payload,
    mode: "same-origin",
    cache: "no-store",
    redirect: "manual",
    credentials: "same-origin",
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
  };
}

const INVALID = Object.freeze({ ok: false, failure: "invalid", status: 0 } as const);

/**
 * Send one request a generated client built, and answer how it went; never throws. An `undefined`
 * spec, a generated builder's answer to arguments it cannot send, is `invalid` and sends nothing.
 * A spec that is or may be a {@link ConditionalSpec} answers {@link NotModified} too.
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
    return noAnswer("cancelled", false);
  }
  // AbortSignal.timeout(0) fires on a later task, after fetch was called.
  if (p.timeoutMs === 0) {
    return noAnswer("timeout", false);
  }
  const { signal, winner } = requestSignal(p.signal, p.timeoutMs);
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
  if (!fromApi(headers, p.write, wire, announced, onWireChanged)) {
    if (
      p.write &&
      status === 409 &&
      WIRE_VERSION.test(headers.get("Wire-Version") ?? "") &&
      mediaType(headers) === "application/json"
    ) {
      return wireMismatch(answer, status, headers, winner);
    }
    release();
    return unexpected(status, headers);
  }
  const decodeFailed = { ok: false, failure: "decode", status, headers } as const;
  if (status === 304) {
    release();
    return p.conditional ? { ok: true, status: 304, notModified: true, headers } : decodeFailed;
  }
  const readFailed = (): ClientResult<never, never> =>
    abortedRead(winner) ?? truncated(status, headers);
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
    return refusal(cfg, p, status, headers, bytes);
  }
  const shape = p.answers.get(status);
  if (
    shape === undefined ||
    (shape.body === "json" && type !== "application/json") ||
    (shape.body === "bytes" && !shape.types.some((t) => t.toLowerCase() === type))
  ) {
    release();
    return decodeFailed;
  }
  let body: Blob | ArrayBuffer;
  try {
    body = shape.body === "bytes" ? await answer.blob() : await answer.arrayBuffer();
  } catch {
    return readFailed();
  }
  try {
    let data: T;
    if (body instanceof Blob) {
      data = decode(body, status);
    } else if (shape.body === "none") {
      if (body.byteLength !== 0) {
        return decodeFailed;
      }
      // A none answer's data is undefined; the caller's T admits it.
      data = undefined as T;
    } else {
      data = decode(parseJson(body), status);
    }
    return { ok: true, status, data, headers };
  } catch {
    return decodeFailed;
  }
}

/** An error body's bytes; past httpwire's {@link MAX_ENVELOPE_BYTES} the read fails as it arrives. */
async function readEnvelope(answer: Response): Promise<ArrayBuffer> {
  return new Blob(await readChunks(answer, MAX_ENVELOPE_BYTES)).arrayBuffer();
}

/** `cancelled` or `timeout` when an abort source ended a body read, else `undefined`. */
function abortedRead(
  winner: () => AbortSource | undefined,
): ClientResult<never, never> | undefined {
  const source = winner();
  return source === undefined
    ? undefined
    : noAnswer(source === "caller" ? "cancelled" : "timeout", true);
}

/** The error envelope `bytes` hold, or `undefined`. */
function envelopeOf(bytes: ArrayBuffer): ErrorEnvelope | undefined {
  try {
    return decodeEnvelope(bytes);
  } catch {
    return undefined;
  }
}

/**
 * A write's 409 under another well-formed `Wire-Version`: httpwire's `wire_mismatch`, refused before
 * anything ran (its catalog flags it NoEffect and PreLookup), is `http`; any other is `unexpected`.
 */
async function wireMismatch<E extends string>(
  answer: Response,
  status: number,
  headers: Headers,
  winner: () => AbortSource | undefined,
): Promise<ClientResult<never, E>> {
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
    ...retryAfter(headers, envelope.retry_after_ms),
    ...liftedOf(envelope),
  };
}

/**
 * Rules 7 and 8: a 4xx or 5xx JSON body `decodeEnvelope` accepts is `http` when the row lists its
 * code, `refused` otherwise; any other body is `unexpected`. `onAuthLost` hears only these codes.
 */
function refusal<E extends string>(
  cfg: Realm,
  p: Prepared,
  status: number,
  headers: Headers,
  bytes: ArrayBuffer,
): ClientResult<never, E> {
  const envelope = envelopeOf(bytes);
  if (envelope === undefined) {
    return unexpected(status, headers);
  }
  const { code } = envelope;
  if (cfg.authLostCodes.has(code)) {
    callHook("onAuthLost", cfg.onAuthLost, code);
  }
  const retry = retryAfter(headers, envelope.retry_after_ms);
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

function truncated(status: number, headers: Headers): ClientResult<never, never> {
  return { ok: false, failure: "truncated", status, headers, ...retryAfter(headers) };
}

function unexpected(status: number, headers: Headers): ClientResult<never, never> {
  return { ok: false, failure: "unexpected", status, headers, ...retryAfter(headers) };
}

/**
 * The envelope's `retry_after_ms`, else the Retry-After header's delay-seconds or HTTP-date in any
 * of RFC 9110 section 5.6.7's three forms (a past date is 0), else absent.
 */
function retryAfter(headers: Headers, envelopeMs?: number): { retryAfterMs?: number } {
  if (envelopeMs !== undefined) {
    return { retryAfterMs: envelopeMs };
  }
  const v = headers.get("Retry-After") ?? "";
  if (/^\d+$/.test(v)) {
    return { retryAfterMs: Math.min(Number(v) * 1000, Number.MAX_SAFE_INTEGER) };
  }
  const imf = imfFixdate(v);
  const at = Date.parse(imf);
  // toUTCString writes IMF-fixdate (ECMA-262 Date.prototype.toUTCString), so only a real date round-trips.
  return !Number.isNaN(at) && new Date(at).toUTCString() === imf
    ? { retryAfterMs: Math.max(0, at - Date.now()) }
    : {};
}

const RFC850_DATE =
  /^(Mon|Tues|Wednes|Thurs|Fri|Satur|Sun)day, (\d{2})-([A-Z][a-z]{2})-(\d{2}) (\d{2}:\d{2}:\d{2}) GMT$/;
const ASCTIME_DATE = /^([A-Z][a-z]{2}) ([A-Z][a-z]{2}) (\d{2}| \d) (\d{2}:\d{2}:\d{2}) (\d{4})$/;

/** `v` rewritten as IMF-fixdate when it is an RFC 850 or asctime date, else `v`. */
function imfFixdate(v: string): string {
  const rfc850 = RFC850_DATE.exec(v);
  if (rfc850 !== null) {
    const [, day = "", date = "", mon = "", yy = "", time = ""] = rfc850;
    // RFC 9110 section 5.6.7: a two-digit year over 50 years on is the latest past year with those digits.
    const now = new Date().getUTCFullYear();
    const year = now - (now % 100) + Number(yy);
    return `${day.slice(0, 3)}, ${date} ${mon} ${String(year > now + 50 ? year - 100 : year)} ${time} GMT`;
  }
  const asctime = ASCTIME_DATE.exec(v);
  if (asctime !== null) {
    const [, day = "", mon = "", date = "", time = "", year = ""] = asctime;
    return `${day}, ${date.trim().padStart(2, "0")} ${mon} ${year} ${time} GMT`;
  }
  return v;
}

/** The answer's media type, type and subtype lowercased, parameters dropped. */
function mediaType(headers: Headers): string {
  return (headers.get("Content-Type") ?? "").split(";")[0]?.trim().toLowerCase() ?? "";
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

function noAnswer(
  failure: "network" | "timeout" | "cancelled",
  sent: boolean,
): ClientResult<never, never> {
  return { ok: false, failure, status: 0, sent };
}
