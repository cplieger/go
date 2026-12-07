// A transport over fetch with the contract the generated client imports:
// a write carries Wire-Version, a Keyed call sends opts.key as its
// Idempotency-Key and opts.expect goes as Account-Expect (client-contract
// rule 1). An answer counts only under one well-formed
// Wire-Version, a write's the one it was sent under (rule 5); then a
// declared 2xx of its media type is decoded, and a JSON 4xx or 5xx envelope
// is http or refused by the row's union (client-contract rules 6 to 10).

import { decodeEnvelope, type ErrorEnvelope } from "@cplieger/httpwire";

export type HttpMethod = "GET" | "HEAD" | "POST" | "PUT" | "PATCH" | "DELETE";

// GET and HEAD are reads; every other method writes (client-contract rule 5).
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
  readonly replay?: { readonly windowMs: number };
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

export type TransportFailure = "network" | "timeout" | "cancelled" | "invalid" | "decode" | "unexpected";

export type ClientResult<T, E extends string, S extends number = number> =
  | { readonly ok: true; readonly status: S; readonly data: T; readonly headers: Headers }
  | {
      readonly ok: false;
      readonly failure: "http";
      readonly status: number;
      readonly code: E;
      readonly envelope: ErrorEnvelope;
      readonly headers: Headers;
    }
  | {
      readonly ok: false;
      readonly failure: "refused";
      readonly status: number;
      readonly code: string;
      readonly envelope: ErrorEnvelope;
      readonly headers: Headers;
    }
  | {
      readonly ok: false;
      readonly failure: TransportFailure;
      readonly status: number;
      readonly envelope?: ErrorEnvelope;
      readonly headers?: Headers;
    };

export type Decoder<T> = (v: unknown, status: number) => T;

export interface RequestOpts {
  readonly signal?: AbortSignal;
  readonly timeoutMs?: number;
  readonly key?: string;
  readonly expect?: string;
}

// A Keyed request's key, sent as an sf-string (client-contract rule 1, the
// replay-record note's "The refusals").
const KEY = /^[A-Za-z0-9_-]{22,255}$/;

// The sf-string of v (RFC 9651 section 3.3.3), undefined when it holds a
// character outside printable ASCII.
function sfString(v: string): string | undefined {
  return /^[\x20-\x7e]*$/.test(v) ? `"${v.replace(/[\\"]/g, "\\$&")}"` : undefined;
}

// The page's origin, which every spec's path resolves against.
const ORIGIN = "http://fixture.test";

const ROUTE = /^([A-Z]+) (\/\S*)$/;

// Whether spec's method and path, as URL parsing resolves it (dot segments
// included, WHATWG URL's path state), match its route: a HEAD its GET row's,
// each {name} one non-empty segment, a path on the page's origin without
// userinfo (client-contract rule 1).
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

// What a call sends from the live spec and its options, or undefined for
// one rule 1 makes invalid: a method and path off the spec's route, a body
// that does not serialize, a Keyed spec without a well-formed key, a key on
// any other spec, replay beside setsAccount or a bytes body, an expect no
// sf-string holds.
function requestOf(spec: StorableSpec | undefined, opts: RequestOpts | undefined): Sent | undefined {
  if (spec === undefined || (spec.replay === undefined) !== (opts?.key === undefined) || !onRoute(spec)) {
    return undefined;
  }
  if (spec.replay !== undefined && (spec.setsAccount !== undefined || spec.body?.kind === "bytes")) {
    return undefined;
  }
  const headers: Record<string, string> = { ...spec.headers };
  if (opts?.key !== undefined) {
    if (!KEY.test(opts.key)) {
      return undefined;
    }
    headers["Idempotency-Key"] = `"${opts.key}"`;
  }
  if (opts?.expect !== undefined) {
    const expect = sfString(opts.expect);
    if (expect === undefined) {
      return undefined;
    }
    headers["Account-Expect"] = expect;
  }
  if (spec.body?.kind === "bytes") {
    return { method: spec.method, path: spec.path, headers, body: { data: spec.body.value, type: spec.body.type } };
  }
  try {
    // JSON.stringify answers undefined for a value JSON cannot hold, such as undefined itself.
    const data = spec.body === undefined ? undefined : (JSON.stringify(spec.body.value) as string | undefined);
    return { method: spec.method, path: spec.path, headers, body: data === undefined ? undefined : { data, type: JSON_TYPE } };
  } catch {
    return undefined;
  }
}

type Sent = {
  readonly method: HttpMethod;
  readonly path: string;
  readonly headers: Record<string, string>;
  readonly body: { readonly data: string | Blob; readonly type: string } | undefined;
};

