/** Public types for @cplieger/reactive/fetch. No imports, no runtime behavior. */

/** HTTP verbs the wrapper speaks. A GET or HEAD request sends no body. */
export type HttpMethod = "GET" | "HEAD" | "POST" | "PUT" | "PATCH" | "DELETE" | "OPTIONS";

/**
 * A runtime validator for a 2xx response body: returns the typed value or
 * THROWS on a mismatch. Ships no combinators — each consumer supplies its own
 * validators (hand-written, zod, valibot, …).
 */
export type Decoder<T> = (value: unknown) => T;

/** What a request does on a 301, 302, 303, 307 or 308. Unset is `"follow"`.
 *  `"error"` refuses the redirect without contacting its target; it fails
 *  with status 0 and code `"redirect"`. It reaches `fetch` as
 *  `RequestInit.redirect` `"manual"`, so the guarantee holds only where the
 *  transport and any service worker honour that mode: an XMLHttpRequest
 *  polyfill such as whatwg-fetch does not, and a service worker may rebuild
 *  the request. */
export type RedirectMode = "follow" | "error";

/** Configuration for a fetch instance. Captured immutably by
 *  {@link createFetch} (shallow-copied and frozen at construction); a changed
 *  backend produces a new instance. */
export interface FetchConfig {
  /** Prepended to relative paths, minus one trailing `/`. With it set,
   *  an absolute (`https://…`) or protocol-relative (`//host`) path stays a
   *  path segment and cannot override the origin. With it UNSET, `path` goes
   *  to `fetch()` verbatim, so the caller owns the full URL and must never
   *  pass untrusted input as the whole path. */
  baseUrl?: string;
  /** `RequestInit.credentials` mode applied to every request (e.g. `"include"`
   *  for cookies). */
  credentials?: RequestCredentials;
  /** The redirect mode of every request a request's own `redirect` does not
   *  set. See {@link RedirectMode}. */
  redirect?: RedirectMode;
  /** Custom fetch implementation. Useful for SSR (isomorphic fetch) or tests.
   *  Returns the `Response` it got, or its `clone()`: a built object loses
   *  the `"opaqueredirect"` type a refused redirect is recognised by. */
  fetchFn?: typeof fetch;
  /** Inject headers on every request, once its options and own `headers` pass
   *  their checks and its body is prepared. Mutate the provided instance and/or
   *  return a replacement, which wins wholesale; the request sends a copy, so
   *  the headers the library sets after the hook never reach an object the hook
   *  keeps. A result carrying `Wire-Version`, `Wire-Passive` or `Account-Expect`
   *  is an `"invalid"` failure. May be async: read late-bound state (a token set
   *  after boot) from inside the hook rather than reconfiguring the instance. */
  prepareHeaders?: (headers: Headers) => Headers | undefined | Promise<Headers | undefined>;
  /** Optional cap on the response body size in bytes. Unset or `Infinity`
   *  means unlimited. When set, a larger body is rejected instead of buffered.
   *  `NaN` or a negative number is rejected by {@link createFetch} with a
   *  `TypeError`. */
  maxResponseBytes?: number;
  /** Observes every failure this instance returns, `decode` included, after
   *  its `code` is lifted and before the caller receives the same `ApiErr`
   *  object. Its return value is ignored and the promise is not awaited; a
   *  throw or a rejection is logged with `console.error` and swallowed, so it
   *  can never replace or delay the caller's failure. */
  onError?: (err: ApiErr, req: FailedRequest) => void | Promise<void>;
  /** The API's `WIRE_VERSION`, such as `3.4`; {@link createFetch}
   *  throws on any other shape. Every request but GET and HEAD
   *  sends it as `Wire-Version`, and an answer counts as this API's only with
   *  one well-formed `Wire-Version`, on a write one that serves this one: the
   *  same first number, and the second not lower. Any other answer
   *  fails with code `"unexpected"`. */
  wireVersion?: string;
  /** Called once per instance for each version an answer carries that does not
   *  serve {@link wireVersion}: the page is older than the server, or the
   *  server went back. A throw is logged with
   *  `console.error`. */
  onWireChanged?: (wireVersion: string) => void;
  /** Called with a failure's lifted code when {@link authLostCodes} lists it.
   *  A throw is logged with `console.error`. */
  onAuthLost?: (code: string) => void;
  /** The codes that mean the session is gone (access's `AUTH_LOST_CODES`).
   *  Copied at {@link createFetch}. */
  authLostCodes?: readonly string[];
}

