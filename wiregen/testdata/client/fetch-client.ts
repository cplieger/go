// A transport over fetch with the contract the generated client imports:
// a body goes as application/json, a write carries Wire-Version, a keyed
// call carries its attempt's Idempotency-Key and names it in its result, a 2xx is
// decoded with its status, and a non-2xx is an http failure only for an
// envelope whose code is in the row's union. It reads an answer only when it
// carries one well-formed Wire-Version, a write's equal to the bundle's
// (client-contract rule 5); every other answer is unexpected.

import { decodeEnvelope, idempotencyKeyHeader, type ErrorEnvelope } from "@cplieger/httpwire";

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
  firstSent?: SentAt;
  due?: SentAt;
  unknownSeen: boolean;
  retry: boolean;
};
export type Attempt = { readonly key: string; readonly binding: Readonly<Binding>; readonly revision: number };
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

// The attempt a result names, copied before the first await.
function attemptOf(opts: RequestOpts | undefined): Attempt | undefined {
  const s = opts?.attempt?.state;
  return s === undefined ? undefined : { key: s.key, binding: { ...s.binding }, revision: s.revision };
}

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

export function clientRequest<T, E extends string, S extends number = number>(
  spec: EndpointSpec,
  decode: Decoder<T>,
  opts: KeyedRequestOpts,
): Promise<KeyedResult<T, E, S>>;
export function clientRequest<T, E extends string, S extends number = number>(
  spec: ConditionalSpec,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E, S> | NotModified>;
export function clientRequest<T, E extends string, S extends number = number>(
  spec: EndpointSpec,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E, S>>;
export async function clientRequest<T, E extends string>(
  spec: EndpointSpec | ConditionalSpec,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E> | NotModified> {
  const attempt = attemptOf(opts);
  const r = await exchange<T, E>(spec, decode, opts);
  if (attempt === undefined) {
    return r;
  }
  const keyed: (ClientResult<T, E> | NotModified) & { readonly attempt: Attempt } = { ...r, attempt };
  return keyed;
}

async function exchange<T, E extends string>(
  spec: EndpointSpec | ConditionalSpec,
  decode: Decoder<T>,
  opts: RequestOpts | undefined,
): Promise<ClientResult<T, E> | NotModified> {
  const headers: Record<string, string> = { ...spec.headers };
  if (opts?.attempt !== undefined) {
    const key = idempotencyKeyHeader(opts.attempt.state.key);
    if (key === undefined) {
      return { ok: false, failure: "invalid", status: 0 };
    }
    headers["Idempotency-Key"] = key;
  }
  const init: RequestInit = { method: spec.method, headers };
  if (spec.body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(spec.body.value);
  }
  if (spec.method !== "GET") {
    headers["Wire-Version"] = wireVersion;
  }
  if (spec.ifNoneMatch !== undefined) {
    headers["If-None-Match"] = spec.ifNoneMatch;
  }
  if (opts?.signal !== undefined) {
    init.signal = opts.signal;
  }
  let res: Response;
  try {
    res = await send(new URL(spec.path, "http://fixture.test"), init);
  } catch {
    return { ok: false, failure: "network", status: 0 };
  }
  // Two Wire-Version fields reach a script as "a, b", which WIRE refuses.
  const wire = res.headers.get("Wire-Version");
  if (wire === null || !WIRE.test(wire)) {
    return { ok: false, failure: "unexpected", status: res.status, headers: res.headers };
  }
  if (wire !== wireVersion) {
    wireChanges.push(wire);
    if (spec.method !== "GET") {
      return { ok: false, failure: "unexpected", status: res.status, headers: res.headers };
    }
  }
  if (res.status === 304 && spec.ifNoneMatch !== undefined) {
    return { ok: true, status: 304, notModified: true, headers: res.headers };
  }
  const bytes = await res.arrayBuffer();
  const text = new TextDecoder().decode(bytes);
  if (res.ok) {
    try {
      const v =
        spec.answers[res.status]?.body === "bytes"
          ? new Blob([bytes], { type: res.headers.get("Content-Type") ?? "" })
          : text === ""
            ? undefined
            : parse(text);
      return { ok: true, status: res.status, data: decode(v, res.status), headers: res.headers };
    } catch {
      return { ok: false, failure: "decode", status: res.status, headers: res.headers };
    }
  }
  const envelope = decodeEnvelope(parse(text));
  if (envelope !== undefined && spec.codes.includes(envelope.code)) {
    return { ok: false, failure: "http", status: res.status, code: envelope.code as E, envelope, headers: res.headers };
  }
  return envelope === undefined
    ? { ok: false, failure: "decode", status: res.status, headers: res.headers }
    : { ok: false, failure: "decode", status: res.status, envelope, headers: res.headers };
}
