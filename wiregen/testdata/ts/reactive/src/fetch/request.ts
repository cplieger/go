import {
  apiVersionServes,
  decodeEnvelope,
  MAX_ENVELOPE_BYTES,
  parseApiVersion,
  type ErrorEnvelope,
} from "@cplieger/httpwire";

import type { FetchConfig } from "./types.js";
import { API_TIMEOUT_MS, requestSignal, type AbortSource } from "./timeout.js";
import type {
  AnyRequestOptions,
  ApiErr,
  ApiResult,
  Decoder,
  FailedRequest,
  HttpMethod,
  RedirectMode,
} from "./types.js";

/** The single implementation behind every `RequestRawFn` overload. */
export type RequestRawCore = <T>(
  method: HttpMethod,
  path: string,
  opts?: AnyRequestOptions<T>,
) => Promise<ApiResult<T>>;

/** The single implementation behind every `RequestFn` overload. */
export type RequestCore = <T>(
  method: HttpMethod,
  path: string,
  opts?: AnyRequestOptions<T>,
) => Promise<T | null>;

const JSON_CT = "application/json";

/** The browsers' keepalive budget, the Fetch standard's 64 KiB: a larger body is `invalid` under
 *  `keepalive`.
 *  @internal */
export const KEEPALIVE_MAX_BYTES = 65_536;

/** The Fetch standard's redirect statuses. */
const REDIRECT_STATUSES = new Set([301, 302, 303, 307, 308]);

/** @internal Whether `text` is an API's version, such as `3.4`. Two `Wire-Version` fields reach
 *  script joined as `a, b`, which is none. */
export const isWireVersion = (text: unknown): text is string =>
  typeof text === "string" && parseApiVersion(text) !== undefined;

/** @internal Whether an API of version `server` serves a client built for `built`. */
function serves(server: string, built: string): boolean {
  const [now, then] = [parseApiVersion(server), parseApiVersion(built)];
  return now !== undefined && then !== undefined && apiVersionServes(now, then);
}

/** @internal The headers only the library sets: a request whose own headers carry one is
 *  `invalid`. */
export const WIRE_HEADERS: readonly string[] = ["wire-version", "wire-passive", "account-expect"];

function refuseWireHeaders(headers: Headers, from: string): void {
  for (const name of WIRE_HEADERS) {
    if (headers.has(name)) {
      throw new TypeError(`${from} may not set ${name}: the library sets it`);
    }
  }
}

/** @internal A copy of the `Headers` a `prepareHeaders` hook gave, or of `headers` when it gave
 *  none or `null`. Only a result with a callable `then` is copied when it settles; any other,
 *  another frame's `Headers` included, is copied before this returns, so an object the hook
 *  hands every request cannot change this one later. */
export function settledHeaders(
  result: Headers | undefined | PromiseLike<Headers | undefined>,
  headers: Headers,
): Headers | Promise<Headers> {
  const copy = (h: HeadersInit | null | undefined): Headers => new Headers(h ?? headers);
  return typeof (result as Partial<PromiseLike<unknown>> | null | undefined)?.then === "function"
    ? Promise.resolve(result).then(copy)
    : copy(result as HeadersInit | undefined);
}

/** @internal `s` as an RFC 9651 String, or `undefined` when it holds a character outside printable ASCII. */
export function sfString(s: string): string | undefined {
  return /^[\x20-\x7e]*$/.test(s) ? `"${s.replace(/[\\"]/g, "\\$&")}"` : undefined;
}

/**
 * The account an answer's `Account-Hint` names, unquoted, the form `expect` takes; `""` signed
 * out, `undefined` when the header is absent or is not one RFC 9651 String.
 */
