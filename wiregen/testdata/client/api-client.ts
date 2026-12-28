// A recording transport with the shape the generated client imports: it
// records every request it sends, its headers and its options, answers from
// the responder a test sets, and builds requests and judges answers as
// fetch-client.ts does. It sends nothing, so it has no abort, timeout, body
// read or hook; an answer's body is the value the responder gives, an
// envelope's encoded as JSON.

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

export interface Answer {
  readonly status: number;
  readonly body?: unknown;
  // A list keeps a name given twice, as two header fields reach a script
  // combined.
  readonly headers?: readonly (readonly [string, string])[];
}

export const recorded: StorableSpec[] = [];
export const recordedOpts: (RequestOpts | undefined)[] = [];
/** Each recorded request's headers as clientRequest built them: the spec's own, Accept, Idempotency-Key and Account-Expect. */
export const sentHeaders: Headers[] = [];

let responder: (spec: StorableSpec) => Answer = () => ({ status: 204 });
let wireVersion: string | undefined;
// The wire of the spec the responder is answering.
let answering = "";

/** The Wire-Version of each answer whose version does not serve its spec's wire, oldest first. */
export const wireChanges: string[] = [];

/** Makes version the Wire-Version marked() answers under, in place of the answered spec's wire. */
export function useWire(version: string): void {
  wireVersion = version;
}

export function respondWith(fn: (spec: StorableSpec) => Answer): void {
  responder = fn;
}

/** a with useWire's Wire-Version appended, else the answered spec's wire, as this API answers. */
export function marked(a: Answer): Answer {
  return { ...a, headers: [...(a.headers ?? []), ["Wire-Version", wireVersion ?? answering]] };
}

/** a with Content-Type application/json, as this API answers a JSON body. */
export function json(a: Answer): Answer {
  return { ...a, headers: [...(a.headers ?? []), ["Content-Type", "application/json"]] };
}

// The media type's essence, lowercase, without parameters (RFC 9110 8.3.1).
function essence(type: string | null): string {
  return (type ?? "").split(";")[0]!.trim().toLowerCase();
}

const JSON_TYPE = "application/json";
// RFC 9110 section 5.6.7's IMF-fixdate, the HTTP-date form a sender generates.
const IMF_DATE = /^[A-Z][a-z]{2}, \d{2} [A-Z][a-z]{2} \d{4} \d{2}:\d{2}:\d{2} GMT$/;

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
export function clientRequest<T, E extends string>(
  spec: StorableSpec | undefined,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E> | NotModified> {
  const req = requestOf(spec, opts);
  if (spec === undefined || req === undefined) {
    return Promise.resolve(failed({ ok: false, failure: "invalid", status: 0 }, false));
  }
  return answered<T, E>(spec, req, decode, opts).then((r) => (r.ok ? r : failed(r, !isRead(req.method))));
}

// Whether a write that failed with f may have run: only an unsent one, and
// one refused with a code that ran nothing, surely did not.
function failed<E extends string>(f: Failure<E>, write: boolean): ClientFailure<E> {
  const nothing =
    f.failure === "invalid" || ("sent" in f && !f.sent) || (f.failure === "http" && f.noEffect && f.code !== "idempotency_in_flight");
  return { ...f, mayHaveRun: write && !nothing };
}

function answered<T, E extends string>(
  spec: StorableSpec,
  req: Sent,
  decode: Decoder<T>,
  opts: RequestOpts | undefined,
): Promise<Answered<T, E>> {
  // The version a request is sent under judges its answer, whatever the
  // caller edits the spec to while it is out.
  const sentWire = spec.wire;
  const sent: StorableSpec = {
    ...spec,
    path: req.path,
    ...(typeof req.body?.data === "string" ? { body: { kind: "json", value: JSON.parse(req.body.data) as unknown } } : {}),
  };
  recorded.push(sent);
  recordedOpts.push(opts);
  sentHeaders.push(new Headers(req.headers));
  // The answer is judged by what went out; the responder or the caller may
  // edit either spec meanwhile.
  const method = req.method;
  const validator = req.ifNoneMatch;
  const answers = spec.answers;
  answering = spec.wire;
  const answer = responder(sent);
  const headers = new Headers();
  for (const [name, value] of answer.headers ?? []) {
    headers.append(name, value);
  }
  const header = retryAfter(headers);
  const after = header === undefined ? {} : { retryAfterMs: header };
  const unexpected = { ok: false, failure: "unexpected", status: answer.status, headers, ...after } as const;
  const type = essence(headers.get("Content-Type"));
  const wire = headers.get("Wire-Version");
  const server = parseApiVersion(wire ?? "");
  const built = parseApiVersion(sentWire);
  const serves = server !== undefined && built !== undefined && apiVersionServes(server, built);
  if (wire !== null && server !== undefined && !serves) {
    wireChanges.push(wire);
  }
  if (server === undefined || (!isRead(method) && !serves)) {
    // Rule 4's exception: the binder answers wire_mismatch before any
    // handler under every version, so that 409 is the API's own.
    const env = server !== undefined && answer.status === 409 && type === JSON_TYPE ? envelopeOf(answer.body) : undefined;
    return Promise.resolve(env?.code === "wire_mismatch" ? refusal<E>(spec, answer.status, headers, env, header) : unexpected);
  }
  if (answer.status === 304) {
    return Promise.resolve(
      method === "GET" && validator !== undefined
        ? { ok: true, status: 304, notModified: true, headers }
        : { ok: false, failure: "decode", status: 304, headers },
    );
  }
  const decodeFailure = { ok: false, failure: "decode", status: answer.status, headers } as const;
  const shape = answer.status >= 200 && answer.status < 300 ? answers[answer.status] : undefined;
  if (shape !== undefined) {
    let body = answer.body;
    if (shape.body === "bytes") {
      if (!shape.types.some((t) => essence(t) === type)) {
        return Promise.resolve(decodeFailure);
      }
      body = new Blob(answer.body === undefined ? [] : [answer.body as BlobPart], { type: headers.get("Content-Type") ?? "" });
    } else if (shape.body === "none" ? answer.body !== undefined : type !== JSON_TYPE) {
      return Promise.resolve(decodeFailure);
    }
    try {
      return Promise.resolve({ ok: true, status: answer.status, data: decode(body, answer.status), headers });
    } catch {
      return Promise.resolve(decodeFailure);
    }
  }
  if (answer.status < 400 || answer.status > 599) {
    return Promise.resolve(decodeFailure);
  }
  const envelope = type === JSON_TYPE ? envelopeOf(answer.body) : undefined;
  return Promise.resolve(envelope === undefined ? unexpected : refusal<E>(spec, answer.status, headers, envelope, header));
}

// The envelope decodeEnvelope reads from body: a string as the body's
// text, any other value as its JSON encoding.
function envelopeOf(body: unknown): ErrorEnvelope | undefined {
  const text = typeof body === "string" ? body : JSON.stringify(body);
  return text === undefined ? undefined : decodeEnvelope(new TextEncoder().encode(text));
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

// Rule 7: http when the row's union lists the code, with the spec's flags,
// refused otherwise; the envelope's retry_after_ms wins over the header.
function refusal<E extends string>(
  spec: StorableSpec,
  status: number,
  headers: Headers,
  envelope: ErrorEnvelope,
  header: number | undefined,
): Failure<E> {
  const code = envelope.code;
  const ms = envelope.retry_after_ms ?? header;
  const after = ms === undefined ? {} : { retryAfterMs: ms };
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
