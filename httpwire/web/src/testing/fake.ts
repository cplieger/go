import { decodeEnvelope, type EnvelopeField, type ErrorEnvelope } from "../envelope.js";
import { REQUEST_ID_HEADER, WIRE_VERSION_HEADER } from "../headers.js";
import { parseApiVersion } from "../version.js";

/** One row of a generated client's `ENDPOINTS`. */
export interface GeneratedEndpoint<T> {
  /** The row's name, its key in `ENDPOINTS`. */
  readonly name: string;
  /** The row's HTTP method. */
  readonly method: string;
  /** The row's pattern: literal segments, `{name}` for one segment, `{name...}` last for the rest. */
  readonly path: string;
  /** The row's generated decoder; a throw is a refusal. */
  readonly decode: (v: unknown, status: number) => T;
  /** The row's error union. */
  readonly codes: readonly string[];
  /** The row's success statuses, the primary first. */
  readonly statuses: readonly number[];
}

/** A generated client's `ENDPOINTS`, keyed by row name. */
export type GeneratedEndpoints = Readonly<Record<string, GeneratedEndpoint<unknown>>>;

// The default waits of httpwire's built-in retryable 503s and 429s, catalog.go's libraryDelays.
const DEFAULT_WAIT_MS: Readonly<Record<string, number>> = {
  store_unavailable: 5000,
  accounts_unavailable: 5000,
  sealing_key_unavailable: 5000,
  idempotency_store_full: 60000,
  held_limit: 1000,
  rate_limited: 1000,
  too_many_auth_failures: 60000,
};

/** The fields the fake reads of a generated client's `ERROR_CODES` entry. */
export interface ErrorCodeSpec {
  /** The status the catalog answers the code with. */
  readonly status: number;
  /** The catalog's remediation for the code. */
  readonly remediation: string;
  /** The code's `no_effect`: the refused request took no effect. */
  readonly noEffect: boolean;
  /** The code's `pre_lookup`: answered before any idempotency slot was read, whatever its `noEffect`. */
  readonly preLookup: boolean;
}

/** The rows a fake server answers for, and the wire version every answer carries. */
export interface FakeServerOptions {
  /** The rows the fake routes requests to. */
  readonly endpoints: GeneratedEndpoints;
  /** The `Wire-Version` every answer carries. */
  readonly wireVersion: string;
  /** Each code's status and remediation; `refuse` of a code missing here needs its own status. */
  readonly errorCodes?: Readonly<Record<string, ErrorCodeSpec>>;
  /** The account hint: absent or `""` when signed out, else a canonical 128-bit base64url hint. */
  readonly account?: string;
  /** The rows that set or clear the session, as a `SetsCredential` row does. */
  readonly setsCredential?: readonly string[];
  /**
   * The `Public` rows, which read no account: the fake checks no `Account-Expect` there and names
   * no `Account-Hint` but the one a `setsCredential` answer names.
   */
  readonly publicRows?: readonly string[];
}

/** One request the fake routed to a row. */
export interface FakeCall {
  /** The row the request was routed to. */
  readonly name: string;
  /** The request's URL. */
  readonly url: string;
  /** The request body, parsed as JSON when it is JSON; absent when the request sent none. */
  readonly body?: unknown;
}

/** The `events.stream` row's connections. */
export interface FakeStream {
  /**
   * Sends one frame to every open connection. A `changed` or `listening` frame is held to the
   * feed's frame rules first, and an `sse:` name is the hub's own; each throws, as does a push
   * with no connection open.
   */
  push(event: string, data: unknown): void;
  /** Ends every open connection. */
  close(): void;
  /** How many connections are open. */
  readonly open: number;
}

/** An answer's status (the row's primary when absent) and extra headers. */
export interface AnswerOptions {
  /** The status to answer, one of the row's success statuses. */
  readonly status?: number;
  /** Headers set on the answer, over the fake's own. */
  readonly headers?: Readonly<Record<string, string>>;
  /** Answer only a request whose path parameters hold these values. */
  readonly params?: Readonly<Record<string, string>>;
  /**
   * On a `setsCredential` row, the account the answer leaves signed in, `""` signed out; absent,
   * the session stays as it is.
   */
  readonly accountHint?: string;
}

