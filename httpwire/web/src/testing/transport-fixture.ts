import { createFakeServer, type GeneratedEndpoint } from "./fake.js";
import type {
  TransportAnswer,
  TransportCase,
  TransportFixture,
  TransportRequest,
  TransportSpec,
} from "./transport.js";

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

const READ_CODES = ["not_found", "rate_limited"];
const SAVE_CODES = [
  "bad_body",
  "if_match_invalid",
  "if_match_required",
  "not_found",
  "stale_version",
  "wire_mismatch",
];
const REGISTER_CODES = [
  "bad_body",
  "idempotency_in_flight",
  "idempotency_key_invalid",
  "idempotency_key_required",
  "idempotency_key_reused",
  "wire_mismatch",
];
const WAIT_CODES = ["held_limit"];

const endpoints: Readonly<Record<string, GeneratedEndpoint<unknown>>> = {
  "notes.read": {
    name: "notes.read",
    method: "GET",
    path: "/api/notes/{id}",
    decode: decodeNote,
    codes: READ_CODES,
    statuses: [200],
  },
  "notes.save": {
    name: "notes.save",
    method: "PUT",
    path: "/api/notes/{id}",
    decode: decodeNote,
    codes: SAVE_CODES,
    statuses: [200],
  },
  "users.register": {
    name: "users.register",
    method: "POST",
    path: "/api/users",
    decode: decodeUser,
    codes: REGISTER_CODES,
    statuses: [201, 200],
  },
  "events.wait": {
    name: "events.wait",
    method: "GET",
    path: "/api/events/wait",
    decode: decodeNudge,
    codes: WAIT_CODES,
    statuses: [200, 204],
  },
};

const WIRE = "0123456789abcdef";
const KEY = "00000000-0000-4000-8000-000000000000";
const TAG = '"0123456789abcdef.7"';
const NONE = { query: [], headers: [] };

// Each spec's noEffect and preLookup are the catalog's NoEffect and PreLookup flags of its codes.
const readSpec: TransportSpec = {
  method: "GET",
  path: "/api/notes/n1",
  operation: "notes.read",
  route: "GET /api/notes/{id}",
  answers: { 200: { body: "json" } },
  declared: NONE,
  codes: READ_CODES,
  noEffect: ["rate_limited"],
  preLookup: ["rate_limited"],
};

const saveSpec = (text: string): TransportSpec => ({
  method: "PUT",
  path: "/api/notes/n1",
  operation: "notes.save",
  route: "PUT /api/notes/{id}",
  headers: { "If-Match": TAG },
  body: { kind: "json", value: { text } },
  answers: { 200: { body: "json" } },
  declared: NONE,
  codes: SAVE_CODES,
  noEffect: ["bad_body", "if_match_invalid", "if_match_required", "stale_version", "wire_mismatch"],
  preLookup: ["bad_body", "if_match_invalid", "if_match_required", "wire_mismatch"],
});

const registerSpec: TransportSpec = {
  method: "POST",
  path: "/api/users",
  operation: "users.register",
  route: "POST /api/users",
  body: { kind: "json", value: { name: "ada" } },
  answers: { 201: { body: "json" }, 200: { body: "json" } },
  declared: NONE,
  codes: REGISTER_CODES,
  noEffect: REGISTER_CODES,
  preLookup: ["bad_body", "idempotency_key_invalid", "idempotency_key_required", "wire_mismatch"],
  replay: { windowMs: 90_000 },
};

const waitSpec: TransportSpec = {
  method: "GET",
  path: "/api/events/wait",
  operation: "events.wait",
  route: "GET /api/events/wait",
  answers: { 200: { body: "json" }, 204: { body: "none" } },
  declared: NONE,
  codes: WAIT_CODES,
  noEffect: WAIT_CODES,
  preLookup: WAIT_CODES,
};

const readRequest: TransportRequest = { method: "GET", path: "/api/notes/n1", headers: {} };
const saveRequest: TransportRequest = {
  method: "PUT",
  path: "/api/notes/n1",
  headers: { "Content-Type": "application/json", "If-Match": TAG, "Wire-Version": WIRE },
};
const registerRequest: TransportRequest = {
  method: "POST",
  path: "/api/users",
  headers: {
    "Content-Type": "application/json",
    "Idempotency-Key": `"${KEY}"`,
    "Wire-Version": WIRE,
  },
};
const waitRequest: TransportRequest = { method: "GET", path: "/api/events/wait", headers: {} };

const NOTE = { id: "n1", text: "first", tag: "0123456789abcdef.7" };
const JSON_HEADERS = {
  "Content-Type": "application/json",
  "Wire-Version": WIRE,
  "X-Request-Id": "req-1",
};

