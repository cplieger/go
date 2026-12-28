// A transport over fetch with the contract the generated client imports
// (docs/http-client.md "Transport module"): a write carries Wire-Version, a
// Keyed call goes with a key the transport makes and opts.expect as
// Account-Expect. An answer counts only under one well-formed Wire-Version,
// a write's the one it was sent under; then a declared 2xx of its media type
// is decoded, and a JSON 4xx or 5xx envelope is http or refused by the row's
// union.

import { apiVersionServes, decodeEnvelope, parseApiVersion, type ErrorEnvelope } from "@cplieger/httpwire";

export type HttpMethod = "GET" | "HEAD" | "POST" | "PUT" | "PATCH" | "DELETE";

// GET and HEAD are reads; every other method writes.
const isRead = (m: HttpMethod): boolean => m === "GET" || m === "HEAD";

export type AnswerShape =
  | { readonly body: "none" }
  | { readonly body: "json" }
  | { readonly body: "bytes"; readonly types: readonly string[] };

// S is the spec's declared 2xx statuses and M its method, both literals in
// a generated descriptor, so a direct clientRequest call infers its result.
export interface EndpointSpec<S extends number = number, M extends HttpMethod = HttpMethod> {
  readonly method: M;
  readonly path: string;
  readonly operation: string;
  // The operation's method and path pattern as the document lists it.
  readonly route: string;
  // The WIRE_VERSION of the document the spec was generated from: a write
  // is sent and judged under it, so two generated clients share one page.
  readonly wire: string;
  readonly headers?: Readonly<Record<string, string>>;
  readonly body?:
    | { readonly kind: "json"; readonly value: unknown }
    | { readonly kind: "bytes"; readonly value: Blob; readonly type: string };
  readonly answers: Readonly<Record<S, AnswerShape>>;
  readonly setsAccount?: true;
  readonly ifNoneMatch?: undefined;
  readonly codes: readonly string[];
  readonly noEffect: readonly string[];
  readonly preLookup: readonly string[];
  readonly replay?: { readonly windowMs: number } | { readonly tag: true; readonly gone?: string };
}

// A conditional GET's spec, which always carries its validator: only a
// request sent with If-None-Match may be answered NotModified, so only this
// spec's result type holds that arm.
export type ConditionalSpec<S extends number = number> = Omit<EndpointSpec<S, "GET">, "ifNoneMatch"> & {
  readonly ifNoneMatch: string;
};

// Either spec, so one variable or list can hold a conditional GET beside a
// write.
export type StorableSpec<S extends number = number> = EndpointSpec<S> | ConditionalSpec<S>;

// The 2xx statuses a spec's answers declare.
type StatusOf<Sp> = Sp extends { readonly answers: infer A } ? Extract<keyof A, number> : never;

// Positive evidence that a spec sends no validator: its type still names
// ifNoneMatch, as undefined. A stored spec whose type dropped the member may
// still carry one, so it falls to the overload whose result keeps NotModified.
type Unerased<Sp> = "ifNoneMatch" extends keyof Sp ? unknown : { readonly ifNoneMatch: never };

export type ClientResult<T, E extends string, S extends number = number> =
  | { readonly ok: true; readonly status: S; readonly data: T; readonly headers: Headers }
  | ClientFailure<E>;

export type ClientFailure<E extends string> = Failure<E> & { readonly mayHaveRun: boolean };

// What one sending that is no success came back with.
type Failure<E extends string> =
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
    }
  | {
      readonly ok: false;
      readonly failure: "refused";
      readonly status: number;
      readonly code: string;
      readonly envelope: ErrorEnvelope;
      readonly headers: Headers;
      readonly retryAfterMs?: number;
    }
  | {
      readonly ok: false;
      readonly failure: "unexpected" | "truncated";
      readonly status: number;
      readonly headers: Headers;
      readonly retryAfterMs?: number;
    }
  | { readonly ok: false; readonly failure: "decode"; readonly status: number; readonly headers?: Headers }
  | { readonly ok: false; readonly failure: "network" | "timeout" | "cancelled"; readonly status: 0; readonly sent: boolean }
  | { readonly ok: false; readonly failure: "invalid"; readonly status: 0 };

export type Decoder<T> = (v: unknown, status: number) => T;

export interface RequestOpts {
  readonly signal?: AbortSignal;
  readonly timeoutMs?: number;
  readonly expect?: string;
  /** Never called: this transport sends once, and what is sent again is RESEND_CASES' to hold. */
  readonly onAgain?: (failure: ClientFailure<string>) => void;
}

