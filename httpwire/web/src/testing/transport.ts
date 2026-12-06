import type { ErrorCodeSpec, GeneratedEndpoint, GeneratedEndpoints } from "./fake.js";

/** What a declared success status's body is: none, JSON, or bytes of one of `types`. */
export type TransportAnswerShape =
  | { readonly body: "none" }
  | { readonly body: "json" }
  | { readonly body: "bytes"; readonly types: readonly string[] };

/** A request body by kind; a bytes body's value is its text. */
export type TransportBody =
  | { readonly kind: "json"; readonly value: unknown }
  | { readonly kind: "bytes"; readonly value: string; readonly type: string };

/** The client contract's `EndpointSpec` in JSON form: what a generated function hands the transport. */
export interface TransportSpec {
  /** The request's method. */
  readonly method: "GET" | "HEAD" | "POST" | "PUT" | "PATCH" | "DELETE";
  /** Prefix and row path, arguments encoded: a path on the page's origin. */
  readonly path: string;
  /** The row's operationId, also its name in the fixture's `endpoints`. */
  readonly operation: string;
  /** The operation's method and path pattern, as `POST /api/users`. */
  readonly route: string;
  /** Row headers and If-Match, already formatted. */
  readonly headers?: Readonly<Record<string, string>>;
  /** The request body. */
  readonly body?: TransportBody;
  /** Each declared success status and its body's shape. */
  readonly answers: Readonly<Record<number, TransportAnswerShape>>;
  /** On a request whose answer can set or clear the session. */
  readonly setsAccount?: true;
  /** A `Public` conditional GET's validator, sent as If-None-Match. */
  readonly ifNoneMatch?: string;
  /** The query parameter and header names the row declares. */
  readonly declared: { readonly query: readonly string[]; readonly headers: readonly string[] };
  /** The row's error union. */
  readonly codes: readonly string[];
  /** The codes of `codes` the catalog flags `NoEffect`. */
  readonly noEffect: readonly string[];
  /** The codes of `noEffect` the catalog flags `PreLookup`. */
  readonly preLookup: readonly string[];
  /** A Keyed row's published x-idempotency. */
  readonly replay?: { readonly windowMs: number; readonly result?: string };
}

/** The transport's options for one call. */
export interface TransportOptions {
  /** The transport's own timeout. */
  readonly timeoutMs?: number;
  /** The caller's signal, aborted before the call or once the answer's headers arrived. */
  readonly abort?: "beforeSend" | "duringBody";
  /** A Keyed attempt's key, sent as `Idempotency-Key`. */
  readonly key?: string;
  /** The app's `authLostCodes`. */
  readonly authLostCodes?: readonly string[];
  /** `onWireChanged`, `onAuthLost` and `onAccountChanged` throw when called. */
  readonly throwingHooks?: true;
  /** The realm's account mode; absent is a `none` realm without a credential. */
  readonly account?: TransportSession | TransportNone;
}

/**
 * What a `none` realm's `credential()` answers: a namespaced principal (`<issuer>:<id>`, the
 * issuer holding no `:`) and its `Authorization` value, `null`, or a throw.
 */
export type TransportCredential =
  { readonly principal: string; readonly authorization: string } | { readonly throws: true } | null;

/**
 * A `none` realm with a `credential()`: its answer at send, the principal the call's expectation
 * captured at intent, and `then`, its answer once the request's answer or failure arrives.
 */
export interface TransportNone {
  /** The realm's mode. */
  readonly mode: "none";
  /** What `credential()` answers at send. */
  readonly credential: TransportCredential;
  /** The principal captured at intent; absent on a read, which captures the one at send. */
  readonly expect?: string;
  /** What `credential()` answers after send; absent when unchanged. */
  readonly then?: TransportCredential;
}

/** An account and its generation: the document's `D` and `G`, or a request's expectation. */
export interface TransportAccount {
  /** A hint, `""` signed out, or `"unknown"` before the first answer naming one. */
  readonly account: string;
  /** The generation. */
  readonly generation: number;
}

/**
 * A `session` realm: `D` and `G` when the request is sent (`"unknown"` at 0 when absent), the
 * call's `opts.expect`, and `then`, `D` and `G` when the answer arrives, where another request's
 * answer or a restore moved them while this one was in flight.
 */
export interface TransportSession {
  /** The realm's mode. */
  readonly mode: "session";
  /** The document's account `D` when the request is sent. */
  readonly account?: string;
  /** The document's generation `G` when the request is sent. */
  readonly generation?: number;
  /** The call's `opts.expect`, captured at intent. */
  readonly expect?: TransportAccount;
  /** `D` and `G` when the answer arrives. */
  readonly then?: TransportAccount;
}

/** The request a transport sends: its method, path and the transport's own headers. */
export interface TransportRequest {
  /** The request's method. */
  readonly method: string;
  /** The request's path. */
  readonly path: string;
  /**
   * `Content-Type`, `Wire-Version`, `If-Match`, `If-None-Match`, `Idempotency-Key`,
   * `Account-Expect` and `Authorization` as sent; a header not listed is not sent.
   */
  readonly headers: Readonly<Record<string, string>>;
}