// A conditional GET's result widens by this arm, so ClientResult leaves it
// out and every other row's result stays narrow.
export interface NotModified {
  readonly ok: true;
  readonly status: 304;
  readonly notModified: true;
  readonly headers: Headers;
}

let send: typeof fetch = globalThis.fetch;
let wireVersion = "";

/** The Wire-Version of each well-formed answer that differed from the bundle's, oldest first. */
export const wireChanges: string[] = [];

const WIRE = /^[0-9a-f]{16}$/;
const JSON_TYPE = "application/json";

/** Sends every later request through f, writes carrying version. */
export function useFetch(f: typeof fetch, version: string): void {
  send = f;
  wireVersion = version;
}

function parse(text: string): unknown {
  try {
    return JSON.parse(text) as unknown;
  } catch {
    return undefined;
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
    return { ok: false, failure: "invalid", status: 0 };
  }
  // The version a request is sent under judges its answer, whatever the
  // bundle moves to while it is out (client-contract rule 5).
  return exchange<T, E>(spec, req, wireVersion, decode, opts);
}

// The media type's essence, lowercase, without parameters (RFC 9110 8.3.1).
function essence(type: string | null): string {
  return (type ?? "").split(";")[0]!.trim().toLowerCase();
}

async function exchange<T, E extends string>(
  spec: StorableSpec,
  req: Sent,
  sentWire: string,
  decode: Decoder<T>,
  opts: RequestOpts | undefined,
): Promise<ClientResult<T, E> | NotModified> {
  const headers = req.headers;
  // The answer is judged by what went out; a caller may edit the spec while
  // the request is outstanding (client-contract rules 5 and 6).
  const method = req.method;
  const validator = spec.ifNoneMatch;
  const answers = spec.answers;
  const init: RequestInit = { method, headers };
  if (req.body !== undefined) {
    headers["Content-Type"] = req.body.type;
    init.body = req.body.data;
  }
  if (!isRead(method)) {
    headers["Wire-Version"] = sentWire;
  }
  if (validator !== undefined) {
    headers["If-None-Match"] = validator;
  }
  if (opts?.signal !== undefined) {
    init.signal = opts.signal;
  }
  let res: Response;
  try {
    res = await send(new URL(req.path, ORIGIN), init);
  } catch {
    return { ok: false, failure: "network", status: 0 };
  }
  // Two Wire-Version fields reach a script as "a, b", which WIRE refuses.
  const wire = res.headers.get("Wire-Version");
  if (wire === null || !WIRE.test(wire)) {
    return { ok: false, failure: "unexpected", status: res.status, headers: res.headers };
  }
  if (wire !== sentWire) {
    wireChanges.push(wire);
    if (!isRead(method)) {
      return { ok: false, failure: "unexpected", status: res.status, headers: res.headers };
    }
  }
  if (res.status === 304) {
    return validator !== undefined
      ? { ok: true, status: 304, notModified: true, headers: res.headers }
      : { ok: false, failure: "decode", status: 304, headers: res.headers };
  }
  const type = essence(res.headers.get("Content-Type"));
  const decodeFailure = { ok: false, failure: "decode", status: res.status, headers: res.headers } as const;
  const shape = res.ok ? answers[res.status] : undefined;
  if (shape?.body === "bytes") {
    const blob = await res.blob();
    if (!shape.types.some((t) => essence(t) === type)) {
      return decodeFailure;
    }
    try {
      return { ok: true, status: res.status, data: decode(blob, res.status), headers: res.headers };
    } catch {
      return decodeFailure;
    }
  }
  const text = new TextDecoder().decode(await res.arrayBuffer());
  if (shape !== undefined) {
    if (shape.body === "none" ? text !== "" : type !== JSON_TYPE) {
      return decodeFailure;
    }
    try {
      const v = shape.body === "none" ? undefined : parse(text);
      return { ok: true, status: res.status, data: decode(v, res.status), headers: res.headers };
    } catch {
      return decodeFailure;
    }
  }
  if (res.status < 400 || res.status > 599) {
    return decodeFailure;
  }
  if (type !== JSON_TYPE) {
    return { ok: false, failure: "unexpected", status: res.status, headers: res.headers };
  }
  const envelope = decodeEnvelope(parse(text));
  if (envelope === undefined) {
    return { ok: false, failure: "unexpected", status: res.status, headers: res.headers };
  }
  return spec.codes.includes(envelope.code)
    ? { ok: false, failure: "http", status: res.status, code: envelope.code as E, envelope, headers: res.headers }
    : { ok: false, failure: "refused", status: res.status, code: envelope.code, envelope, headers: res.headers };
}