/** The request an {@link FetchConfig.onError} failure belongs to. */
export interface FailedRequest {
  readonly method: HttpMethod;
  /** The path as the caller passed it, before the `baseUrl` join. */
  readonly path: string;
}

/** Successful result envelope. */
export interface ApiOk<T> {
  readonly ok: true;
  readonly status: number;
  /** The decoded / parsed response body, or a `Blob` under `as: "blob"`.
   *  `undefined` for a 204 or an empty body read as JSON; the null-collapsing helpers
   *  turn that into `null`. */
  readonly data: T;
  /** Response headers. Always present: a success envelope exists only once a
   *  real HTTP response was received. */
  readonly headers: Headers;
}

/** Failure result envelope. Never thrown — always returned by `requestRaw`. */
export interface ApiErr {
  readonly ok: false;
  /** HTTP status, or 0 for a network / timeout / cancelled / invalid /
   *  redirect failure. */
  readonly status: number;
  /** On a network, timeout or cancelled failure: whether `fetch` was called,
   *  so a write may have run. Absent on every other failure. */
  readonly sent?: boolean;
  /** Human-readable message. */
  readonly error: string;
  /** An error envelope's `message`, set when the body has a string `code` and `message`: developer
   *  text for logs and the console, never shown by default, as the UI words each `code` itself.
   *  Server-controlled, like `error`. */
  readonly serverMessage?: string;
  /** Machine code: `"network"` | `"timeout"` | `"cancelled"` | `"decode"` |
   *  `"invalid"` | `"redirect"` | `"unexpected"`, or a code lifted from the
   *  server's error body, which can spoof a reserved one. Disambiguate by
   *  `status` and `body`, never by `code` alone: reserved codes carry
   *  `status === 0`, except `"decode"` its real 2xx status and `"unexpected"`
   *  (an answer not from {@link FetchConfig.wireVersion}'s API, or an error
   *  answer from it that is not an httpwire error envelope) its real status
   *  with no `body`; a lifted code always the real non-2xx status. */
  readonly code?: string;
  /** Set on an error answer `fetch` reached by following a redirect: it answers
   *  another request, after this one may have run. */
  readonly redirected?: true;
  /** Lifted from the error body's `request_id` / `requestId`, when present. */
  readonly requestId?: string;
  /** The parsed JSON body of the failed response, present when a real HTTP
   *  response carried parseable JSON (any shape). Absent on network / timeout
   *  / cancelled / invalid / redirect failures and on non-JSON / empty bodies.
   *
   *  SECURITY: server-controlled content, same trust level as `error` —
   *  validate the shape before reading fields, and render any text from it
   *  via textContent, never innerHTML. */
  readonly body?: unknown;
  /** Response headers, present only when an HTTP response was actually
   *  received (a non-2xx error, or a 2xx whose body failed decoding). Absent
   *  on network / timeout / cancelled / invalid / redirect failures, the rule that
   *  makes {@link ApiOk.headers} always present. */
  readonly headers?: Headers;
}

/** Discriminated union returned by `requestRaw` and the `*Raw` verb helpers. */
export type ApiResult<T> = ApiOk<T> | ApiErr;

/** The options every request takes, whatever its 2xx body is read as. */
interface RequestOptionsBase {
  /** JSON-encoded and sent on a request other than GET or HEAD unless it is
   *  `null` or `undefined`, so a JSON `null` body is never sent. Ignored on
   *  GET and HEAD. */
  body?: unknown;
  /** Pre-encoded request body for requests other than GET or HEAD, sent as-is with NO JSON
   *  encoding and NO automatic Content-Type — the caller owns the type via
   *  `headers`. Mutually exclusive with `body` (both set is a client-side
   *  `"invalid"` failure). */
  rawBody?: BodyInit;
  /** Caller cancellation signal, composed with the request timeout. */
  signal?: AbortSignal;
  /** Per-request headers, merged before the global `prepareHeaders` hook. One named
   *  `Wire-Version`, `Wire-Passive` or `Account-Expect`, which the library sets, is an
   *  `"invalid"` failure. */
  headers?: Record<string, string> | Headers;
  /** Overrides the default request timeout (`API_TIMEOUT_MS`) for this request. */
  timeoutMs?: number;
  /** Overrides {@link FetchConfig.redirect} for this request. */
  redirect?: RedirectMode;
  /** The account hint the page last received, unquoted as `accountHintOf`
   *  reads it, `""` signed out, sent as `Account-Expect` in RFC 9651 String
   *  form. Outside printable ASCII it is an `"invalid"` failure and nothing is sent. */
  expect?: string;
  /** Sent with `keepalive`, so the request still reaches the server after the page closes, such as
   *  a last report as it unloads. The body may be at most 64 KiB (65,536 bytes), the browsers'
   *  limit: a larger body, a `ReadableStream`, or a value other than `true` is an `"invalid"`
   *  failure and nothing is sent. The browser counts every keepalive body still in flight against
   *  the limit, and fails a request past it as `"network"` with `sent: true`. */
  keepalive?: true;
  /** Sent as `Wire-Passive: ?1` on a GET or HEAD: the mark for a read the page starts on its own, such as
   *  a feed's re-read, which a server tracking activity does not count. On a write, or as a value
   *  other than `true`, it is an `"invalid"` failure and nothing is sent. Read only as an own
   *  property. */
  passive?: true;
}