/** The hooks useFetch installs; a throwing hook is reported with console.error and the result kept. */
export interface Hooks {
  readonly onWireChanged?: (version: string) => void;
  /** Called on an http or refused result whose code authLostCodes lists. */
  readonly onAuthLost?: (code: string) => void;
  readonly authLostCodes?: readonly string[];
}

let nextKey: string | undefined;

/** Makes key the one every Keyed request goes with, in place of a random one. */
export function useKey(key: string | undefined): void {
  nextKey = key;
}

// The sf-string of v (RFC 9651 section 3.3.3), undefined when it holds a
// character outside printable ASCII.
function sfString(v: string): string | undefined {
  return /^[\x20-\x7e]*$/.test(v) ? `"${v.replace(/[\\"]/g, "\\$&")}"` : undefined;
}

// The page's origin, which every spec's path resolves against.
const ORIGIN = "http://fixture.test";

const ROUTE = /^([A-Z]+) (\/\S*)$/;

// Rule 1's names the transport sets, which a spec's headers never carry.
const TRANSPORT_SET = [
  "accept",
  "content-type",
  "if-none-match",
  "idempotency-key",
  "wire-version",
  "account-expect",
  "authorization",
  "proxy-authorization",
  "cookie",
];

// What every request goes with ("The transport").
const INIT = { mode: "same-origin", cache: "no-store", redirect: "manual", credentials: "same-origin" } as const;

// Whether spec's method and path, as URL parsing resolves it (dot segments
// included, WHATWG URL's path state), match its route: a HEAD its GET row's,
// each {name} one non-empty segment, a path on the page's origin without
// userinfo.
function onRoute(spec: StorableSpec): boolean {
  const route = typeof spec.route === "string" ? ROUTE.exec(spec.route) : null;
  if (route === null || (spec.method !== route[1] && !(spec.method === "HEAD" && route[1] === "GET"))) {
    return false;
  }
  let url: URL;
  try {
    url = new URL(spec.path, ORIGIN);
  } catch {
    return false;
  }
  if (url.origin !== ORIGIN || url.username !== "" || url.password !== "") {
    return false;
  }
  const got = url.pathname.split("/");
  const want = route[2]!.split("/");
  return got.length === want.length && want.every((w, i) => (/^\{[^/{}]+\}$/.test(w) ? got[i] !== "" : got[i] === w));
}

// Whether the spec's shape is refused: a wire that is not 16 lowercase
// hex digits, an answer outside 2xx, a validator off GET, replay on a read, beside setsAccount, a validator or a
// bytes body or answer, or a header named twice or one the transport sets.
function malformed(spec: StorableSpec): boolean {
  const shapes = Object.entries(spec.answers) as [string, AnswerShape][];
  const names = Object.keys(spec.headers ?? {}).map((n) => n.toLowerCase());
  return (
    typeof spec.wire !== "string" ||
    parseApiVersion(spec.wire) === undefined ||
    shapes.some(([s]) => !/^2\d\d$/.test(s)) ||
    (spec.ifNoneMatch !== undefined && spec.method !== "GET") ||
    (spec.replay !== undefined &&
      (isRead(spec.method) ||
        spec.setsAccount !== undefined ||
        spec.ifNoneMatch !== undefined ||
        spec.body?.kind === "bytes" ||
        shapes.some(([, a]) => a.body === "bytes"))) ||
    new Set(names).size !== names.length ||
    names.some((n) => TRANSPORT_SET.includes(n))
  );
}

// Rule 1's Accept: the successes' media types, each once, then
// application/json, which every refusal is.
function acceptOf(answers: Readonly<Record<number, AnswerShape>>): string {
  const types = Object.values(answers).flatMap((a) => (a.body === "json" ? [JSON_TYPE] : a.body === "bytes" ? a.types : []));
  return [...new Set([...types, JSON_TYPE])].join(", ");
}