/**
 * A refusal's status (the catalog's when absent), its envelope's optional members, and the path
 * parameters it is limited to.
 */
export interface RefuseOptions {
  /** The status to refuse with, from 400 to 599 and the catalog's when it names the code. */
  readonly status?: number;
  /** The envelope's `reason`. */
  readonly reason?: string;
  /** The envelope's `fields`. */
  readonly fields?: readonly EnvelopeField[];
  /** The envelope's `retry_after_ms`, also sent as `Retry-After` in whole seconds; 0, a negative one or none takes the code's default. */
  readonly retryAfterMs?: number;
  /** The envelope's `upstream`. */
  readonly upstream?: ErrorEnvelope["upstream"];
  /** The envelope's `detail`. */
  readonly detail?: ErrorEnvelope["detail"];
  /** The refusal's `WWW-Authenticate`; a 401 with none carries a made-up one, as no server of httpwire's sends it without. */
  readonly challenge?: string;
  /** Refuse only a request whose path parameters hold these values. */
  readonly params?: Readonly<Record<string, string>>;
}

/**
 * A fake of the server a generated client calls. Among a row's answers and refusals whose `params`
 * hold, the newest registered answers; `calls` lists each routed request in order.
 */
export interface FakeServer {
  /** The `fetch` to hand the generated client. */
  readonly fetch: typeof fetch;
  /**
   * Registers `data` as `ep`'s answer, throwing when the row declares no such status or its decoder
   * refuses what the client will read: the JSON value the fake sends, the `Blob` itself, or
   * `undefined` for a bodiless status. A `Blob` is answered as its bytes, its media type the
   * default `Content-Type` (`application/octet-stream` when it has none).
   */
  answer<T>(ep: GeneratedEndpoint<T>, data: T, o?: AnswerOptions): void;
  /** Registers a refusal of `ep` with `code`, throwing when the code is outside the row's union or its status is off the catalog. */
  refuse(ep: GeneratedEndpoint<unknown>, code: string, o?: RefuseOptions): void;
  /** The `events.stream` row's connections, throwing when the fake has no such row. */
  stream(): FakeStream;
  /** Each request routed to a row, in order. */
  readonly calls: readonly FakeCall[];
  /** The session's account hint, `""` signed out; set it to sign in or out as another tab would. */
  account: string;
}

const STREAM_ROW = "events.stream";
const FEED_VERSION = 2;
const MAX_REV = 999_999_999_999_999;
const MAX_FRAME = 64 * 1024;
const MAX_KINDS = 64;
const SOURCE = /^[a-z][a-z0-9_]{0,31}$/;
const KIND = /^[a-z0-9_]{1,32}$/;
const EPOCH = /^[0-9a-f]{32}$/;
// Statuses the Fetch standard answers with a null body.
const BODILESS = new Set([204, 205, 304]);
const ACCOUNT_EXPECT = "Account-Expect";
const ACCOUNT_HINT = "Account-Hint";
const ALLOW_METHODS = ["DELETE", "GET", "HEAD", "POST", "PUT"];

type Params = Readonly<Record<string, string>>;
type Matcher = (pathname: string) => Record<string, string> | undefined;

interface Route {
  readonly ep: GeneratedEndpoint<unknown>;
  readonly match: Matcher;
}

interface Registered {
  readonly params: Params | undefined;
  readonly respond: (requestId: string, hint: string | undefined) => Response;
}

function segment(s: string): string | undefined {
  try {
    return decodeURIComponent(s);
  } catch {
    return undefined;
  }
}

