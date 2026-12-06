// A recording transport with the shape the generated client imports: it
// records every request it sends (a keyed call's prepared one) and its
// options, answers from the responder a test sets, and names a keyed call's
// attempt in its registered result, judging answers as fetch-client.ts
// does (client-contract rules 5 to 10). It reads an
// answer only when it carries one well-formed Wire-Version, a write's equal
// to the one it was sent under (client-contract rule 5); every other answer
// is unexpected.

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
  readonly headers?: Readonly<Record<string, string>>;
  readonly body?: { readonly kind: "json"; readonly value: unknown };
  readonly answers: Readonly<Record<S, AnswerShape>>;
  readonly ifNoneMatch?: undefined;
  readonly codes: readonly string[];
  readonly noEffect: readonly string[];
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

// The expected account and the action-state types, as client-contract's
// "The expected account" and "The action state" declare them.
export type Expect = { readonly account: string; readonly generation: number };
export type Binding = { wire: string; destination: string; operation: string; request: string };
export interface Prepared {
  readonly binding: Readonly<Binding>;
}
export type SentAt = { wallMs: number; monoMs?: number };
export type ActionState = {
  key: string;
  account: string;
  binding: Binding;
  revision: number;
  phase: "unsent" | "pending" | "waiting" | "unknown" | "done" | "notRun";
  resends: number;
  out?: "send" | "resend";
  nonce?: string;
  firstSent?: SentAt;
  due?: SentAt;
  unknownSeen: boolean;
  retry: boolean;
};
export type Attempt = {
  readonly key: string;
  readonly account: string;
  readonly binding: Readonly<Binding>;
  readonly revision: number;
  readonly nonce: string;
};
export type KeyedResult<T, E extends string, S extends number = number> = ClientResult<T, E, S> & {
  readonly attempt: Attempt;
};

export interface RequestOpts {
  readonly signal?: AbortSignal;
  readonly timeoutMs?: number;
  readonly expect?: Expect;
  readonly attempt?: { readonly state: ActionState; readonly request: Prepared };
}

type KeyedRequestOpts = RequestOpts & { readonly attempt: { readonly state: ActionState; readonly request: Prepared } };

// The request prepare built for an attempt, which a keyed call sends
// instead of the live spec (client-contract: "sends a Keyed attempt's
// Prepared request exactly as prepared").
type Saved = {
  readonly method: HttpMethod;
  readonly path: string;
  readonly headers: Readonly<Record<string, string>> | undefined;
  readonly body: string | undefined;
};

const saved = new WeakMap<Prepared, Saved>();

/** Snapshots spec for an action under the bundle version wire. */
export function prepare(spec: StorableSpec, wire: string): Promise<Prepared> {
  const req: Saved = {
    method: spec.method,
    path: spec.path,
    headers: spec.headers === undefined ? undefined : { ...spec.headers },
    body: spec.body === undefined ? undefined : JSON.stringify(spec.body.value),
  };
  const binding = Object.freeze({
    wire,
    destination: "http://fixture.test",
    operation: spec.operation,
    request: JSON.stringify([req.method, req.path, req.headers ?? null, req.body ?? null]),
  });
  const p: Prepared = Object.freeze({ binding });
  saved.set(p, req);
  return Promise.resolve(p);
}

// Each returned result's settlement fields, registered once, so a copy of a
// result names no attempt (client-contract "ClientResult").
const results = new WeakMap<object, { readonly attempt: Attempt | undefined }>();

function settle<R extends object>(r: R, attempt: Attempt | undefined): R {
  const out = attempt === undefined ? { ...r } : { ...r, attempt };
  results.set(out, Object.freeze({ attempt }));
  return out;
}

/** The attempt the transport registered for the result it returned, or undefined for any other object. */
export function outcomeOf(r: object): { readonly attempt: Attempt | undefined } | undefined {
  return results.get(r);
}

function sameBinding(a: Readonly<Binding>, b: Readonly<Binding>): boolean {
  return a.wire === b.wire && a.destination === b.destination && a.operation === b.operation && a.request === b.request;
}

// The attempt of a valid pending state, copied before the first await; any
// other state's call is an unstamped invalid.
function pendingAttempt(s: ActionState): Attempt | undefined {
  if (s.phase !== "pending" || s.out === undefined || s.nonce === undefined) {
    return undefined;
  }
  return { key: s.key, account: s.account, binding: { ...s.binding }, revision: s.revision, nonce: s.nonce };
}

// What a call sends: the prepared request of a keyed call bound to its
// state, this spec and the bundle, else the live spec; undefined is invalid.
function requestOf(
  spec: StorableSpec | undefined,
  attempt: RequestOpts["attempt"],
  wire: string,
): Saved | undefined {
  if (spec === undefined) {
    return undefined;
  }
  if (attempt === undefined) {
    try {
      const body = spec.body === undefined ? undefined : JSON.stringify(spec.body.value);
      return { method: spec.method, path: spec.path, headers: spec.headers, body };
    } catch {
      return undefined;
    }
  }
  const b = attempt.request.binding;
  if (!sameBinding(b, attempt.state.binding) || b.operation !== spec.operation || b.wire !== wire) {
    return undefined;
  }
  return saved.get(attempt.request);
}

// A conditional GET's result widens by this arm, so ClientResult leaves it
// out and every other row's result stays narrow.
export interface NotModified {
  readonly ok: true;
  readonly status: 304;
  readonly notModified: true;
  readonly headers: Headers;
}

