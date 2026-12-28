import type { ErrorEnvelope } from "../envelope.js";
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
  readonly method: "GET" | "HEAD" | "POST" | "PUT" | "DELETE";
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
  /** The row's error union. */
  readonly codes: readonly string[];
  /** The codes of `codes` the catalog flags `NoEffect`. */
  readonly noEffect: readonly string[];
  /** The codes of `codes` the catalog flags `PreLookup`, set apart from `noEffect`. */
  readonly preLookup: readonly string[];
  /**
   * How a client sends the write again after a lost answer: under its key, for a Keyed row's
   * published x-idempotency, or under its tag, with the code that means done on a DELETE.
   */
  readonly replay?: { readonly windowMs: number } | { readonly tag: true; readonly gone?: string };
}

/** The transport's options for one call. */
export interface TransportOptions {
  /** The transport's own timeout. */
  readonly timeoutMs?: number;
  /** The caller's signal, aborted before the call or once the answer's headers arrived. */
  readonly abort?: "beforeSend" | "duringBody";
  /** The app's `authLostCodes`. */
  readonly authLostCodes?: readonly string[];
  /** `onWireChanged` and `onAuthLost` throw when called. */
  readonly throwingHooks?: true;
  /** The account the screen was built for. */
  readonly account?: TransportAccount;
}

/** The caller's expected account: `opts.expect`, sent as `Account-Expect`. */
export interface TransportAccount {
  /** The hint the page last received, `""` signed out; absent sends no `Account-Expect`. */
  readonly expect?: string;
}

/** The request a transport sends: its method, path and the transport's own headers. */
export interface TransportRequest {
  /** The request's method. */
  readonly method: string;
  /** The request's path. */
  readonly path: string;
  /**
   * `Content-Type`, `Wire-Version`, `If-Match`, `If-None-Match`, `Idempotency-Key` and
   * `Account-Expect` as sent; a header not listed is not sent.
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
      /** The kept answer of an earlier run under the case's key, which a server replays. */
      readonly replay?: true;
    }
  | {
      readonly kind: "refuse";
      readonly code: string;
      readonly retryAfterMs?: number;
      readonly upstream?: ErrorEnvelope["upstream"];
      readonly detail?: ErrorEnvelope["detail"];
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
  | (TransportFailure & {
      readonly ok: false;
      /**
       * Whether the write may have run all the same: `false` on a read, where nothing was sent,
       * and on a refusal whose code is flagged `NoEffect`, but for `idempotency_in_flight`.
       */
      readonly mayHaveRun: boolean;
    });

/** What a failed call came back with, by its `failure`. */
export type TransportFailure =
  | {
      readonly failure: "http";
      readonly status: number;
      readonly code: string;
      readonly noEffect: boolean;
      readonly preLookup: boolean;
      readonly retryAfterMs?: number;
      readonly upstream?: ErrorEnvelope["upstream"];
      readonly detail?: ErrorEnvelope["detail"];
    }
  | {
      readonly failure: "refused";
      readonly status: number;
      readonly code: string;
      readonly retryAfterMs?: number;
    }
  | {
      readonly failure: "unexpected" | "truncated";
      readonly status: number;
      readonly retryAfterMs?: number;
    }
  | { readonly failure: "decode"; readonly status: number }
  | {
      readonly failure: "network" | "timeout" | "cancelled";
      readonly status: 0;
      readonly sent: boolean;
    }
  | { readonly failure: "invalid"; readonly status: 0 };

/** One case: the spec and options the transport is called with, its exchanges in order, and its result. */
export interface TransportCase {
  /** The case's name, unique in the fixture. */
  readonly name: string;
  /** The spec the transport is called with. */
  readonly spec: TransportSpec;
  /** The transport's options. */
  readonly opts?: TransportOptions;
  /**
   * The key of a `Keyed` row's request, unquoted. A transport makes a random one for each call,
   * so a test puts this one in its place.
   */
  readonly key?: string;
  /** The requests the transport must send, in order; empty when it must send none. */
  readonly exchanges: readonly TransportExchange[];
  /**
   * The result the transport must give, or have before its first pause where it sends a write
   * again by itself (`RESEND_CASES` holds what it does then).
   */
  readonly want: TransportWant;
  /** How often the transport calls each hook and `console.error`; an absent count is 0. */
  readonly calls?: TransportCalls;
  /**
   * The `Account-Hint` the answer names, `null` when it names none or a malformed one; absent
   * when the case does not pin it.
   */
  readonly hint?: string | null;
}

/** The hook calls a case wants, and the throwing hooks reported with `console.error`. */
export interface TransportCalls {
  /** `onWireChanged` calls. */
  readonly onWireChanged?: number;
  /** `onAuthLost` calls. */
  readonly onAuthLost?: number;
  /** `console.error` reports. */
  readonly reported?: number;
}

/** The rows, catalog and wire version a transport's cases run against, and the cases. */
export interface TransportFixture {
  /** The `Wire-Version` writes send and answers carry. */
  readonly wireVersion: string;
  /** Each code's catalog status, remediation and flags. */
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
  /** Each code's catalog status, remediation and flags. */
  readonly errorCodes: Readonly<Record<string, ErrorCodeSpec>>;
  /**
   * The rows without their decoders, which `TRANSPORT_FIXTURE.endpoints` adds; `public` marks a
   * `Public` row, which reads no account.
   */
  readonly rows: readonly (Omit<GeneratedEndpoint<unknown>, "decode"> & {
    readonly public?: boolean;
  })[];
  /** The cases, each named once. */
  readonly cases: readonly TransportCase[];
}