// The ServeMux pattern forms a table row may hold: `{$}` matches only the trailing slash.
function compile(path: string): { match: Matcher; literals: number } {
  const parts = path.split("/").map((p) => (p === "{$}" ? "" : p));
  const literals = parts.filter((p) => !p.startsWith("{")).length;
  const match: Matcher = (pathname) => {
    const got = pathname.split("/");
    const params: Record<string, string> = {};
    for (const [i, p] of parts.entries()) {
      if (p.startsWith("{") && p.endsWith("...}")) {
        const rest = segment(got.slice(i).join("/"));
        if (rest === undefined || i !== parts.length - 1) {
          return undefined;
        }
        params[p.slice(1, -4)] = rest;
        return params;
      }
      const g = got[i];
      if (g === undefined) {
        return undefined;
      }
      if (p.startsWith("{")) {
        const v = segment(g);
        if (v === undefined || v === "") {
          return undefined;
        }
        params[p.slice(1, -1)] = v;
      } else if (p !== g) {
        return undefined;
      }
    }
    return got.length === parts.length ? params : undefined;
  };
  return { match, literals };
}

// The hint Go's binder writes: "" signed out, else 128 bits as unpadded base64url, whose last
// character carries 2 bits and so is one of A, Q, g or w.
const HINT = /^(?:[A-Za-z0-9_-]{21}[AQgw])?$/;

function hintText(s: string): string {
  if (!HINT.test(s)) {
    throw new Error(`fake server: account hint ${JSON.stringify(s)} is not 128 bits of base64url`);
  }
  return s;
}

function sfString(s: string): string {
  return `"${s.replace(/[\\"]/g, "\\$&")}"`;
}

function parseSFString(v: string): string | undefined {
  const m = /^"((?:[\x20\x21\x23-\x5b\x5d-\x7e]|\\["\\])*)"$/.exec(v);
  return m?.[1]?.replace(/\\(["\\])/g, "$1");
}

function holds(want: Params | undefined, got: Params): boolean {
  return want === undefined || Object.entries(want).every(([k, v]) => got[k] === v);
}

function isObject(v: unknown): v is Readonly<Record<string, unknown>> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function rev(v: unknown, lo: number): boolean {
  return typeof v === "number" && Number.isInteger(v) && v >= lo && v <= MAX_REV;
}

function onlyMembers(o: Readonly<Record<string, unknown>>, names: readonly string[]): boolean {
  return Object.keys(o).every((k) => names.includes(k));
}

function checkChanged(d: unknown): string | undefined {
  if (!isObject(d) || !onlyMembers(d, ["source", "epoch", "rev", "kinds"])) {
    return "not an object of source, epoch, rev and kinds";
  }
  if (typeof d["source"] !== "string" || !SOURCE.test(d["source"])) {
    return "source outside the source grammar";
  }
  if (typeof d["epoch"] !== "string" || !EPOCH.test(d["epoch"])) {
    return "epoch not 32 lowercase hex";
  }
  if (!rev(d["rev"], 1)) {
    return `rev not an integer from 1 to ${MAX_REV}`;
  }
  const kinds = d["kinds"];
  if (!Array.isArray(kinds) || kinds.length === 0 || kinds.length > MAX_KINDS) {
    return `kinds not 1 to ${MAX_KINDS} names`;
  }
  for (const [i, k] of (kinds as readonly unknown[]).entries()) {
    if (typeof k !== "string" || !KIND.test(k)) {
      return "a kind outside the kind grammar";
    }
    const prev: unknown = kinds[i - 1];
    if (typeof prev === "string" && prev >= k) {
      return "kinds not sorted without repeats";
    }
  }
  return undefined;
}

function checkListeningSource(s: unknown, seen: Set<string>): number | string {
  if (!isObject(s) || !onlyMembers(s, ["source", "epoch", "floors"])) {
    return "a source not an object of source, epoch and floors";
  }
  if (typeof s["source"] !== "string" || !SOURCE.test(s["source"]) || seen.has(s["source"])) {
    return "a source name outside the grammar or repeated";
  }
  seen.add(s["source"]);
  if (typeof s["epoch"] !== "string" || !EPOCH.test(s["epoch"])) {
    return "an epoch not 32 lowercase hex";
  }
  const floors = s["floors"];
  if (!isObject(floors)) {
    return "floors not an object";
  }
  for (const [k, f] of Object.entries(floors)) {
    if (!KIND.test(k) || !rev(f, 1)) {
      return `a floor outside the kind grammar or 1 to ${MAX_REV}`;
    }
  }
  return Object.keys(floors).length;
}

function checkListening(d: unknown): string | undefined {
  if (!isObject(d) || !onlyMembers(d, ["feed", "wire", "sources"])) {
    return "not an object of feed, wire and sources";
  }
  if (d["feed"] !== FEED_VERSION) {
    return `feed not ${FEED_VERSION}`;
  }
  if (
    Object.hasOwn(d, "wire") &&
    (typeof d["wire"] !== "string" || parseApiVersion(d["wire"]) === undefined)
  ) {
    return "wire is no version";
  }
  const sources = d["sources"];
  if (!Array.isArray(sources)) {
    return "sources not a list";
  }
  const seen = new Set<string>();
  let kinds = 0;
  for (const s of sources as readonly unknown[]) {
    const n = checkListeningSource(s, seen);
    if (typeof n === "string") {
      return n;
    }
    kinds += n;
  }
  return kinds > MAX_KINDS ? `more than ${MAX_KINDS} kinds` : undefined;
}

function checkFrame(event: string, data: unknown): string {
  if (event === "" || /[\r\n]/.test(event) || event.startsWith("sse:")) {
    throw new TypeError(`fake stream: ${JSON.stringify(event)} is not an app or feed event name`);
  }
  const text = JSON.stringify(data) as string | undefined;
  if (text === undefined) {
    throw new TypeError(`fake stream: ${event} data is not JSON`);
  }
  if (event !== "changed" && event !== "listening") {
    return text;
  }
  const problem =
    new TextEncoder().encode(text).length > MAX_FRAME
      ? "over 64 KiB"
      : event === "changed"
        ? checkChanged(data)
        : checkListening(data);
  if (problem !== undefined) {
    throw new TypeError(`fake stream: ${event} frame breaks the feed's rules: ${problem}`);
  }
  return text;
}

interface Connection {
  readonly send: (frame: string) => void;
  readonly end: () => void;
}

function hexEpoch(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(8)), (b) =>
    b.toString(16).padStart(2, "0"),
  ).join("");
}

