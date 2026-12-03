// A recording transport with the shape the generated client imports: it
// records every request it sends (a keyed call's prepared one) and its
// options, answers from the responder a test sets, and names a keyed call's
// attempt in its registered result. It reads an
// answer only when it carries one well-formed Wire-Version, a write's equal
// to the bundle's (client-contract rule 5); every other answer is unexpected.

export type HttpMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";

export type AnswerShape =
  | { readonly body: "none" }
  | { readonly body: "json" }
  | { readonly body: "bytes"; readonly types: readonly string[] };

export interface EndpointSpec {
  readonly method: HttpMethod;
  readonly path: string;
  readonly operation: string;
  readonly headers?: Readonly<Record<string, string>>;
  readonly body?: { readonly kind: "json"; readonly value: unknown };
  readonly answers: Readonly<Record<number, AnswerShape>>;
  readonly ifNoneMatch?: undefined;
  readonly codes: readonly string[];
  readonly noEffect: readonly string[];
}

// A conditional GET's spec: only a request sent with If-None-Match may be
// answered NotModified, so only this spec's result type holds that arm.
export type ConditionalSpec = Omit<EndpointSpec, "method" | "ifNoneMatch"> & {
  readonly method: "GET";
  readonly ifNoneMatch?: string;
};

export interface ErrorEnvelope {
  readonly code: string;
  readonly message: string;
  readonly remediation: string;
  readonly request_id: string;
}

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
export function prepare(spec: EndpointSpec | ConditionalSpec, wire: string): Promise<Prepared> {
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
  spec: EndpointSpec | ConditionalSpec | undefined,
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
  // Absent: the answer carries only the bundle's Wire-Version. A list keeps
  // a name given twice, as two header fields reach a script combined.
  readonly headers?: readonly (readonly [string, string])[];
}

export const recorded: (EndpointSpec | ConditionalSpec)[] = [];
export const recordedOpts: (RequestOpts | undefined)[] = [];

let responder: (spec: EndpointSpec | ConditionalSpec) => Answer = () => ({ status: 204 });
let wireVersion = "0000000000000000";

/** The Wire-Version of each well-formed answer that differed from the bundle's, oldest first. */
export const wireChanges: string[] = [];

/** Makes version the bundle's Wire-Version, which writes must be answered under. */
export function useWire(version: string): void {
  wireVersion = version;
}

export function respondWith(fn: (spec: EndpointSpec | ConditionalSpec) => Answer): void {
  responder = fn;
}

function envelopeOf(v: unknown): ErrorEnvelope | undefined {
  const o = v as Partial<Record<keyof ErrorEnvelope, unknown>> | undefined;
  return typeof o?.code === "string" &&
    typeof o.message === "string" &&
    typeof o.remediation === "string" &&
    typeof o.request_id === "string"
    ? (o as ErrorEnvelope)
    : undefined;
}

const WIRE = /^[0-9a-f]{16}$/;

export function clientRequest<T, E extends string, S extends number = number>(
  spec: EndpointSpec | undefined,
  decode: Decoder<T>,
  opts: KeyedRequestOpts,
): Promise<KeyedResult<T, E, S>>;
export function clientRequest<T, E extends string, S extends number = number>(
  spec: ConditionalSpec | undefined,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E, S> | NotModified>;
export function clientRequest<T, E extends string, S extends number = number>(
  spec: EndpointSpec | undefined,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E, S>>;
export function clientRequest<T, E extends string>(
  spec: EndpointSpec | ConditionalSpec | undefined,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E> | NotModified> {
  const state = opts?.attempt?.state;
  const attempt = state === undefined ? undefined : pendingAttempt(state);
  const invalid = { ok: false, failure: "invalid", status: 0 } as const;
  if (state !== undefined && attempt === undefined) {
    return Promise.resolve(settle(invalid, undefined));
  }
  const req = requestOf(spec, opts?.attempt, wireVersion);
  if (spec === undefined || req === undefined) {
    return Promise.resolve(settle(invalid, attempt));
  }
  const stamp = (r: ClientResult<T, E> | NotModified): ClientResult<T, E> | NotModified => settle(r, attempt);
  const sent: EndpointSpec | ConditionalSpec = {
    ...spec,
    path: req.path,
    headers: req.headers,
    body: req.body === undefined ? undefined : { kind: "json", value: JSON.parse(req.body) as unknown },
  };
  recorded.push(sent);
  recordedOpts.push(opts);
  const answer = responder(sent);
  const headers = new Headers();
  for (const [name, value] of answer.headers ?? [["Wire-Version", wireVersion]]) {
    headers.append(name, value);
  }
  const wire = headers.get("Wire-Version");
  if (wire === null || !WIRE.test(wire)) {
    return Promise.resolve(stamp({ ok: false, failure: "unexpected", status: answer.status, headers }));
  }
  if (wire !== wireVersion) {
    wireChanges.push(wire);
    if (spec.method !== "GET") {
      return Promise.resolve(stamp({ ok: false, failure: "unexpected", status: answer.status, headers }));
    }
  }
  if (answer.status === 304 && spec.ifNoneMatch !== undefined) {
    return Promise.resolve(stamp({ ok: true, status: 304, notModified: true, headers }));
  }
  if (answer.status >= 200 && answer.status < 300) {
    const shape = spec.answers[answer.status];
    const type = headers.get("Content-Type") ?? (shape?.body === "bytes" ? shape.types[0] : undefined) ?? "";
    const body = shape?.body === "bytes" ? new Blob([answer.body as BlobPart], { type }) : answer.body;
    try {
      return Promise.resolve(stamp({ ok: true, status: answer.status, data: decode(body, answer.status), headers }));
    } catch {
      return Promise.resolve(stamp({ ok: false, failure: "decode", status: answer.status, headers }));
    }
  }
  const envelope = envelopeOf(answer.body);
  if (envelope !== undefined && spec.codes.includes(envelope.code)) {
    return Promise.resolve(
      stamp({ ok: false, failure: "http", status: answer.status, code: envelope.code as E, envelope, headers }),
    );
  }
  return Promise.resolve(stamp({ ok: false, failure: "decode", status: answer.status, envelope, headers }));
}
