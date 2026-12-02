// A recording transport with the shape the generated client imports: it
// records every EndpointSpec and its options, answers from the responder a
// test sets, and stamps a keyed call's result with its attempt.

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
export type KeyedResult<T, E extends string> = ClientResult<T, E> & { readonly attempt: Attempt };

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
  opts: KeyedRequestOpts,
): Promise<KeyedResult<T, E>>;
export function clientRequest<T, E extends string>(
  spec: EndpointSpec,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E>>;
export function clientRequest<T, E extends string>(
  spec: EndpointSpec,
  decode: Decoder<T>,
  opts?: RequestOpts,
): Promise<ClientResult<T, E>> {
  const attempt = attemptOf(opts);
  const stamp = (r: ClientResult<T, E>): ClientResult<T, E> => {
    if (attempt === undefined) {
      return r;
    }
    const keyed: KeyedResult<T, E> = { ...r, attempt };
    return keyed;
  };
  recorded.push(spec);
  recordedOpts.push(opts);
  const answer = responder(spec);
  const headers = new Headers();
  if (answer.status === 304 && spec.ifNoneMatch !== undefined) {
    return Promise.resolve(stamp(notModified(headers)));
  }
  if (answer.status >= 200 && answer.status < 300) {
    const shape = spec.answers[answer.status];
    const body = shape?.body === "bytes" ? new Blob([String(answer.body)], { type: shape.types[0] ?? "" }) : answer.body;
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
