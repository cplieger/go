// A recording transport with the shape the generated client imports: it
// records every EndpointSpec and its options, and answers from the
// responder a test sets.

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

export interface ErrorEnvelope {
  readonly code: string;
  readonly message: string;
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

export interface RequestOpts {
  readonly signal?: AbortSignal;
  readonly timeoutMs?: number;
}

export interface Answer {
  readonly status: number;
  readonly body?: unknown;
}

export const recorded: EndpointSpec[] = [];
export const recordedOpts: (RequestOpts | undefined)[] = [];

let responder: (spec: EndpointSpec) => Answer = () => ({ status: 204 });

export function respondWith(fn: (spec: EndpointSpec) => Answer): void {
  responder = fn;
}

function envelopeOf(v: unknown): ErrorEnvelope | undefined {
  const o = v as { code?: unknown; message?: unknown } | undefined;
  return typeof o?.code === "string" && typeof o.message === "string"
    ? { code: o.code, message: o.message }
    : undefined;
}

export function clientRequest<T, E extends string>(
  spec: EndpointSpec,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E>> {
  recorded.push(spec);
  recordedOpts.push(opts);
  const answer = responder(spec);
  const headers = new Headers();
  if (answer.status === 304 && spec.ifNoneMatch !== undefined) {
    return Promise.resolve(notModified(headers));
  }
  if (answer.status >= 200 && answer.status < 300) {
    const shape = spec.answers[answer.status];
    const body = shape?.body === "bytes" ? new Blob([String(answer.body)], { type: shape.types[0] ?? "" }) : answer.body;
    try {
      return Promise.resolve({ ok: true, status: answer.status, data: decode(body, answer.status), headers });
    } catch {
      return Promise.resolve({ ok: false, failure: "decode", status: answer.status, headers });
    }
  }
  const envelope = envelopeOf(answer.body);
  if (envelope !== undefined && spec.codes.includes(envelope.code)) {
    return Promise.resolve({
      ok: false,
      failure: "http",
      status: answer.status,
      code: envelope.code as E,
      envelope,
      headers,
    });
  }
  return Promise.resolve({ ok: false, failure: "decode", status: answer.status, envelope, headers });
}