class Stream implements FakeStream {
  readonly #conns = new Set<Connection>();
  readonly #epoch = hexEpoch();
  #head = 0;

  get open(): number {
    return this.#conns.size;
  }

  push(event: string, data: unknown): void {
    const text = checkFrame(event, data);
    if (this.#conns.size === 0) {
      throw new Error(`fake stream: ${event} pushed with no connection open`);
    }
    // A listening frame comes from the connect hook, whose frames carry no id.
    let id = "";
    if (event !== "listening") {
      this.#head++;
      id = `id: ${this.#epoch}:${String(this.#head)}\n`;
    }
    for (const c of this.#conns) {
      c.send(`${id}event: ${event}\ndata: ${text}\n\n`);
    }
  }

  close(): void {
    for (const c of [...this.#conns]) {
      c.end();
    }
  }

  // The fake keeps no frames to replay, so only a cursor at the head resumes.
  #verdict(cursor: string | null): string {
    if (cursor === null) {
      return "fresh";
    }
    const m = /^([0-9a-f]{16}):(0|[1-9][0-9]{0,15})$/.exec(cursor);
    if (m === null) {
      return "cursor_invalid";
    }
    if (m[1] !== this.#epoch) {
      return "epoch_changed";
    }
    const offset = Number(m[2]);
    return offset > this.#head ? "gap_ahead" : offset < this.#head ? "gap_floor" : "resumed";
  }

