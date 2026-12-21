import { createFakeServer, type GeneratedEndpoint, type GeneratedEndpoints } from "./fake.js";
import { TRANSPORT_SOURCE } from "./transport-cases.js";
import type { TransportAnswer, TransportCase, TransportFixture } from "./transport.js";

// The rows' decoders, written as the generated client writes them: required members checked,
// and a row with several success statuses switching on the status.
function record(v: unknown): Readonly<Record<string, unknown>> {
  if (typeof v !== "object" || v === null) {
    throw new TypeError("not an object");
  }
  return v as Readonly<Record<string, unknown>>;
}

function text(o: Readonly<Record<string, unknown>>, name: string): string {
  const v = o[name];
  if (typeof v !== "string") {
    throw new TypeError(`${name} is not a string`);
  }
  return v;
}

interface Note {
  readonly id: string;
  readonly text: string;
  readonly tag: string;
}

function decodeNote(v: unknown): Note {
  const o = record(v);
  return { id: text(o, "id"), text: text(o, "text"), tag: text(o, "tag") };
}

interface User {
  readonly id: string;
  readonly name: string;
}

function decodeUser(v: unknown, status: number): User {
  if (status !== 201 && status !== 200) {
    throw new TypeError(`users.register declares no status ${String(status)}`);
  }
  const o = record(v);
  return { id: text(o, "id"), name: text(o, "name") };
}

interface Nudge {
  readonly kind: string;
}

function decodeNudge(v: unknown, status: number): Nudge | undefined {
  if (status === 204) {
    return undefined;
  }
  if (status !== 200) {
    throw new TypeError(`events.wait declares no status ${String(status)}`);
  }
  return { kind: text(record(v), "kind") };
}

interface Session {
  readonly hint: string;
}

function decodeSession(v: unknown): Session {
  return { hint: text(record(v), "hint") };
}

function decodeFile(v: unknown): Blob {
  if (!(v instanceof Blob)) {
    throw new TypeError("not a Blob");
  }
  return v;
}

const decoders: Readonly<Record<string, GeneratedEndpoint<unknown>["decode"]>> = {
  "notes.get": decodeNote,
  "notes.save": decodeNote,
  "users.register": decodeUser,
  "events.wait": decodeNudge,
  "files.get": decodeFile,
  "session.change": decodeSession,
};

function endpoints(): GeneratedEndpoints {
  const out: Record<string, GeneratedEndpoint<unknown>> = {};
  for (const row of TRANSPORT_SOURCE.rows) {
    const decode = decoders[row.name];
    if (decode === undefined) {
      throw new Error(`transport fixture: row ${row.name} has no decoder`);
    }
    const { public: _public, ...ep } = row;
    out[row.name] = { ...ep, decode };
  }
  return out;
}

/**
 * The shared contract cases of a transport, over six rows: a read whose tag a save sends as
 * `If-Match`, a `Keyed` 201-or-200 write, a held 200-or-204 read, a text download and a
 * `setsAccount` sign-in. httpwire's Go test holds every header they send to its parse and every
 * flag to its catalog.
 */
export const TRANSPORT_FIXTURE: TransportFixture = {
  wireVersion: TRANSPORT_SOURCE.wireVersion,
  errorCodes: TRANSPORT_SOURCE.errorCodes,
  endpoints: endpoints(),
  cases: TRANSPORT_SOURCE.cases,
};

/** The `fetch` that serves one case, and the requests the transport sent through it. */
export interface ServedCase {
  /** The `fetch` to hand the transport under test. */
  readonly fetch: typeof fetch;
  /** Each request the transport sent, unread. */
  readonly sent: readonly Request[];
}

function fail(message: string): Promise<never> {
  const err = new Error(`transport fixture: ${message}`);
  (globalThis as { readonly reportError?: (e: unknown) => void }).reportError?.(err);
  return Promise.reject(err);
}

function aborted(signal: AbortSignal): Error {
  const r: unknown = signal.reason;
  return r instanceof Error ? r : new DOMException("The operation was aborted.", "AbortError");
}

// A body read lazily, so a read after the request signal aborts fails as `fetch`'s does
// (Fetch standard, "abort the fetch() call") even when the whole body was already written.
function guarded(res: Response, signal: AbortSignal, cut?: number, stall?: true): Response {
  const src = res.body;
  if (src === null) {
    return res;
  }
  const reader = src.getReader();
  let left = cut ?? Number.POSITIVE_INFINITY;
  const body = new ReadableStream<Uint8Array>(
    {
      start(ctl) {
        signal.addEventListener("abort", () => {
          ctl.error(aborted(signal));
        });
      },
      async pull(ctl) {
        if (signal.aborted) {
          ctl.error(aborted(signal));
          return;
        }
        if (left === 0 && stall === true) {
          return new Promise<void>((resolve) => {
            signal.addEventListener("abort", () => {
              resolve();
            });
          });
        }
        if (left === 0) {
          ctl.error(new TypeError("transport fixture: body cut"));
          return;
        }
        const r = await reader.read();
        if (r.done) {
          ctl.close();
          return;
        }
        const chunk = r.value.subarray(0, left);
        left -= chunk.byteLength;
        ctl.enqueue(chunk);
      },
    },
    { highWaterMark: 0 },
  );
  return new Response(body, { status: res.status, headers: res.headers });
}