/**
 * The shared contract cases of a transport, over four rows: a read whose tag a save sends as
 * `If-Match`, a `Keyed` 201-or-200 write, and a held 200-or-204 read. httpwire's Go test holds
 * every header they send to its parse and every flag to its catalog.
 */
export const TRANSPORT_FIXTURE: TransportFixture = {
  wireVersion: WIRE,
  errorCodes: {
    bad_body: {
      status: 400,
      remediation: "Fix the request body as the fields describe, then resend it.",
    },
    held_limit: {
      status: 429,
      remediation: "Wait for an open request or stream to end, then retry.",
    },
    idempotency_in_flight: {
      status: 409,
      remediation:
        "Wait, then resend with the same Idempotency-Key to get the first request's answer.",
    },
    idempotency_key_invalid: {
      status: 400,
      remediation: 'Send the key as a quoted string: Idempotency-Key: "<key>".',
    },
    idempotency_key_required: {
      status: 400,
      remediation: 'Resend with an Idempotency-Key header: Idempotency-Key: "<key>".',
    },
    idempotency_key_reused: {
      status: 422,
      remediation:
        "This key was used for a different request. Correct the request and resend it under its own key, or use a new key only for a different action.",
    },
    if_match_invalid: {
      status: 400,
      remediation: "Send If-Match as the quoted tag a read of the row returned.",
    },
    if_match_required: {
      status: 428,
      remediation: "Read the row, then resend with If-Match set to the tag the read returned.",
    },
    not_found: { status: 404, remediation: "Check the path; nothing is served at it." },
    rate_limited: { status: 429, remediation: "Wait for the Retry-After delay, then retry." },
    stale_version: {
      status: 412,
      remediation: "Read the row again, reapply the change, and resend with the new tag.",
    },
    wire_mismatch: {
      status: 409,
      remediation: "Reload the client: the server's API changed since it loaded.",
    },
  },
  endpoints,
  cases: [
    {
      name: "read answers the tag a save sends",
      spec: readSpec,
      exchanges: [{ request: readRequest, answer: { kind: "answer", status: 200, data: NOTE } }],
      want: { ok: true, status: 200, data: NOTE },
    },
    {
      name: "save sends the read's tag as If-Match",
      spec: saveSpec("second"),
      exchanges: [
        {
          request: saveRequest,
          answer: {
            kind: "answer",
            status: 200,
            data: { id: "n1", text: "second", tag: "0123456789abcdef.8" },
          },
        },
      ],
      want: {
        ok: true,
        status: 200,
        data: { id: "n1", text: "second", tag: "0123456789abcdef.8" },
      },
    },
    {
      name: "save over a newer tag is stale",
      spec: saveSpec("third"),
      exchanges: [{ request: saveRequest, answer: { kind: "refuse", code: "stale_version" } }],
      want: {
        ok: false,
        failure: "http",
        status: 412,
        code: "stale_version",
        noEffect: true,
        preLookup: false,
      },
    },
    {
      name: "register first run answers 201",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: { kind: "answer", status: 201, data: { id: "u1", name: "ada" } },
        },
      ],
      want: { ok: true, status: 201, data: { id: "u1", name: "ada" } },
    },
    {
      name: "register resent with its key replays 200",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: { kind: "answer", status: 200, data: { id: "u1", name: "ada" } },
        },
      ],
      want: { ok: true, status: 200, data: { id: "u1", name: "ada" } },
    },
    {
      name: "register while its first run is in flight",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: { kind: "refuse", code: "idempotency_in_flight", retryAfterMs: 1000 },
        },
      ],
      want: {
        ok: false,
        failure: "http",
        status: 409,
        code: "idempotency_in_flight",
        noEffect: true,
        preLookup: false,
        retryAfterMs: 1000,
      },
    },
    {
      name: "register refused with a code outside its union is refused",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: {
            kind: "raw",
            status: 412,
            headers: JSON_HEADERS,
            body: '{"code":"stale_version","message":"stale version","remediation":"Read the row again, reapply the change, and resend with the new tag.","request_id":"req-1"}',
          },
        },
      ],
      want: { ok: false, failure: "refused", status: 412, code: "stale_version" },
    },
    {
      name: "held wait answers 200 with a body",
      spec: waitSpec,
      exchanges: [
        { request: waitRequest, answer: { kind: "answer", status: 200, data: { kind: "jobs" } } },
      ],
      want: { ok: true, status: 200, data: { kind: "jobs" } },
    },
    {
      name: "held wait answers 204 with none",
      spec: waitSpec,
      exchanges: [{ request: waitRequest, answer: { kind: "answer", status: 204 } }],
      want: { ok: true, status: 204 },
    },
    {
      name: "held wait answering an undeclared 202 is decode",
      spec: waitSpec,
      exchanges: [
        {
          request: waitRequest,
          answer: { kind: "raw", status: 202, headers: JSON_HEADERS, body: '{"kind":"jobs"}' },
        },
      ],
      want: { ok: false, failure: "decode", status: 202 },
    },
    {
      name: "read refused with a body that is no envelope is unexpected",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 500,
            headers: { ...JSON_HEADERS, "Content-Type": "text/plain; charset=utf-8" },
            body: "oops",
          },
        },
      ],
      want: { ok: false, failure: "unexpected", status: 500 },
    },
    {
      name: "register answering an undeclared 202 is decode",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: {
            kind: "raw",
            status: 202,
            headers: JSON_HEADERS,
            body: '{"id":"u1","name":"ada"}',
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 202 },
    },
    {
      name: "read answering a note with no tag is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 200,
            headers: JSON_HEADERS,
            body: '{"id":"n1","text":"first"}',
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "read with no answer is network, sent",
      spec: readSpec,
      exchanges: [{ request: readRequest, answer: { kind: "network" } }],
      want: { ok: false, failure: "network", status: 0, sent: true },
    },
    {
      name: "read redirected is unexpected at status 0",
      spec: readSpec,
      exchanges: [{ request: readRequest, answer: { kind: "opaqueRedirect" } }],
      want: { ok: false, failure: "unexpected", status: 0 },
    },
    {
      name: "read cut after its headers is truncated",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "cutAfter",
            bytes: 8,
            status: 200,
            headers: JSON_HEADERS,
            body: JSON.stringify(NOTE),
          },
        },
      ],
      want: { ok: false, failure: "truncated", status: 200 },
    },
    {
      name: "read answered after its timeout is timeout, sent",
      spec: readSpec,
      opts: { timeoutMs: 20 },
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "delay",
            ms: 10_000,
            answer: { kind: "answer", status: 200, data: NOTE },
          },
        },
      ],
      want: { ok: false, failure: "timeout", status: 0, sent: true },
    },
    {
      name: "read cancelled before it is sent is cancelled, not sent",
      spec: readSpec,
      opts: { abort: "beforeSend" },
      exchanges: [],
      want: { ok: false, failure: "cancelled", status: 0, sent: false },
    },
    {
      name: "read cancelled during its body is cancelled, sent",
      spec: readSpec,
      opts: { abort: "duringBody" },
      exchanges: [{ request: readRequest, answer: { kind: "answer", status: 200, data: NOTE } }],
      want: { ok: false, failure: "cancelled", status: 0, sent: true },
    },
  ] satisfies readonly TransportCase[],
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
function guarded(res: Response, signal: AbortSignal, cut?: number): Response {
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

function opaqueRedirect(): Response {
  const res = Response.error();
  Object.defineProperty(res, "type", { value: "opaqueredirect" });
  return res;
}

/**
 * A `fetch` that answers one case of `TRANSPORT_FIXTURE`, the case's exchanges in order, and
 * records what the transport sent. A request the next exchange does not name, or one past the
 * last, rejects and is reported through `reportError`, as the fake server does.
 */
export function serveTransportCase(c: TransportCase): ServedCase {
  const fixture = TRANSPORT_FIXTURE;
  const ep = fixture.endpoints[c.spec.operation];
  if (ep === undefined) {
    throw new Error(`transport fixture: ${c.name} names no row ${c.spec.operation}`);
  }
  const sent: Request[] = [];
  const answer = (a: TransportAnswer, req: Request): Promise<Response> => {
    switch (a.kind) {
      case "answer": {
        const fake = createFakeServer(fixture);
        fake.answer(ep, a.data, { status: a.status, ...(a.headers ? { headers: a.headers } : {}) });
        return fake.fetch(req).then((res) => guarded(res, req.signal));
      }
      case "refuse": {
        const fake = createFakeServer(fixture);
        fake.refuse(
          ep,
          a.code,
          a.retryAfterMs === undefined ? {} : { retryAfterMs: a.retryAfterMs },
        );
        return fake.fetch(req).then((res) => guarded(res, req.signal));
      }
      case "raw":
        return Promise.resolve(
          guarded(new Response(a.body, { status: a.status, headers: a.headers }), req.signal),
        );
      case "cutAfter":
        return Promise.resolve(
          guarded(
            new Response(a.body, { status: a.status, headers: a.headers }),
            req.signal,
            a.bytes,
          ),
        );
      case "network":
        return Promise.reject(new TypeError("transport fixture: no answer"));
      case "opaqueRedirect":
        return Promise.resolve(opaqueRedirect());
      case "delay":
        return new Promise((resolve, reject) => {
          const timer = setTimeout(() => {
            resolve(answer(a.answer, req));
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
    if (req.signal.aborted) {
      return Promise.reject(aborted(req.signal));
    }
    return answer(x.answer, req);
  };
  return { fetch: served, sent };
}