export interface Answer {
  readonly status: number;
  readonly body?: unknown;
  // A list keeps a name given twice, as two header fields reach a script
  // combined.
  readonly headers?: readonly (readonly [string, string])[];
}

export const recorded: StorableSpec[] = [];
export const recordedOpts: (RequestOpts | undefined)[] = [];

let responder: (spec: StorableSpec) => Answer = () => ({ status: 204 });
let wireVersion = "0000000000000000";

/** The Wire-Version of each well-formed answer that differed from the bundle's, oldest first. */
export const wireChanges: string[] = [];

/** Makes version the bundle's Wire-Version, which writes must be answered under. */
export function useWire(version: string): void {
  wireVersion = version;
}

export function respondWith(fn: (spec: StorableSpec) => Answer): void {
  responder = fn;
}

/** a with the bundle's Wire-Version appended, as this API answers. */
export function marked(a: Answer): Answer {
  return { ...a, headers: [...(a.headers ?? []), ["Wire-Version", wireVersion]] };
}

/** a with Content-Type application/json, as this API answers a JSON body. */
export function json(a: Answer): Answer {
  return { ...a, headers: [...(a.headers ?? []), ["Content-Type", "application/json"]] };
}

// The media type's essence, lowercase, without parameters (RFC 9110 8.3.1).
function essence(type: string | null): string {
  return (type ?? "").split(";")[0]!.trim().toLowerCase();
}

const WIRE = /^[0-9a-f]{16}$/;
const JSON_TYPE = "application/json";

export function clientRequest<T, E extends string, S extends number = never, Sp extends EndpointSpec = EndpointSpec<S>>(
  spec: (Sp & Unerased<Sp>) | undefined,
  decode: Decoder<T>,
  opts: KeyedRequestOpts,
): Promise<KeyedResult<T, E, S | StatusOf<Sp>>>;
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
  const state = opts?.attempt?.state;
  const attempt = state === undefined ? undefined : pendingAttempt(state);
  const invalid = { ok: false, failure: "invalid", status: 0 } as const;
  if (state !== undefined && attempt === undefined) {
    return Promise.resolve(settle(invalid, undefined));
  }
  // The version a request is sent under judges its answer, whatever the
  // bundle moves to while it is out (client-contract rule 5).
  const sentWire = wireVersion;
  const req = requestOf(spec, opts?.attempt, sentWire);
  if (spec === undefined || req === undefined) {
    return Promise.resolve(settle(invalid, attempt));
  }
  const stamp = (r: ClientResult<T, E> | NotModified): ClientResult<T, E> | NotModified => settle(r, attempt);
  const sent: StorableSpec = {
    ...spec,
    path: req.path,
    headers: req.headers,
    body: req.body === undefined ? undefined : { kind: "json", value: JSON.parse(req.body) as unknown },
  };
  recorded.push(sent);
  recordedOpts.push(opts);
  // The answer is judged by what went out; the responder or the caller may
  // edit either spec meanwhile (client-contract rules 5 and 6).
  const method = req.method;
  const validator = spec.ifNoneMatch;
  const answers = spec.answers;
  const answer = responder(sent);
  const headers = new Headers();
  for (const [name, value] of answer.headers ?? []) {
    headers.append(name, value);
  }
  const wire = headers.get("Wire-Version");
  if (wire === null || !WIRE.test(wire)) {
    return Promise.resolve(stamp({ ok: false, failure: "unexpected", status: answer.status, headers }));
  }
  if (wire !== sentWire) {
    wireChanges.push(wire);
    if (!isRead(method)) {
      return Promise.resolve(stamp({ ok: false, failure: "unexpected", status: answer.status, headers }));
    }
  }
  if (answer.status === 304) {
    return Promise.resolve(
      stamp(
        validator !== undefined
          ? { ok: true, status: 304, notModified: true, headers }
          : { ok: false, failure: "decode", status: 304, headers },
      ),
    );
  }
  const type = essence(headers.get("Content-Type"));
  const decodeFailure = { ok: false, failure: "decode", status: answer.status, headers } as const;
  const shape = answer.status >= 200 && answer.status < 300 ? answers[answer.status] : undefined;
  if (shape !== undefined) {
    let body = answer.body;
    if (shape.body === "bytes") {
      if (!shape.types.some((t) => essence(t) === type)) {
        return Promise.resolve(stamp(decodeFailure));
      }
      body = new Blob(answer.body === undefined ? [] : [answer.body as BlobPart], { type: headers.get("Content-Type") ?? "" });
    } else if (shape.body === "none" ? answer.body !== undefined : type !== JSON_TYPE) {
      return Promise.resolve(stamp(decodeFailure));
    }
    try {
      return Promise.resolve(stamp({ ok: true, status: answer.status, data: decode(body, answer.status), headers }));
    } catch {
      return Promise.resolve(stamp(decodeFailure));
    }
  }
  if (answer.status < 400 || answer.status > 599) {
    return Promise.resolve(stamp(decodeFailure));
  }
  if (type !== JSON_TYPE) {
    return Promise.resolve(stamp({ ok: false, failure: "unexpected", status: answer.status, headers }));
  }
  const envelope = decodeEnvelope(answer.body);
  if (envelope === undefined) {
    return Promise.resolve(stamp({ ok: false, failure: "unexpected", status: answer.status, headers }));
  }
  return Promise.resolve(
    stamp(
      spec.codes.includes(envelope.code)
        ? { ok: false, failure: "http", status: answer.status, code: envelope.code as E, envelope, headers }
        : { ok: false, failure: "refused", status: answer.status, code: envelope.code, envelope, headers },
    ),
  );
}