/** Options for a request whose 2xx body is read as JSON, the default. */
export interface RequestOptions<T = unknown> extends RequestOptionsBase {
  as?: "json";
  /** Optional runtime validation applied to a 2xx body. */
  decoder?: Decoder<T>;
  /** Skip reading a 2xx response body entirely: resolves ok with
   *  `data: undefined` and any `decoder` is not invoked. Non-2xx error bodies
   *  are still parsed. For endpoints whose success body is irrelevant or
   *  non-JSON. */
  ignoreBody?: boolean;
}

/** Options for a request whose 2xx body, a 204 included, is read whole as a
 *  `Blob` under `maxResponseBytes`. Its `type` is the response's
 *  `Content-Type`, lowercased, or empty when there is none or it holds a
 *  character outside printable ASCII. A non-2xx body is still read as JSON. */
export interface BlobRequestOptions extends RequestOptionsBase {
  as: "blob";
  decoder?: never;
  ignoreBody?: never;
}

/** What the one request implementation accepts behind the overloads.
 *  @internal */
export type AnyRequestOptions<T = unknown> = RequestOptions<T> | BlobRequestOptions;

/** Admits only `Blob` itself as a Blob read's `T`: a subtype such as `File`
 *  would claim fields the read never sets. */
type ExactlyBlob<T> = [Blob] extends [T] ? unknown : never;

/** The non-throwing request core: always resolves to an {@link ApiResult},
 *  never throws. */
export interface RequestRawFn {
  <T>(method: HttpMethod, path: string, opts?: RequestOptions<T>): Promise<ApiResult<T>>;
  <T extends Blob = Blob>(
    method: HttpMethod,
    path: string,
    opts: BlobRequestOptions & ExactlyBlob<T>,
  ): Promise<ApiResult<T>>;
}

/** The null-collapsing request: the decoded body, or `null` on any error or
 *  empty JSON body. */
export interface RequestFn {
  <T>(method: HttpMethod, path: string, opts?: RequestOptions<T>): Promise<T | null>;
  <T extends Blob = Blob>(
    method: HttpMethod,
    path: string,
    opts: BlobRequestOptions & ExactlyBlob<T>,
  ): Promise<T | null>;
}

/** A GET or DELETE helper returning the data or `null`. */
export interface ReadVerb {
  <T>(path: string, opts?: RequestOptions<T>): Promise<T | null>;
  <T extends Blob = Blob>(
    path: string,
    opts: BlobRequestOptions & ExactlyBlob<T>,
  ): Promise<T | null>;
}

/** A GET or DELETE helper returning the full {@link ApiResult}. */
export interface ReadVerbRaw {
  <T>(path: string, opts?: RequestOptions<T>): Promise<ApiResult<T>>;
  <T extends Blob = Blob>(
    path: string,
    opts: BlobRequestOptions & ExactlyBlob<T>,
  ): Promise<ApiResult<T>>;
}

/** A helper sending a JSON body and returning the data or `null`. */
export interface WriteVerb {
  <T>(path: string, body?: unknown, opts?: RequestOptions<T>): Promise<T | null>;
  <T extends Blob = Blob>(
    path: string,
    body: unknown,
    opts: BlobRequestOptions & ExactlyBlob<T>,
  ): Promise<T | null>;
}

/** A helper sending a JSON body and returning the full {@link ApiResult}. */
export interface WriteVerbRaw {
  <T>(path: string, body?: unknown, opts?: RequestOptions<T>): Promise<ApiResult<T>>;
  <T extends Blob = Blob>(
    path: string,
    body: unknown,
    opts: BlobRequestOptions & ExactlyBlob<T>,
  ): Promise<ApiResult<T>>;
}