/**
 * What the server does with a request. `answer` and `refuse` go through the decoder-checked fake,
 * then `headers` over its own (null removes one); `raw` is written as is, `base64` as its bytes;
 * `network` rejects as `fetch` does; `opaqueRedirect` is what `redirect: "manual"` shows script;
 * `cutAfter` fails the read after `bytes` bytes, or with `stall` waits for the signal; `delay`
 * answers after `ms` unless the signal aborts first. Every body fails once the signal aborts.
 */
export type TransportAnswer =
  | {
      readonly kind: "answer";
      readonly status: number;
      readonly data?: unknown;
      readonly headers?: Readonly<Record<string, string | null>>;
      /** On a `setsAccount` row, the account the answer leaves signed in, `""` signed out. */
      readonly accountHint?: string;
    }
  | {
      readonly kind: "refuse";
      readonly code: string;
      readonly retryAfterMs?: number;
      readonly headers?: Readonly<Record<string, string | null>>;
    }
  | {
      readonly kind: "raw";
      readonly status: number;
      readonly headers: Readonly<Record<string, string>>;
      readonly body: string;
      readonly base64?: true;
    }
  | { readonly kind: "network" }
  | { readonly kind: "opaqueRedirect" }
  | {
      readonly kind: "cutAfter";
      readonly bytes: number;
      readonly status: number;
      readonly headers: Readonly<Record<string, string>>;
      readonly body: string;
      readonly stall?: true;
    }
  | { readonly kind: "delay"; readonly ms: number; readonly answer: TransportAnswer };

/** One request the transport must send, and the server's answer to it. */
export interface TransportExchange {
  /** The request, as sent. */
  readonly request: TransportRequest;
  /** The server's session hint for this request; absent or `""` signed out. */
  readonly account?: string;
  /** What the server does with it. */
  readonly answer: TransportAnswer;
}

/**
 * The result the transport must give: a `ClientResult` arm or `notModified`, without its
 * `Headers` and envelope. A bytes success's `data` is the body's text.
 */
export type TransportWant =
  | { readonly ok: true; readonly status: number; readonly data?: unknown }
  | { readonly ok: true; readonly status: 304; readonly notModified: true }
  | {
      readonly ok: false;
      readonly failure: "http";
      readonly status: number;
      readonly code: string;
      readonly noEffect: boolean;
      readonly preLookup: boolean;
      readonly retryAfterMs?: number;
    }
  | {
      readonly ok: false;
      readonly failure: "refused";
      readonly status: number;
      readonly code: string;
      readonly retryAfterMs?: number;
    }
  | {
      readonly ok: false;
      readonly failure: "unexpected" | "truncated";
      readonly status: number;
      readonly retryAfterMs?: number;
    }
  | { readonly ok: false; readonly failure: "decode"; readonly status: number }
  | {
      readonly ok: false;
      readonly failure: "network" | "timeout" | "cancelled";
      readonly status: 0;
      readonly sent: boolean;
    }
  | {
      readonly ok: false;
      readonly failure: "superseded";
      readonly status: number;
      readonly sent: boolean;
      readonly otherAccount: boolean;
    }
  | { readonly ok: false; readonly failure: "invalid"; readonly status: 0 };

/** One case: the spec and options the transport is called with, its exchanges in order, and its result. */
export interface TransportCase {
  /** The case's name, unique in the fixture. */
  readonly name: string;
  /** The spec the transport is called with. */
  readonly spec: TransportSpec;
  /** The transport's options. */
  readonly opts?: TransportOptions;
  /** The requests the transport must send, in order; empty when it must send none. */
  readonly exchanges: readonly TransportExchange[];
  /** The result the transport must give. */
  readonly want: TransportWant;
  /** How often the transport calls each hook and `console.error`; an absent count is 0. */
  readonly calls?: TransportCalls;
  /** In a `session` realm, `D` and `G` once the result is delivered; absent when the answer moved neither. */
  readonly account?: TransportAccount;
}

/** The hook calls a case wants, and the throwing hooks reported with `console.error`. */
export interface TransportCalls {
  /** `onWireChanged` calls. */
  readonly onWireChanged?: number;
  /** `onAuthLost` calls. */
  readonly onAuthLost?: number;
  /** `onAccountChanged` calls. */
  readonly onAccountChanged?: number;
  /** `console.error` reports. */
  readonly reported?: number;
}

/** The rows, catalog and wire version a transport's cases run against, and the cases. */
export interface TransportFixture {
  /** The `Wire-Version` writes send and answers carry. */
  readonly wireVersion: string;
  /** Each code's catalog status and remediation. */
  readonly errorCodes: Readonly<Record<string, ErrorCodeSpec>>;
  /** The rows, as a generated client's `ENDPOINTS`. */
  readonly endpoints: GeneratedEndpoints;
  /** The cases, each named once. */
  readonly cases: readonly TransportCase[];
}

/** `testdata/transport.json` with its parameterized cases expanded, as `TRANSPORT_FIXTURE` is built from it. */
export interface TransportSource {
  /** The `Wire-Version` writes send and answers carry. */
  readonly wireVersion: string;
  /** Each code's catalog status and remediation. */
  readonly errorCodes: Readonly<Record<string, ErrorCodeSpec>>;
  /** The rows without their decoders, which `TRANSPORT_FIXTURE.endpoints` adds. */
  readonly rows: readonly Omit<GeneratedEndpoint<unknown>, "decode">[];
  /** The cases, each named once. */
  readonly cases: readonly TransportCase[];
}