// What a call sends from the live spec and its options, or undefined for
// one that is invalid: a method and path off the spec's route, a
// malformed spec, a header value Headers refuses, a body that does not
// serialize, an expect no sf-string holds.
function requestOf(spec: StorableSpec | undefined, opts: RequestOpts | undefined): Sent | undefined {
  if (spec === undefined || !onRoute(spec) || malformed(spec)) {
    return undefined;
  }
  let headers: Headers;
  try {
    headers = new Headers(spec.headers);
  } catch {
    return undefined;
  }
  headers.set("Accept", acceptOf(spec.answers));
  if (spec.replay !== undefined && "windowMs" in spec.replay) {
    headers.set("Idempotency-Key", `"${nextKey ?? globalThis.crypto.randomUUID()}"`);
  }
  if (opts?.expect !== undefined) {
    const expect = sfString(opts.expect);
    if (expect === undefined) {
      return undefined;
    }
    headers.set("Account-Expect", expect);
  }
  if (spec.body?.kind === "bytes") {
    return { method: spec.method, path: spec.path, headers, body: { data: spec.body.value, type: spec.body.type }, ifNoneMatch: spec.ifNoneMatch };
  }
  try {
    // JSON.stringify answers undefined for a value JSON cannot hold, such as undefined itself.
    const data = spec.body === undefined ? undefined : (JSON.stringify(spec.body.value) as string | undefined);
    return { method: spec.method, path: spec.path, headers, body: data === undefined ? undefined : { data, type: JSON_TYPE }, ifNoneMatch: spec.ifNoneMatch };
  } catch {
    return undefined;
  }
}

type Sent = {
  readonly method: HttpMethod;
  readonly path: string;
  readonly headers: Headers;
  readonly body: { readonly data: string | Blob; readonly type: string } | undefined;
  readonly ifNoneMatch: string | undefined;
};

// A conditional GET's result widens by this arm, so ClientResult leaves it
// out and every other row's result stays narrow.
export interface NotModified {
  readonly ok: true;
  readonly status: 304;
  readonly notModified: true;
  readonly headers: Headers;
}

type Answered<T, E extends string> =
  | { readonly ok: true; readonly status: number; readonly data: T; readonly headers: Headers }
  | NotModified
  | Failure<E>;

let send: typeof fetch = globalThis.fetch;
let hooks: Hooks = {};

/** The Wire-Version of each answer whose version does not serve its spec's wire, oldest first. */
export const wireChanges: string[] = [];

const JSON_TYPE = "application/json";
// RFC 9110 section 5.6.7's IMF-fixdate, the HTTP-date form a sender generates.
const IMF_DATE = /^[A-Z][a-z]{2}, \d{2} [A-Z][a-z]{2} \d{4} \d{2}:\d{2}:\d{2} GMT$/;

/** Sends every later request through f, calling h's hooks. */
export function useFetch(f: typeof fetch, h: Hooks = {}): void {
  send = f;
  hooks = h;
}

function report(hook: () => void): void {
  try {
    hook();
  } catch (e) {
    console.error(e);
  }
}

