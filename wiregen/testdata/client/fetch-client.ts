// A transport over fetch with the contract the generated client imports:
// a body goes as application/json, a write carries Wire-Version, a 2xx is
// decoded with its status, and a non-2xx is an http failure only for an
// envelope whose code is in the row's union.

import { decodeEnvelope, type ErrorEnvelope } from "@cplieger/httpwire";

export type HttpMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";

export type AnswerShape =
  | { readonly body: "none" }
  | { readonly body: "json" }
  | { readonly body: "bytes"; readonly types: readonly string[] };

export interface EndpointSpec {
  readonly method: HttpMethod;
  readonly path: string;
  readonly headers?: Readonly<Record<string, string>>;
  readonly body?: { readonly kind: "json"; readonly value: unknown };
  readonly answers: Readonly<Record<number, AnswerShape>>;
  readonly ifNoneMatch?: string;
  readonly codes: readonly string[];
}

export type TransportFailure = "network" | "timeout" | "cancelled" | "invalid" | "decode";

export type ClientResult<T, E extends string> =
  | { readonly ok: true; readonly status: number; readonly data: T; readonly headers: Headers }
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

// A conditional row's generated function widens its result by this arm, so
// ClientResult leaves it out and every other row's result stays narrow.
interface NotModified {
  readonly ok: true;
  readonly status: 304;
  readonly notModified: true;
  readonly headers: Headers;
}

function notModified<T, E extends string>(headers: Headers): ClientResult<T, E> {
  const arm: NotModified = { ok: true, status: 304, notModified: true, headers };
  return arm as unknown as ClientResult<T, E>;
}

let send: typeof fetch = globalThis.fetch;
let wireVersion = "";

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

export async function clientRequest<T, E extends string>(
  spec: EndpointSpec,
  decode: Decoder<T>,
  opts?: { readonly signal?: AbortSignal; readonly timeoutMs?: number },
): Promise<ClientResult<T, E>> {
  const headers: Record<string, string> = { ...spec.headers };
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
  if (res.status === 304 && spec.ifNoneMatch !== undefined) {
    return notModified(res.headers);
  }
  const text = await res.text();
  if (res.ok) {
    try {
      const v = spec.answers[res.status]?.body === "bytes" ? new Blob([text]) : text === "" ? undefined : parse(text);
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