  serve(req: Request, headers: Headers): Response {
    const verdict = this.#verdict(req.headers.get("Last-Event-ID"));
    const hello = JSON.stringify({
      wire: 1,
      epoch: this.#epoch,
      floor: "0",
      head: String(this.#head),
      resumed: verdict === "resumed",
      verdict,
      keepalive_ms: 15000,
      keepalive_event: "sse:keepalive",
    });
    const utf8 = new TextEncoder();
    let conn: Connection | undefined;
    const body = new ReadableStream<Uint8Array>({
      start: (ctl) => {
        const c: Connection = {
          send: (frame) => {
            ctl.enqueue(utf8.encode(frame));
          },
          end: () => {
            if (this.#conns.delete(c)) {
              ctl.close();
            }
          },
        };
        conn = c;
        this.#conns.add(c);
        ctl.enqueue(utf8.encode(`retry: 1500\n\nevent: sse:hello\ndata: ${hello}\n\n`));
        req.signal.addEventListener("abort", c.end);
      },
      cancel: () => {
        if (conn !== undefined) {
          this.#conns.delete(conn);
        }
      },
    });
    headers.set("Content-Type", "text/event-stream");
    return new Response(body, { status: 200, headers });
  }
}

function readBody(text: string): unknown {
  try {
    return JSON.parse(text) as unknown;
  } catch {
    return text;
  }
}

/**
 * A `fetch` that answers only what the given rows can answer: `answer` runs the row's decoder on
 * the data at the answer's status, `refuse` writes an envelope `decodeEnvelope` accepts for a code
 * of the row's union, and a request to a row with no answer, or to no row, rejects, and is
 * reported through `reportError` where the runtime has one.
 */
export function createFakeServer(o: FakeServerOptions): FakeServer {
  const routes: Route[] = Object.values(o.endpoints)
    .map((ep) => ({ ep, ...compile(ep.path) }))
    .sort((a, b) => b.literals - a.literals);
  const registered = new Map<string, Registered[]>();
  const calls: FakeCall[] = [];
  let requests = 0;
  let stream: Stream | undefined;
  let session = hintText(o.account ?? "");
  const credentialRows = new Set(o.setsCredential);
  for (const name of credentialRows) {
    if (!Object.hasOwn(o.endpoints, name)) {
      throw new Error(`fake server: setsCredential names no row ${name}`);
    }
  }
  const publicRows = new Set(o.publicRows);
  for (const name of publicRows) {
    if (!Object.hasOwn(o.endpoints, name)) {
      throw new Error(`fake server: publicRows names no row ${name}`);
    }
  }

  const own = (ep: GeneratedEndpoint<unknown>): void => {
    if (o.endpoints[ep.name] !== ep) {
      throw new Error(`fake server: ${ep.name} is not one of the fake's endpoints`);
    }
  };
  const register = (name: string, r: Registered): void => {
    registered.set(name, [r, ...(registered.get(name) ?? [])]);
  };
  // Every answer's default fields, which a test's extra headers override.
  const headers = (
    requestId: string,
    hint: string | undefined,
    extra?: Readonly<Record<string, string>>,
  ): Headers => {
    const h = new Headers({
      [WIRE_VERSION_HEADER]: o.wireVersion,
      [REQUEST_ID_HEADER]: requestId,
      "Cache-Control": "no-store",
    });
    if (hint !== undefined) {
      h.set(ACCOUNT_HINT, sfString(hint));
    }
    for (const [k, v] of Object.entries(extra ?? {})) {
      h.set(k, v);
    }
    return h;
  };
  const envelope = (
    code: string,
    status: number,
    requestId: string,
    hint: string | undefined,
    extra?: Readonly<Record<string, string>>,
  ): Response => {
    const env: ErrorEnvelope = {
      code,
      message: code,
      remediation: o.errorCodes?.[code]?.remediation ?? "",
      request_id: requestId,
    };
    const h = headers(requestId, hint, { "Content-Type": "application/json", ...extra });
    return new Response(JSON.stringify(env), { status, headers: h });
  };
  const allowed = (pathname: string): string =>
    ALLOW_METHODS.filter((m) =>
      routes.some(
        (r) =>
          r.ep.method === (m === "HEAD" ? "GET" : m) &&
          !(m === "HEAD" && credentialRows.has(r.ep.name)) &&
          r.match(pathname) !== undefined,
      ),
    ).join(", ");
  const expected = (req: Request, name: string): boolean => {
    if (publicRows.has(name)) {
      return true;
    }
    const v = req.headers.get(ACCOUNT_EXPECT);
    if (v === null) {
      const write = req.method !== "GET" && req.method !== "HEAD";
      return !write || (session === "" && !credentialRows.has(name));
    }
    return parseSFString(v) === session;
  };
  const fail = (message: string): Promise<never> => {
    const err = new Error(`fake server: ${message}`);
    (globalThis as { readonly reportError?: (e: unknown) => void }).reportError?.(err);
    return Promise.reject(err);
  };

  // net/http drops every HEAD answer's body (RFC 9110 section 9.3.2), a refusal's included.
  const fakeFetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const res = await serve(input, init);
    const method = init?.method ?? (input instanceof Request ? input.method : "GET");
    return method.toUpperCase() === "HEAD"
      ? new Response(null, { status: res.status, headers: res.headers })
      : res;
  };
  const serve = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    let route: Route | undefined;
    let params: Record<string, string> | undefined;
    for (const r of routes) {
      const method = req.method === "HEAD" ? "GET" : req.method;
      params = r.ep.method === method ? r.match(url.pathname) : undefined;
      if (params !== undefined) {
        route = r;
        break;
      }
    }
    if (route === undefined || params === undefined) {
      return fail(`${req.method} ${url.pathname} matches no row`);
    }
    const name = route.ep.name;
    requests++;
    const requestId = `fake-${String(requests)}`;
    if (req.method === "HEAD" && credentialRows.has(name)) {
      return envelope("method_not_allowed", 405, requestId, undefined, {
        Allow: allowed(url.pathname),
      });
    }
    const text = await req.text();
    calls.push(text === "" ? { name, url: req.url } : { name, url: req.url, body: readBody(text) });
    if (!expected(req, name)) {
      return envelope("account_mismatch", 409, requestId, session);
    }
    const got = params;
    const hint = publicRows.has(name) ? undefined : session;
    const hit = registered.get(name)?.find((r) => holds(r.params, got));
    if (hit !== undefined) {
      return hit.respond(requestId, hint);
    }
    if (name === STREAM_ROW && stream !== undefined) {
      return stream.serve(req, headers(requestId, hint));
    }
    return fail(`${name} has no answer for ${req.method} ${url.pathname}`);
  };

  return {
    fetch: fakeFetch,
    calls,
    get account(): string {
      return session;
    },
    set account(hint: string) {
      session = hintText(hint);
    },
    answer<T>(ep: GeneratedEndpoint<T>, data: T, a: AnswerOptions = {}): void {
      own(ep);
      const named = a.accountHint === undefined ? undefined : hintText(a.accountHint);
      if (named !== undefined && !credentialRows.has(ep.name)) {
        throw new Error(`fake server: ${ep.name} sets no credential, so names no account hint`);
      }
      const status = a.status ?? ep.statuses[0];
      if (status === undefined || !ep.statuses.includes(status)) {
        throw new Error(`fake server: ${ep.name} declares no status ${String(status)}`);
      }
      const bodiless = BODILESS.has(status);
      if (bodiless && data !== undefined) {
        throw new Error(`fake server: ${ep.name} answers ${String(status)} with no body`);
      }
      const blob = data instanceof Blob ? data : undefined;
      const text =
        bodiless || blob !== undefined ? undefined : (JSON.stringify(data) as string | undefined);
      try {
        ep.decode(blob ?? (text === undefined ? undefined : JSON.parse(text)), status);
      } catch (err) {
        throw new Error(`fake server: ${ep.name} cannot answer this data at ${String(status)}`, {
          cause: err,
        });
      }
      register(ep.name, {
        params: a.params,
        respond: (id, hint) => {
          if (named !== undefined) {
            session = named;
          }
          const h = headers(id, named ?? hint, a.headers);
          if (blob !== undefined) {
            if (!h.has("Content-Type")) {
              h.set("Content-Type", blob.type === "" ? "application/octet-stream" : blob.type);
            }
            return new Response(blob, { status, headers: h });
          }
          if (text === undefined) {
            return new Response(null, { status, headers: h });
          }
          if (!h.has("Content-Type")) {
            h.set("Content-Type", "application/json");
          }
          return new Response(text, { status, headers: h });
        },
      });
    },
    refuse(ep: GeneratedEndpoint<unknown>, code: string, r: RefuseOptions = {}): void {
      own(ep);
      if (!ep.codes.includes(code)) {
        throw new Error(`fake server: ${code} is not in ${ep.name}'s union`);
      }
      const spec =
        o.errorCodes !== undefined && Object.hasOwn(o.errorCodes, code)
          ? o.errorCodes[code]
          : undefined;
      const status = r.status ?? spec?.status;
      if (status === undefined || !Number.isInteger(status) || status < 400 || status > 599) {
        throw new Error(`fake server: ${code} needs a status from 400 to 599`);
      }
      if (spec !== undefined && spec.status !== status) {
        throw new Error(`fake server: the catalog answers ${code} as ${String(spec.status)}`);
      }
      // Catalog.WriteError writes internal_error with its fixed message and nothing else.
      const internal = code === "internal_error";
      const base = {
        code,
        message: internal ? "internal error" : code,
        remediation: spec?.remediation ?? "",
      };
      // httpwire's Catalog.WriteError writes the caller's positive wait, else the code's default.
      const fallback = Object.hasOwn(DEFAULT_WAIT_MS, code) ? DEFAULT_WAIT_MS[code] : undefined;
      const wait = r.retryAfterMs !== undefined && r.retryAfterMs > 0 ? r.retryAfterMs : fallback;
      if (status === 429 && wait === undefined) {
        throw new Error(`fake server: a 429 carries a wait: give ${code} a retryAfterMs`);
      }
      const upstream =
        r.upstream === undefined
          ? undefined
          : {
              service: r.upstream.service,
              ...(r.upstream.status === undefined ? {} : { status: r.upstream.status }),
            };
      // A snapshot, so the caller's later edits never reach an answer.
      const extra = structuredClone({
        ...(r.reason === undefined ? {} : { reason: r.reason }),
        ...(r.fields === undefined ? {} : { fields: r.fields }),
        ...(wait === undefined ? {} : { retry_after_ms: wait }),
        ...(upstream === undefined ? {} : { upstream }),
        ...(r.detail === undefined ? {} : { detail: r.detail }),
      });
      if (internal && Object.keys(extra).length > 0) {
        throw new Error("fake server: the catalog writes internal_error with no other member");
      }
      const probe = JSON.stringify({ ...base, ...extra, request_id: "fake-0" });
      if (decodeEnvelope(new TextEncoder().encode(probe)) === undefined) {
        throw new Error(`fake server: ${ep.name}'s ${code} refusal is not a valid envelope`);
      }
      const challenge = r.challenge ?? (status === 401 ? 'Cookie realm="fake"' : undefined);
      if (challenge?.trim() === "") {
        throw new Error(`fake server: ${code} has a blank challenge`);
      }
      const more = {
        // RFC 9110 section 10.2.3: delay-seconds, rounded up as the Go writer rounds.
        ...(wait === undefined ? {} : { "Retry-After": String(Math.ceil(wait / 1000)) }),
        ...(challenge === undefined ? {} : { "WWW-Authenticate": challenge }),
      };
      new Headers(more); // it throws here, and not at the request, for what no header can hold
      register(ep.name, {
        params: r.params,
        respond: (id, hint) => {
          const env: ErrorEnvelope = { ...base, request_id: id, ...extra };
          const h = headers(id, hint, { "Content-Type": "application/json", ...more });
          return new Response(JSON.stringify(env), { status, headers: h });
        },
      });
    },
    stream(): FakeStream {
      if (o.endpoints[STREAM_ROW] === undefined) {
        throw new Error(`fake server: no ${STREAM_ROW} row to stream on`);
      }
      stream ??= new Stream();
      return stream;
    },
  };
}