export function clientRequest<T, E extends string, S extends number = never, Sp extends EndpointSpec = EndpointSpec<S>>(
  spec: (Sp & Unerased<Sp>) | undefined,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E, S | StatusOf<Sp>>>;
export function clientRequest<T, E extends string, S extends number = never, Sp extends StorableSpec = StorableSpec<S>>(
  spec: Sp | undefined,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E, S | StatusOf<Sp>> | NotModified>;
export async function clientRequest<T, E extends string>(
  spec: StorableSpec | undefined,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E> | NotModified> {
  const req = requestOf(spec, opts);
  if (spec === undefined || req === undefined) {
    return failed({ ok: false, failure: "invalid", status: 0 }, false);
  }
  // The version a request is sent under judges its answer, whatever the
  // caller edits the spec to while it is out.
  const r = await exchange<T, E>(spec, req, spec.wire, decode, opts);
  return r.ok ? r : failed(r, !isRead(req.method));
}

// Whether a write that failed with f may have run: only an unsent one, and
// one refused with a code that ran nothing, surely did not.
function failed<E extends string>(f: Failure<E>, write: boolean): ClientFailure<E> {
  const nothing =
    f.failure === "invalid" || ("sent" in f && !f.sent) || (f.failure === "http" && f.noEffect && f.code !== "idempotency_in_flight");
  return { ...f, mayHaveRun: write && !nothing };
}

// The media type's essence, lowercase, without parameters (RFC 9110 8.3.1).
function essence(type: string | null): string {
  return (type ?? "").split(";")[0]!.trim().toLowerCase();
}

// The Retry-After header in milliseconds: delay-seconds, or an HTTP-date, a
// past one being 0; undefined for neither form.
function retryAfter(h: Headers): number | undefined {
  const v = h.get("Retry-After");
  if (v !== null && /^\d+$/.test(v)) {
    return Number(v) * 1000;
  }
  return v !== null && IMF_DATE.test(v) ? Math.max(0, Date.parse(v) - Date.now()) : undefined;
}

// Whether the integer value is the exact decimal value its token spells.
function spells(token: string, value: number): boolean {
  const m = /^(-?)(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(token);
  if (m === null) {
    return false;
  }
  let digits = m[2]! + (m[3] ?? "");
  let exp = Number(m[4] ?? 0) - (m[3]?.length ?? 0);
  while (exp < 0 && digits.endsWith("0")) {
    digits = digits.slice(0, -1);
    exp++;
  }
  return exp >= 0 && BigInt(m[1] + digits) * 10n ** BigInt(exp) === BigInt(value);
}

// Whether an object of the JSON text names one member twice, which
// JSON.parse would resolve to the last (RFC 8259 section 4).
function repeatsMember(text: string): boolean {
  const open: (Set<string> | undefined)[] = [];
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (ch === "{" || ch === "[") {
      open.push(ch === "{" ? new Set() : undefined);
    } else if (ch === "}" || ch === "]") {
      open.pop();
    } else if (ch === '"') {
      let j = i + 1;
      while (j < text.length && text[j] !== '"') {
        j += text[j] === "\\" ? 2 : 1;
      }
      const members = open.at(-1);
      if (members !== undefined && /^\s*:/.test(text.slice(j + 1, j + 64))) {
        const name = JSON.parse(text.slice(i, j + 1)) as string;
        if (members.has(name)) {
          return true;
        }
        members.add(name);
      }
      i = j;
    }
  }
  return false;
}

// A body read as JSON: UTF-8 decoded fatally, a byte order mark kept so the
// parse refuses it, no member named twice, and no number token that rounds
// onto an integer it does not spell (1.00000000000000001, 9007199254740993).
function parseBody(bytes: ArrayBuffer): unknown {
  const text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
  if (repeatsMember(text)) {
    throw new SyntaxError("a member named twice");
  }
  return JSON.parse(text, (_key: string, value: unknown, context?: { readonly source?: string }) => {
    if (typeof value === "number" && Number.isInteger(value) && !spells(context?.source ?? "", value)) {
      throw new SyntaxError("a number token that rounds");
    }
    return value;
  });
}

async function exchange<T, E extends string>(
  spec: StorableSpec,
  req: Sent,
  sentWire: string,
  decode: Decoder<T>,
  opts: RequestOpts | undefined,
): Promise<Answered<T, E>> {
  // A signal already aborted wins over a timeout already fired.
  if (opts?.signal?.aborted === true) {
    return { ok: false, failure: "cancelled", status: 0, sent: false };
  }
  if (opts?.timeoutMs !== undefined && opts.timeoutMs <= 0) {
    return { ok: false, failure: "timeout", status: 0, sent: false };
  }
  const headers = req.headers;
  const method = req.method;
  const init: RequestInit = { ...INIT, method, headers };
  if (req.body !== undefined) {
    headers.set("Content-Type", req.body.type);
    init.body = req.body.data;
  }
  if (!isRead(method)) {
    headers.set("Wire-Version", sentWire);
  }
  if (req.ifNoneMatch !== undefined) {
    headers.set("If-None-Match", req.ifNoneMatch);
  }
  // The first abort source is the one reported.
  let source: "timeout" | "cancelled" | undefined;
  const ctrl = new AbortController();
  const stop = (s: "timeout" | "cancelled"): void => {
    source ??= s;
    ctrl.abort();
  };
  const cancel = (): void => {
    stop("cancelled");
  };
  opts?.signal?.addEventListener("abort", cancel);
  const timer = opts?.timeoutMs === undefined ? undefined : setTimeout(stop, opts.timeoutMs, "timeout");
  init.signal = ctrl.signal;
  try {
    let res: Response;
    try {
      res = await send(new URL(req.path, ORIGIN), init);
    } catch {
      return { ok: false, failure: source ?? "network", status: 0, sent: true };
    }
    return await judge<T, E>(spec, req, res, sentWire, decode, () => source);
  } finally {
    clearTimeout(timer);
    opts?.signal?.removeEventListener("abort", cancel);
  }
}

// The answer is judged by what went out (req), its codes and shapes by the
// spec; a caller may edit the spec while the request is outstanding.
async function judge<T, E extends string>(
  spec: StorableSpec,
  req: Sent,
  res: Response,
  sentWire: string,
  decode: Decoder<T>,
  aborted: () => "timeout" | "cancelled" | undefined,
): Promise<Answered<T, E>> {
  const { status, headers } = res;
  const method = req.method;
  if (res.type === "opaqueredirect") {
    return { ok: false, failure: "unexpected", status: 0, headers };
  }
  const header = retryAfter(headers);
  const after = header === undefined ? {} : { retryAfterMs: header };
  const unexpected = { ok: false, failure: "unexpected", status, headers, ...after } as const;
  const read = async (): Promise<ArrayBuffer | Failure<E>> => {
    try {
      return await res.arrayBuffer();
    } catch {
      const src = aborted();
      return src === undefined
        ? { ok: false, failure: "truncated", status, headers, ...after }
        : { ok: false, failure: src, status: 0, sent: true };
    }
  };
  // Two Wire-Version fields reach a script as "a, b", which is no version.
  const wire = headers.get("Wire-Version");
  const server = parseApiVersion(wire ?? "");
  const built = parseApiVersion(sentWire);
  const serves = server !== undefined && built !== undefined && apiVersionServes(server, built);
  if (wire !== null && server !== undefined && !serves) {
    wireChanges.push(wire);
    report(() => hooks.onWireChanged?.(wire));
  }
  if (server === undefined || (!isRead(method) && !serves)) {
    // Rule 4's exception: the binder answers wire_mismatch before any
    // handler under every version, so that 409 is the API's own.
    if (server !== undefined && status === 409 && essence(headers.get("Content-Type")) === JSON_TYPE) {
      const body = await read();
      if (!(body instanceof ArrayBuffer)) {
        return body;
      }
      const env = decodeEnvelope(body);
      return env?.code === "wire_mismatch" ? refusal<E>(spec, res, env, header) : unexpected;
    }
    await res.body?.cancel().catch(() => undefined);
    return unexpected;
  }
  if (status === 304) {
    await res.body?.cancel().catch(() => undefined);
    return method === "GET" && req.ifNoneMatch !== undefined
      ? { ok: true, status: 304, notModified: true, headers }
      : { ok: false, failure: "decode", status: 304, headers };
  }
  const shape = res.ok ? (spec.answers as Readonly<Record<number, AnswerShape>>)[status] : undefined;
  const body = await read();
  if (!(body instanceof ArrayBuffer)) {
    return body;
  }
  const type = essence(headers.get("Content-Type"));
  if (shape !== undefined) {
    try {
      switch (shape.body) {
        case "none":
          if (body.byteLength === 0) {
            return { ok: true, status, data: decode(undefined, status), headers };
          }
          break;
        case "json":
          if (type === JSON_TYPE) {
            return { ok: true, status, data: decode(parseBody(body), status), headers };
          }
          break;
        case "bytes":
          if (shape.types.some((t) => essence(t) === type)) {
            return { ok: true, status, data: decode(new Blob([body], { type: headers.get("Content-Type") ?? "" }), status), headers };
          }
      }
    } catch {
      // A throwing decode is decode, as a wrong media type is.
    }
    return { ok: false, failure: "decode", status, headers };
  }
  if (status < 400 || status > 599) {
    return { ok: false, failure: "decode", status, headers };
  }
  const env = type === JSON_TYPE ? decodeEnvelope(body) : undefined;
  return env === undefined ? unexpected : refusal<E>(spec, res, env, header);
}

// Rule 7: http when the row's union lists the code, with the spec's flags,
// refused otherwise; the envelope's retry_after_ms wins over the header.
function refusal<E extends string>(spec: StorableSpec, res: Response, envelope: ErrorEnvelope, header: number | undefined): Failure<E> {
  const { status, headers } = res;
  const code = envelope.code;
  const ms = envelope.retry_after_ms ?? header;
  const after = ms === undefined ? {} : { retryAfterMs: ms };
  if (hooks.authLostCodes?.includes(code) === true) {
    report(() => hooks.onAuthLost?.(code));
  }
  return spec.codes.includes(code)
    ? {
        ok: false,
        failure: "http",
        status,
        code: code as E,
        noEffect: spec.noEffect.includes(code),
        preLookup: spec.preLookup.includes(code),
        envelope,
        headers,
        ...after,
      }
    : { ok: false, failure: "refused", status, code, envelope, headers, ...after };
}