// Fetch standard "null body status": a Response with one of these carries no body.
const NULL_BODY = new Set([101, 103, 204, 205, 304]);

function rawBody(a: { readonly status: number; readonly body: string; readonly base64?: true }) {
  if (a.base64 === true) {
    return Uint8Array.from(atob(a.body), (ch) => ch.charCodeAt(0));
  }
  return a.body === "" && NULL_BODY.has(a.status) ? null : a.body;
}

function withHeaders(
  res: Response,
  over: Readonly<Record<string, string | null>> | undefined,
): Response {
  if (over === undefined) {
    return res;
  }
  const h = new Headers(res.headers);
  for (const [k, v] of Object.entries(over)) {
    if (v === null) {
      h.delete(k);
    } else {
      h.set(k, v);
    }
  }
  return new Response(res.body, { status: res.status, headers: h });
}

// What the contract has every request go with.
const INIT = {
  mode: "same-origin",
  cache: "no-store",
  redirect: "manual",
  credentials: "same-origin",
} as const;

function opaqueRedirect(): Response {
  const res = Response.error();
  Object.defineProperty(res, "type", { value: "opaqueredirect" });
  return res;
}

/**
 * A `fetch` that answers one case of `TRANSPORT_FIXTURE`, the case's exchanges in order, and
 * records what the transport sent. A request off the next exchange's sequence, method or path, or
 * not sent with the contract's `mode`, `cache`, `redirect` and `credentials`, rejects, and is
 * reported through `reportError` where the runtime has one. An exchange a fake server answers
 * starts with the session its `account` sets (`TransportExchange.account`).
 */
export function serveTransportCase(c: TransportCase): ServedCase {
  const fixture = TRANSPORT_FIXTURE;
  const ep = fixture.endpoints[c.spec.operation];
  if (ep === undefined) {
    throw new Error(`transport fixture: ${c.name} names no row ${c.spec.operation}`);
  }
  const sent: Request[] = [];
  const fakeFor = (account: string | undefined) =>
    createFakeServer({
      ...fixture,
      setsCredential: ["session.change"],
      publicRows: TRANSPORT_SOURCE.rows.filter((r) => r.public === true).map((r) => r.name),
      ...(account === undefined ? {} : { account }),
    });
  const answer = (a: TransportAnswer, req: Request, account?: string): Promise<Response> => {
    switch (a.kind) {
      case "answer": {
        const fake = fakeFor(account);
        fake.answer(ep, a.data, {
          status: a.status,
          ...(a.accountHint === undefined ? {} : { accountHint: a.accountHint }),
        });
        return fake.fetch(req).then((res) => guarded(withHeaders(res, a.headers), req.signal));
      }
      case "refuse": {
        const fake = fakeFor(account);
        fake.refuse(ep, a.code, {
          ...(a.retryAfterMs === undefined ? {} : { retryAfterMs: a.retryAfterMs }),
          ...(a.upstream === undefined ? {} : { upstream: a.upstream }),
          ...(a.detail === undefined ? {} : { detail: a.detail }),
        });
        return fake.fetch(req).then((res) => guarded(withHeaders(res, a.headers), req.signal));
      }
      case "raw":
        return Promise.resolve(
          guarded(new Response(rawBody(a), { status: a.status, headers: a.headers }), req.signal),
        );
      case "cutAfter":
        return Promise.resolve(
          guarded(
            new Response(a.body, { status: a.status, headers: a.headers }),
            req.signal,
            a.bytes,
            a.stall,
          ),
        );
      case "network":
        return Promise.reject(new TypeError("transport fixture: no answer"));
      case "opaqueRedirect":
        return Promise.resolve(opaqueRedirect());
      case "delay":
        return new Promise((resolve, reject) => {
          const timer = setTimeout(() => {
            resolve(answer(a.answer, req, account));
          }, a.ms);
          req.signal.addEventListener("abort", () => {
            clearTimeout(timer);
            reject(aborted(req.signal));
          });
        });
    }
  };
  const served = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const req = new Request(input, init);
    sent.push(req.clone());
    const x = c.exchanges[sent.length - 1];
    if (x === undefined) {
      return fail(`${c.name} answers ${String(c.exchanges.length)} requests, got another`);
    }
    const path = new URL(req.url).pathname;
    if (req.method !== x.request.method || path !== x.request.path) {
      return fail(
        `${c.name} answers ${x.request.method} ${x.request.path}, got ${req.method} ${path}`,
      );
    }
    for (const [k, v] of Object.entries(INIT)) {
      const got = req[k as keyof typeof INIT];
      if (got !== v) {
        return fail(`${c.name} wants a request sent with ${k} ${v}, got ${got}`);
      }
    }
    if (req.signal.aborted) {
      return Promise.reject(aborted(req.signal));
    }
    return answer(x.answer, req, x.account);
  };
  return { fetch: served, sent };
}