export function accountHintOf(headers: Headers): string | undefined {
  const quoted = /^"((?:[\x20\x21\x23-\x5b\x5d-\x7e]|\\[\\"])*)"$/.exec(
    headers.get("Account-Hint") ?? "",
  );
  return quoted?.[1]?.replace(/\\([\\"])/g, "$1");
}

/**
 * @internal Whether an answer is this API's: one well-formed `Wire-Version`, on a write one that
 * serves `wireVersion`. Each version that does not goes to `onWireChanged` once.
 */
export function fromApi(
  headers: Headers,
  write: boolean,
  wireVersion: string,
  announced: Set<string>,
  onWireChanged: ((wireVersion: string) => void) | undefined,
): boolean {
  const version = headers.get("Wire-Version");
  if (!isWireVersion(version)) {
    return false;
  }
  const served = serves(version, wireVersion);
  if (!served && !announced.has(version)) {
    announced.add(version);
    callHook("onWireChanged", onWireChanged, version);
  }
  return !write || served;
}

/** @internal Call an app's hook, reporting a throw with `console.error` so it cannot change the result. */
export function callHook<A>(name: string, hook: ((arg: A) => void) | undefined, arg: A): void {
  try {
    hook?.(arg);
  } catch (e) {
    console.error(`@cplieger/reactive: ${name} threw`, e);
  }
}

/** `o[k]` when `o` holds `k` itself, else `undefined`: a polluted
 *  `Object.prototype` supplies nothing. Used for the settings that pick a
 *  request's origin, headers and redirect mode.
 *  @internal */
export function ownField<O extends object, K extends keyof O & string>(
  o: O | null | undefined,
  k: K,
): O[K] | undefined {
  return o != null && Object.hasOwn(o, k) ? o[k] : undefined;
}

/** Extract a human-readable message from an unknown thrown value without
 *  risking a `[object Object]` stringification.
 *  @internal */
export function errMsg(e: unknown): string {
  try {
    const said: unknown = e instanceof Error || e instanceof DOMException ? e.message : e;
    if (typeof said === "string" && said !== "") {
      return said;
    }
  } catch {
    // A message getter that throws says nothing.
  }
  return "unknown error";
}

/** Narrow an unknown parsed body to an indexable object. */
function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null;
}

/** Build an ApiErr, omitting optional fields when absent
 *  (exactOptionalPropertyTypes). `headers`/`body` are passed only where a real
 *  HTTP response exists, per the ApiErr contract. */
function makeErr(
  status: number,
  error: string,
  code?: string,
  requestId?: string,
  headers?: Headers,
  body?: unknown,
): ApiErr {
  const err: {
    ok: false;
    status: number;
    error: string;
    code?: string;
    requestId?: string;
    headers?: Headers;
    body?: unknown;
  } = {
    ok: false,
    status,
    error,
  };
  if (code !== undefined) {
    err.code = code;
  }
  if (requestId !== undefined) {
    err.requestId = requestId;
  }
  if (headers !== undefined) {
    err.headers = headers;
  }
  if (body !== undefined) {
    err.body = body;
  }
  return err;
}

/** Coerce a possibly-non-numeric status (a custom fetchFn may return a
 *  malformed object) to a number, defaulting to 0. */
function statusOf(res: Response): number {
  return typeof res.status === "number" ? res.status : 0;
}

/** Neutralize a relative path's navigation syntax before it joins a base URL,
 *  so URL normalization cannot pop the base path prefix. Backslashes, and in
 *  the path part ASCII TAB/LF/CR (which the WHATWG parser strips, fusing two
 *  dots into a live `..`), are percent-encoded. Every dot-segment, encoded or
 *  not, is double-encoded to `%252E`: the parser still pops `%2E`. */
function safeSuffix(path: string): string {
  // Query (`?`) / fragment (`#`) are isolated before segment processing: the
  // URL parser does not path-normalize them and they must reach the server
  // verbatim.
  const marks = [path.indexOf("?"), path.indexOf("#")].filter((i) => i !== -1);
  const sep = marks.length > 0 ? Math.min(...marks) : -1;
  const pathPart = sep === -1 ? path : path.slice(0, sep);
  const rest = sep === -1 ? "" : path.slice(sep);
  const raw = pathPart.startsWith("/") ? pathPart : `/${pathPart}`;
  const encoded = raw
    .replace(/\\/g, "%5C")
    .replace(/\t/g, "%09")
    .replace(/\n/g, "%0A")
    .replace(/\r/g, "%0D")
    .split("/")
    .map((segment) => {
      const dotLike = segment.replace(/%2e/gi, ".");
      if (dotLike === "." || dotLike === "..") {
        // Each dot, plain or already encoded as %2E, becomes %252E in one
        // step: the parser pops a %2E segment, never a %252E one.
        return dotLike.replace(/\./g, "%252E");
      }
      return segment;
    })
    .join("/");
  return encoded + rest;
}

/**
 * Join a base URL with a relative path: strip a trailing slash from the base,
 * then append the path via {@link safeSuffix}. With no base, the path is
 * returned verbatim. @internal
 */
export function joinUrl(baseUrl: string | undefined, path: string): string {
  if (baseUrl === undefined) {
    return path;
  }
  const base = baseUrl.endsWith("/") ? baseUrl.slice(0, -1) : baseUrl;
  return `${base}${safeSuffix(path)}`;
}

/** Whether `v` is a Headers, another frame's included. */
const isHeaders = (v: object): v is Headers =>
  v instanceof Headers || Object.prototype.toString.call(v) === "[object Headers]";

/** Merge caller-supplied headers (object or Headers) into the target. */
function mergeHeaders(target: Headers, source: Record<string, string> | Headers | undefined): void {
  if (source === undefined) {
    return;
  }
  if (isHeaders(source)) {
    source.forEach((value, key) => {
      target.set(key, value);
    });
    return;
  }
  for (const [key, value] of Object.entries(source)) {
    target.set(key, value);
  }
}

/** A JSON body as sent under the final headers. fetch gives a string body
 *  with no Content-Type `text/plain;charset=UTF-8`; bytes get none. */
export function jsonPayload(encoded: string, headers: Headers): BodyInit {
  return headers.has("Content-Type") ? encoded : new TextEncoder().encode(encoded);
}

/** A keepalive body as the bytes `fetch` sends and the Content-Type it infers, or a throw past the
 *  budget. */
async function keepaliveBody(body: BodyInit): Promise<{ bytes: ArrayBuffer; type: string | null }> {
  // The Fetch standard refuses a keepalive stream body, and reading one to measure it consumes it.
  if (Object.prototype.toString.call(body) === "[object ReadableStream]") {
    throw new TypeError("keepalive cannot send a ReadableStream");
  }
  // A Blob knows its size, so one past the budget is refused without reading it.
  if (body instanceof Blob && body.size > KEEPALIVE_MAX_BYTES) {
    throw new TypeError(`keepalive body over ${String(KEEPALIVE_MAX_BYTES)} bytes`);
  }
  const read = new Response(body);
  const bytes = await read.arrayBuffer();
  if (bytes.byteLength > KEEPALIVE_MAX_BYTES) {
    throw new TypeError(`keepalive body over ${String(KEEPALIVE_MAX_BYTES)} bytes`);
  }
  return { bytes, type: read.headers.get("Content-Type") };
}

/** A failure with no answer: `sent` is whether `fetch` was called. */
function noAnswer(code: "network" | "timeout" | "cancelled", error: string, sent: boolean): ApiErr {
  return { ok: false, status: 0, error, code, sent };
}

function cancelledErr(sent: boolean): ApiErr {
  return noAnswer("cancelled", "request cancelled", sent);
}

/**
 * Classify a throw from the BUILD phase (header construction, JSON body
 * encoding, `prepareHeaders`, timeout composition, url join). A caller that
 * already aborted classifies as "cancelled"; every other build failure is a
 * client-side "invalid" request — it never reached the network.
 */
function classifyBuildError(e: unknown, callerSignal: AbortSignal | undefined): ApiErr {
  if (callerSignal?.aborted === true) {
    return cancelledErr(false);
  }
  return makeErr(0, errMsg(e), "invalid");
}

/**
 * Classify a thrown error after `fetch` was called. Priority: the caller's
 * abort won the request signal → "cancelled"; the timeout won it → "timeout";
 * a `fetchFn` rejecting with a DOMException TimeoutError / AbortError, such as
 * a wrapper's own timeout → "timeout"; everything else → "network". A body
 * read goes by the winner only: Firefox fails a dropped body as an AbortError.
 */
function classifyThrown(e: unknown, winner: AbortSource | undefined, reading = false): ApiErr {
  if (winner === "caller") {
    return cancelledErr(true);
  }
  if (
    winner === "timeout" ||
    (!reading &&
      e instanceof DOMException &&
      (e.name === "TimeoutError" || e.name === "AbortError"))
  ) {
    return noAnswer("timeout", errMsg(e), true);
  }
  return noAnswer("network", errMsg(e), true);
}

/** Whether a response fetched under `"manual"` is the redirect it stopped at:
 *  a browser's opaque-redirect response, or the 3xx itself from a runtime,
 *  such as Node's, that does not filter it. @internal */
export function isStoppedRedirect(res: Response): boolean {
  return res.type === "opaqueredirect" || REDIRECT_STATUSES.has(statusOf(res));
}

/** Start releasing a body the decided result no longer reads, without
 *  waiting: a cancel that throws, rejects or never settles cannot replace or
 *  hold that result. @internal */
export function releaseQuietly(cancel: () => Promise<void> | undefined): void {
  try {
    void cancel()?.catch(() => undefined);
  } catch {
    // A custom fetchFn's stream may throw where a platform one rejects.
  }
}

/** Read a response body's bytes, refusing more than `max`: a `content-length`
 *  over the cap is rejected up front and the streamed body is aborted the
 *  moment it exceeds the cap, so an untrusted upstream cannot force unbounded
 *  buffering. A null body reads as empty whatever its declared length, since
 *  a HEAD response advertises the GET's length with no body (RFC 9110 §9.3.2).
 *  Over the cap it throws a `RangeError`. */
async function readChunks(res: Response, max: number): Promise<Uint8Array<ArrayBuffer>[]> {
  const body = res.body;
  if (body === null) {
    return [];
  }
  const contentLength = res.headers.get("content-length");
  if (contentLength !== null && Number(contentLength) > max) {
    releaseQuietly(() => body.cancel());
    throw new RangeError(`response exceeds ${max} bytes`);
  }
  const reader = body.getReader();
  const chunks: Uint8Array<ArrayBuffer>[] = [];
  let total = 0;
  for (;;) {
    const result = await reader.read();
    if (result.done) {
      return chunks;
    }
    total += result.value.byteLength;
    if (total > max) {
      releaseQuietly(() => reader.cancel());
      throw new RangeError(`response exceeds ${max} bytes`);
    }
    chunks.push(result.value);
  }
}

/** Read a response body as text, bounded to `max` bytes when set. */
async function readBoundedText(res: Response, max: number | undefined): Promise<string> {
  if (max === undefined) {
    return res.text();
  }
  return new Blob(await readChunks(res, max)).text();
}

/** Read a response body as a `Blob` typed by its `Content-Type`, bounded to
 *  `max` bytes when set. */
async function readBoundedBlob(res: Response, max: number | undefined): Promise<Blob> {
  const type = res.headers.get("content-type") ?? "";
  return new Blob(await readChunks(res, max ?? Number.POSITIVE_INFINITY), { type });
}

/** The answer's media type, type and subtype lowercased, parameters dropped. @internal */
export function mediaType(headers: Headers): string {
  return (headers.get("Content-Type") ?? "").split(";")[0]?.trim().toLowerCase() ?? "";
}

/** An error body's bytes; past httpwire's {@link MAX_ENVELOPE_BYTES}, or a smaller `max`, the read
 *  fails as it arrives. @internal */
export async function readEnvelope(
  answer: Response,
  max = MAX_ENVELOPE_BYTES,
): Promise<ArrayBuffer> {
  return new Blob(await readChunks(answer, Math.min(max, MAX_ENVELOPE_BYTES))).arrayBuffer();
}

/** The error envelope `bytes` hold, or `undefined`. @internal */
export function envelopeOf(bytes: ArrayBuffer): ErrorEnvelope | undefined {
  try {
    return decodeEnvelope(bytes);
  } catch {
    return undefined;
  }
}

/**
 * Parse a non-2xx response body, lifting error / code / message / request_id fields. From an httpwire API
 * (`wire`) a code counts only from a JSON envelope httpwire's `decodeEnvelope` accepts, as the
 * client contract's rules 7 and 8 read one; any other body is `unexpected`. A body that cannot be
 * read rejects, as a 2xx one does.
 * https://github.com/cplieger/go/blob/wiregen/v3.0.0-dev.33/wiregen/docs/http-client.md#rule-7
 * https://github.com/cplieger/go/blob/wiregen/v3.0.0-dev.33/wiregen/docs/http-client.md#rule-8
 */
async function parseErrorResponse(
  res: Response,
  max: number | undefined,
  wire: boolean,
): Promise<ApiErr> {
  const status = statusOf(res);
  const redirected = res.redirected;
  let error = `HTTP ${status}`;
  let code: string | undefined;
  let serverMessage: string | undefined;
  let requestId: string | undefined;
  let parsed: unknown;
  let text: string;
  if (wire) {
    if (mediaType(res.headers) !== JSON_CT) {
      releaseQuietly(() => res.body?.cancel());
      return unexpectedErr(status, res.headers, redirected);
    }
    const bytes = await readEnvelope(res, max);
    if (envelopeOf(bytes) === undefined) {
      return unexpectedErr(status, res.headers, redirected);
    }
    text = new TextDecoder().decode(bytes);
  } else {
    text = await readBoundedText(res, max);
  }
  try {
    parsed = JSON.parse(text);
    if (isRecord(parsed)) {
      const errField = parsed["error"];
      if (typeof errField === "string") {
        error = errField;
      }
      const codeField = parsed["code"];
      if (typeof codeField === "string") {
        code = codeField;
      }
      const messageField = parsed["message"];
      if (code !== undefined && typeof messageField === "string") {
        serverMessage = messageField;
      }
      const ridField = parsed["request_id"] ?? parsed["requestId"];
      if (typeof ridField === "string") {
        requestId = ridField;
      }
    }
  } catch {
    // Non-JSON / empty error body: keep the `HTTP <status>` fallback.
  }
  const base = makeErr(status, error, code, requestId, res.headers, parsed);
  const err = serverMessage === undefined ? base : { ...base, serverMessage };
  return redirected ? { ...err, redirected: true } : err;
}

/** {@link parseErrorResponse}, where a body that fails to read keeps the answer's status: the
 *  server refused before the body was lost. Only the caller's abort makes it a cancel. */
async function readErrorResponse(
  res: Response,
  max: number | undefined,
  wire: boolean,
  winner: () => AbortSource | undefined,
): Promise<ApiErr> {
  try {
    return await parseErrorResponse(res, max, wire);
  } catch {
    if (winner() === "caller") {
      return cancelledErr(true);
    }
    const status = statusOf(res);
    if (wire) {
      return unexpectedErr(status, res.headers, res.redirected);
    }
    const err = makeErr(status, `HTTP ${status}`, undefined, undefined, res.headers);
    return res.redirected ? { ...err, redirected: true } : err;
  }
}

/** An answer not from this API, or not one its client contract reads. */
function unexpectedErr(status: number, headers: Headers, redirected = false): ApiErr {
  const err = makeErr(status, "answer not from this API", "unexpected", undefined, headers);
  return redirected ? { ...err, redirected: true } : err;
}

function logObserverError(e: unknown): void {
  try {
    console.error("@cplieger/reactive: onError threw", e);
  } catch {
    // A throwing console cannot reach the caller either.
  }
}

/** Hand a failure to the instance's observer, which must never change or
 *  delay the result its caller receives. */
function notify(
  onError: NonNullable<FetchConfig["onError"]>,
  err: ApiErr,
  req: FailedRequest,
): void {
  try {
    Promise.resolve(onError(err, req)).catch(logObserverError);
  } catch (e) {
    logObserverError(e);
  }
}

/**
 * Build the non-throwing request core bound to an immutable config, captured
 * once at instance construction ({@link createFetch}).
 */
export function makeRequestRaw(cfg: FetchConfig): RequestRawCore {
  const baseUrl = ownField(cfg, "baseUrl");
  const cfgRedirect = ownField(cfg, "redirect");
  const { wireVersion, onWireChanged, onAuthLost } = cfg;
  const authLostCodes = new Set(cfg.authLostCodes);
  /** Every other version `onWireChanged` was called with. */
  const announced = new Set<string>();
  const perform = async function perform<T>(
    method: HttpMethod,
    path: string,
    opts?: AnyRequestOptions<T>,
  ): Promise<ApiResult<T>> {
    // Called once the answer is classified, so the hook never runs on an answer still being read.
    let announce: string | undefined;
    const result = await attempt(method, path, opts, (v) => {
      announce = v;
    });
    if (announce !== undefined) {
      callHook("onWireChanged", onWireChanged, announce);
    }
    return result;
  };
  const attempt = async function attempt<T>(
    method: HttpMethod,
    path: string,
    opts: AnyRequestOptions<T> | undefined,
    announce: (wireVersion: string) => void,
  ): Promise<ApiResult<T>> {
    const write = method !== "GET" && method !== "HEAD";
    let callerSignal: AbortSignal | undefined;
    let timeoutMs: number | undefined;
    let winner: () => AbortSource | undefined;
    let redirect: RedirectMode | undefined;
    let as: unknown;
    let decoder: Decoder<T> | undefined;
    let ignoreBody: unknown;

    // --- Build phase ------------------------------------------------------
    // A throw here is a client-side "invalid" request (or "cancelled" if the
    // caller already aborted) — never hit the network.
    // fetch reads a RequestInit field the init lacks from its prototype.
    const init = Object.create(null) as RequestInit;
    init.method = method;
    let url: string;
    try {
      // Every option is read once, before the hook can let a caller change it.
      callerSignal = opts?.signal;
      const body = opts?.body;
      const rawBody = opts?.rawBody;
      const optHeaders = ownField(opts, "headers");
      timeoutMs = opts?.timeoutMs;
      const expected = ownField(opts, "expect");
      redirect = ownField(opts, "redirect") ?? cfgRedirect;
      // The option types refuse a Blob read with a decoder; a JavaScript caller can still pass it.
      const loose: { as?: unknown; decoder?: unknown; ignoreBody?: unknown } | undefined = opts;
      as = loose?.as;
      decoder = opts?.decoder;
      ignoreBody = loose?.ignoreBody;
      const keepalive: unknown = opts?.keepalive;
      if (keepalive !== undefined && keepalive !== true) {
        throw new TypeError("keepalive must be true");
      }
      const passive: unknown = ownField(opts, "passive");
      if (passive !== undefined && (passive !== true || write)) {
        throw new TypeError("passive must be true, on a GET or HEAD request");
      }
      if (rawBody !== undefined && body != null) {
        throw new TypeError("body and rawBody are mutually exclusive");
      }
      if (as === "blob" && (decoder !== undefined || ignoreBody === true)) {
        throw new TypeError('as: "blob" excludes decoder and ignoreBody');
      }
      const accountExpect = typeof expected === "string" ? sfString(expected) : undefined;
      if (expected !== undefined && accountExpect === undefined) {
        throw new TypeError("expect must be a string of printable ASCII");
      }
      const headers = new Headers();
      let encoded: string | undefined;
      if (write && rawBody !== undefined) {
        init.body = rawBody;
      } else if (write && body != null) {
        const json = JSON.stringify(body) as string | undefined;
        if (json === undefined) {
          throw new TypeError("request body is not JSON-encodable");
        }
        encoded = json;
        headers.set("Content-Type", JSON_CT);
      }
      mergeHeaders(headers, optHeaders);
      refuseWireHeaders(headers, "headers");
      const sent = rawBody ?? encoded;
      // Before the hook, so a refused body calls no hook and the hook sees the inferred type.
      if (keepalive === true && write && sent !== undefined) {
        const { bytes, type } = await keepaliveBody(sent);
        init.body = bytes;
        encoded = undefined;
        if (type !== null && !headers.has("Content-Type")) {
          headers.set("Content-Type", type);
        }
      }
      if (cfg.credentials !== undefined) {
        init.credentials = cfg.credentials;
      }
      if (keepalive === true) {
        init.keepalive = true;
      }
      if (redirect !== undefined) {
        init.redirect = redirect === "error" ? "manual" : redirect;
      }

      let effectiveHeaders = headers;
      if (cfg.prepareHeaders !== undefined) {
        // A copy: the headers set below must not reach an object the hook keeps for later calls.
        const prepared = settledHeaders(cfg.prepareHeaders(headers), headers);
        // Awaited only for an async hook, so a synchronous one sends in the same turn as no hook.
        effectiveHeaders = prepared instanceof Headers ? prepared : await prepared;
        refuseWireHeaders(effectiveHeaders, "prepareHeaders");
      }
      if (write && wireVersion !== undefined) {
        effectiveHeaders.set("Wire-Version", wireVersion);
      }
      if (accountExpect !== undefined) {
        effectiveHeaders.set("Account-Expect", accountExpect);
      }
      if (passive === true) {
        effectiveHeaders.set("Wire-Passive", "?1");
      }
      init.headers = effectiveHeaders;
      if (encoded !== undefined) {
        init.body = jsonPayload(encoded, effectiveHeaders);
      }

      const composed = requestSignal(callerSignal, timeoutMs ?? API_TIMEOUT_MS);
      init.signal = composed.signal;
      winner = composed.winner;
      url = joinUrl(baseUrl, path);
    } catch (e) {
      return classifyBuildError(e, callerSignal);
    }
    if (callerSignal?.aborted === true) {
      return cancelledErr(false);
    }
    // AbortSignal.timeout(0) fires on a later task, after fetch was called.
    if (timeoutMs === 0) {
      return noAnswer("timeout", "request timed out", false);
    }

    // --- Fetch phase --------------------------------------------------------
    // A throw here is a genuine network / timeout / cancellation failure.
    let res: Response;
    try {
      const fetchImpl = cfg.fetchFn ?? fetch;
      res = await fetchImpl(url, init);
    } catch (e) {
      return classifyThrown(e, winner());
    }

    // --- Response phase -----------------------------------------------------
    // The outer try preserves the never-throw guarantee for a malformed
    // result from a custom fetchFn and for a mid-body read failure. A
    // JSON.parse / decoder throw is a "decode" error, handled by its own
    // inner try before it can reach here.
    try {
      if (redirect === "error" && isStoppedRedirect(res)) {
        releaseQuietly(() => res.body?.cancel());
        return makeErr(0, "redirect refused", "redirect");
      }
      if (
        wireVersion !== undefined &&
        !fromApi(res.headers, write, wireVersion, announced, announce)
      ) {
        // A write's wire_mismatch under another version is httpwire's refusal before anything ran.
        if (write && statusOf(res) === 409 && isWireVersion(res.headers.get("Wire-Version"))) {
          // Read once; the body is consumed either way, so it is never cancelled after.
          const err = await readErrorResponse(res, cfg.maxResponseBytes, true, winner);
          return err.code === "wire_mismatch" || err.status === 0
            ? err
            : unexpectedErr(statusOf(res), res.headers);
        }
        releaseQuietly(() => res.body?.cancel());
        return unexpectedErr(statusOf(res), res.headers);
      }
      if (!res.ok) {
        const err = await readErrorResponse(
          res,
          cfg.maxResponseBytes,
          wireVersion !== undefined,
          winner,
        );
        if (err.code !== undefined && authLostCodes.has(err.code)) {
          callHook("onAuthLost", onAuthLost, err.code);
        }
        return err;
      }
      const status = statusOf(res);
      if (as === "blob") {
        const blob = await readBoundedBlob(res, cfg.maxResponseBytes);
        return { ok: true, status, data: blob as T, headers: res.headers };
      }
      if (status === 204) {
        return { ok: true, status, data: undefined as T, headers: res.headers };
      }

      if (ignoreBody === true) {
        releaseQuietly(() => res.body?.cancel());
        return { ok: true, status, data: undefined as T, headers: res.headers };
      }

      const text = await readBoundedText(res, cfg.maxResponseBytes);
      if (text === "") {
        return { ok: true, status, data: undefined as T, headers: res.headers };
      }

      let parsed: unknown;
      try {
        parsed = JSON.parse(text);
      } catch (e) {
        return makeErr(status, `response not JSON: ${errMsg(e)}`, "decode", undefined, res.headers);
      }

      if (decoder !== undefined) {
        try {
          return { ok: true, status, data: decoder(parsed), headers: res.headers };
        } catch (e) {
          return makeErr(
            status,
            `response shape mismatch: ${errMsg(e)}`,
            "decode",
            undefined,
            res.headers,
            parsed,
          );
        }
      }

      return { ok: true, status, data: parsed as T, headers: res.headers };
    } catch (e) {
      return classifyThrown(e, winner(), true);
    }
  };

  return async function requestRaw<T>(
    method: HttpMethod,
    path: string,
    opts?: AnyRequestOptions<T>,
  ): Promise<ApiResult<T>> {
    const result = await perform(method, path, opts);
    if (!result.ok && cfg.onError !== undefined) {
      notify(cfg.onError, result, { method, path });
    }
    return result;
  };
}

/**
 * Build a null-collapsing `request` over a `requestRaw`: the decoded data on a
 * successful result, or `null` on any error.
 */
export function makeRequest(raw: RequestRawCore): RequestCore {
  return async function request<T>(
    method: HttpMethod,
    path: string,
    opts?: AnyRequestOptions<T>,
  ): Promise<T | null> {
    const result = await raw<T>(method, path, opts);
    return result.ok && result.data !== undefined ? result.data : null;
  };
}
