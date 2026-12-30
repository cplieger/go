import { afterEach, describe, expect, it } from "vitest";
import { decodeEnvelope } from "../envelope.js";
import { createFakeServer, type GeneratedEndpoint, type RefuseOptions } from "./index.js";

const WIRE = "3.4";
const EPOCH = "0123456789abcdef0123456789abcdef";

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function row<T>(
  name: string,
  method: string,
  path: string,
  decode: (v: unknown, status: number) => T,
  statuses: readonly number[],
  codes: readonly string[] = [],
): GeneratedEndpoint<T> {
  return { name, method, path, decode, statuses, codes };
}

interface Job {
  readonly id: string;
  readonly name: string;
}
function decodeJob(v: unknown): Job {
  if (!isRecord(v) || typeof v["id"] !== "string" || typeof v["name"] !== "string") {
    throw new TypeError("not a job");
  }
  return { id: v["id"], name: v["name"] };
}

function decodeBlob(v: unknown): Blob {
  if (!(v instanceof Blob)) {
    throw new TypeError("not a Blob");
  }
  return v;
}

const jobsGet = row("jobs.get", "GET", "/api/jobs/{id}", decodeJob, [200], ["job_missing"]);
const jobsNew = row("jobs.new", "GET", "/api/jobs/new", decodeJob, [200]);
const jobsSave = row("jobs.save", "POST", "/api/jobs", decodeJob, [200], ["stale_version"]);
const jobsEdit = row("jobs.edit", "PUT", "/api/jobs/{id}", decodeJob, [200], ["bad_body"]);
const filesGet = row("files.get", "GET", "/api/files/{rest...}", (v) => v, [200]);
const coversGet = row("covers.get", "GET", "/api/covers/{id}", decodeBlob, [200]);
const home = row("home.read", "GET", "/api/{$}", (v) => v, [200]);
const wait = row(
  "events.wait",
  "GET",
  "/api/wait",
  (v, status): string | undefined => {
    if (status === 204) {
      if (v !== undefined) {
        throw new TypeError("a 204 has no body");
      }
      return undefined;
    }
    if (typeof v !== "string") {
      throw new TypeError("not an event");
    }
    return v;
  },
  [200, 204],
);
const register = row("users.register", "POST", "/api/users", decodeJob, [201, 200], ["taken"]);
const streamRow = row("events.stream", "GET", "/api/events", (v) => v, [200], ["sse_unavailable"]);

const endpoints = {
  "jobs.get": jobsGet,
  "jobs.new": jobsNew,
  "jobs.save": jobsSave,
  "jobs.edit": jobsEdit,
  "files.get": filesGet,
  "covers.get": coversGet,
  "home.read": home,
  "events.wait": wait,
  "users.register": register,
  "events.stream": streamRow,
};
const errorCodes = {
  job_missing: {
    status: 404,
    remediation: "List the jobs and pick one that exists.",
    noEffect: false,
    preLookup: false,
  },
  sse_unavailable: {
    status: 503,
    remediation: "Reconnect later.",
    noEffect: true,
    preLookup: true,
  },
};

function fake() {
  return createFakeServer({ endpoints, wireVersion: WIRE, errorCodes });
}

// Each failing request reports an error event; a test that expects one listens for it.
const reported: unknown[] = [];
const onError = (e: ErrorEvent): void => {
  reported.push(e.error);
  e.preventDefault();
};
function expectReports(): void {
  window.addEventListener("error", onError);
}
afterEach(() => {
  window.removeEventListener("error", onError);
  reported.length = 0;
});

async function json(r: Response): Promise<unknown> {
  return JSON.parse(await r.text()) as unknown;
}

describe("answer", () => {
  it("answers decoder-checked data with the wire headers", async () => {
    const f = fake();
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    const r = await f.fetch("https://x.invalid/api/jobs/a");
    expect(r.status).toBe(200);
    expect(r.headers.get("Content-Type")).toBe("application/json");
    expect(r.headers.get("Wire-Version")).toBe(WIRE);
    expect(r.headers.get("X-Request-Id")).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(await json(r)).toEqual({ id: "a", name: "Alpha" });
  });

  it("gives each answer its own request id", async () => {
    const f = fake();
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    const a = await f.fetch("https://x.invalid/api/jobs/a");
    const b = await f.fetch("https://x.invalid/api/jobs/a");
    expect(a.headers.get("X-Request-Id")).not.toBe(b.headers.get("X-Request-Id"));
  });

  it("refuses data the row's decoder refuses, naming the row", () => {
    const f = fake();
    expect(() => {
      f.answer(jobsGet, { id: "a" } as unknown as Job);
    }).toThrow(/jobs\.get/);
  });

  it("refuses data whose JSON form the decoder refuses", () => {
    const f = fake();
    const lossy = { id: "a", name: "Alpha", toJSON: () => ({ id: "a" }) };
    expect(decodeJob(lossy)).toEqual({ id: "a", name: "Alpha" });
    expect(() => {
      f.answer(jobsGet, lossy);
    }).toThrow(/jobs\.get/);
  });

  it("refuses a status the row does not declare", () => {
    const f = fake();
    expect(() => {
      f.answer(jobsGet, { id: "a", name: "Alpha" }, { status: 201 });
    }).toThrow(/jobs\.get declares no status 201/);
    expect(() => {
      f.answer(wait, "x", { status: 202 });
    }).toThrow(/events\.wait/);
  });

  it("answers a held row's 200 with a body and its 204 with none", async () => {
    const f = fake();
    f.answer(wait, "ping");
    const ok = await f.fetch("https://x.invalid/api/wait");
    expect(ok.status).toBe(200);
    expect(await json(ok)).toBe("ping");
    f.answer(wait, undefined, { status: 204 });
    const none = await f.fetch("https://x.invalid/api/wait");
    expect(none.status).toBe(204);
    expect(none.body).toBeNull();
    expect(none.headers.get("Content-Type")).toBeNull();
    expect(none.headers.get("Wire-Version")).toBe(WIRE);
  });

  it.each([
    {
      name: "a typed Blob",
      blob: new Blob([new Uint8Array([0xff, 0xd8, 0x00])], { type: "image/jpeg" }),
      type: "image/jpeg",
    },
    {
      name: "an untyped Blob",
      blob: new Blob([new Uint8Array([1, 2])]),
      type: "application/octet-stream",
    },
  ])("answers a bytes row with $name's bytes and media type", async ({ blob, type }) => {
    const f = fake();
    f.answer(coversGet, blob);
    const res = await f.fetch("https://x.invalid/api/covers/a");
    expect(res.status).toBe(200);
    expect(res.headers.get("Content-Type")).toBe(type);
    expect(new Uint8Array(await res.arrayBuffer())).toEqual(
      new Uint8Array(await blob.arrayBuffer()),
    );
  });

  it("refuses a body on a bodiless status", () => {
    const f = fake();
    expect(() => {
      f.answer(wait, "ping", { status: 204 });
    }).toThrow(/events\.wait answers 204 with no body/);
  });

  it("answers the primary status unless told another declared one", async () => {
    const f = fake();
    f.answer(register, { id: "u", name: "Ann" });
    expect((await f.fetch("https://x.invalid/api/users", { method: "POST" })).status).toBe(201);
    f.answer(register, { id: "u", name: "Ann" }, { status: 200 });
    expect((await f.fetch("https://x.invalid/api/users", { method: "POST" })).status).toBe(200);
  });

  it("sends the headers it is given, a Content-Type included", async () => {
    const f = fake();
    f.answer(
      jobsGet,
      { id: "a", name: "Alpha" },
      { headers: { ETag: '"x"', "Content-Type": "application/json; charset=utf-8" } },
    );
    const r = await f.fetch("https://x.invalid/api/jobs/a");
    expect(r.headers.get("ETag")).toBe('"x"');
    expect(r.headers.get("Content-Type")).toBe("application/json; charset=utf-8");
  });

  it("answers by path parameters, the newest registration first", async () => {
    expectReports();
    const f = fake();
    f.answer(jobsGet, { id: "a", name: "Alpha" }, { params: { id: "a" } });
    f.answer(jobsGet, { id: "b", name: "Beta" }, { params: { id: "b" } });
    expect(await json(await f.fetch("https://x.invalid/api/jobs/b"))).toEqual({
      id: "b",
      name: "Beta",
    });
    expect(await json(await f.fetch("https://x.invalid/api/jobs/a"))).toEqual({
      id: "a",
      name: "Alpha",
    });
    await expect(f.fetch("https://x.invalid/api/jobs/c")).rejects.toThrow(
      /jobs\.get has no answer/,
    );
    f.answer(jobsGet, { id: "a", name: "Again" }, { params: { id: "a" } });
    expect(await json(await f.fetch("https://x.invalid/api/jobs/a"))).toEqual({
      id: "a",
      name: "Again",
    });
  });

  it("refuses an endpoint that is not the fake's", () => {
    const f = fake();
    expect(() => {
      f.answer({ ...jobsGet }, { id: "a", name: "Alpha" });
    }).toThrow(/jobs\.get is not one of the fake's endpoints/);
  });
});

describe("refuse", () => {
  it("writes an envelope decodeEnvelope accepts, with the catalog's status and words", async () => {
    const f = fake();
    f.refuse(jobsGet, "job_missing", {
      reason: "deleted",
      fields: [{ path: "id", code: "unknown", message: "No such job." }],
      retryAfterMs: 1500,
      upstream: { service: "tracker", status: 404 },
      detail: { job: "a", attempts: [1, 2] },
    });
    const r = await f.fetch("https://x.invalid/api/jobs/a");
    expect(r.status).toBe(404);
    expect(r.headers.get("Content-Type")).toBe("application/json");
    expect(r.headers.get("Wire-Version")).toBe(WIRE);
    const bytes = await r.arrayBuffer();
    const raw = JSON.parse(new TextDecoder().decode(bytes)) as { upstream: object };
    expect(Object.keys(raw.upstream)).toEqual(["service", "status"]);
    const env = decodeEnvelope(bytes);
    expect(env).toEqual({
      code: "job_missing",
      message: "job_missing",
      remediation: "List the jobs and pick one that exists.",
      request_id: r.headers.get("X-Request-Id"),
      reason: "deleted",
      fields: [{ path: "id", code: "unknown", message: "No such job." }],
      retry_after_ms: 1500,
      upstream: { service: "tracker", status: 404 },
      detail: { job: "a", attempts: [1, 2] },
    });
  });

  // httpwire's catalog gives its built-in retryable 503s and 429s a default wait (catalog.go
  // libraryDelays), which a caller's positive wait replaces, as Catalog.WriteError writes it.
  it.each([
    {
      name: "store_unavailable with no wait",
      code: "store_unavailable",
      status: 503,
      o: {},
      ms: 5000,
    },
    {
      name: "store_unavailable with its own wait",
      code: "store_unavailable",
      status: 503,
      o: { retryAfterMs: 1000 },
      ms: 1000,
    },
    { name: "accounts_unavailable", code: "accounts_unavailable", status: 503, o: {}, ms: 5000 },
    {
      name: "sealing_key_unavailable",
      code: "sealing_key_unavailable",
      status: 503,
      o: {},
      ms: 5000,
    },
    {
      name: "idempotency_store_full",
      code: "idempotency_store_full",
      status: 503,
      o: { retryAfterMs: 0 },
      ms: 60000,
    },
    { name: "held_limit", code: "held_limit", status: 429, o: {}, ms: 1000 },
    { name: "rate_limited", code: "rate_limited", status: 429, o: {}, ms: 1000 },
    {
      name: "too_many_auth_failures",
      code: "too_many_auth_failures",
      status: 429,
      o: {},
      ms: 60000,
    },
    {
      name: "rate_limited with its own wait",
      code: "rate_limited",
      status: 429,
      o: { retryAfterMs: 7000 },
      ms: 7000,
    },
  ])("$name carries its wait", async ({ code, status, o, ms }) => {
    const outage = row("store.read", "GET", "/api/store", (v) => v, [200], [code]);
    const f = createFakeServer({ endpoints: { "store.read": outage }, wireVersion: WIRE });
    f.refuse(outage, code, { status, ...o });
    const r = await f.fetch("https://x.invalid/api/store");
    expect(r.headers.get("Retry-After")).toBe(String(ms / 1000));
    expect(decodeEnvelope(await r.arrayBuffer())?.retry_after_ms).toBe(ms);
  });

  // httpwire's Catalog.WriteError: Retry-After is retry_after_ms in whole seconds rounded up
  // (RFC 9110 section 10.2.3), and a zero wait, like none, writes neither.
  it.each([
    { name: "a wait under a second is one second", ms: 1, header: "1" },
    { name: "a whole number of seconds is kept", ms: 2000, header: "2" },
    { name: "a part second rounds up", ms: 1500, header: "2" },
    { name: "a zero wait writes neither", ms: 0, header: null },
    { name: "no wait writes neither", ms: undefined, header: null },
  ])("$name", async ({ ms, header }) => {
    const f = fake();
    f.refuse(jobsGet, "job_missing", ms === undefined ? {} : { retryAfterMs: ms });
    const r = await f.fetch("https://x.invalid/api/jobs/a");
    expect(r.headers.get("Retry-After")).toBe(header);
    expect(decodeEnvelope(await r.arrayBuffer())?.retry_after_ms).toBe(
      header === null ? undefined : ms,
    );
  });

  it("refuses a code outside the row's union, naming the row", () => {
    const f = fake();
    expect(() => {
      f.refuse(jobsGet, "taken");
    }).toThrow(/taken is not in jobs\.get's union/);
  });

  it("needs a status for a code the catalog lacks, and holds the catalog's", async () => {
    const f = fake();
    expect(() => {
      f.refuse(jobsSave, "stale_version");
    }).toThrow(/stale_version needs a status/);
    expect(() => {
      f.refuse(jobsSave, "stale_version", { status: 200 });
    }).toThrow(/stale_version needs a status/);
    expect(() => {
      f.refuse(jobsGet, "job_missing", { status: 410 });
    }).toThrow(/catalog answers job_missing as 404/);
    f.refuse(jobsSave, "stale_version", { status: 412 });
    const r = await f.fetch("https://x.invalid/api/jobs", { method: "POST" });
    expect(r.status).toBe(412);
    expect(decodeEnvelope(await r.arrayBuffer())?.remediation).toBe("");
  });

  it("refuses a status that is no whole number", () => {
    expect(() => {
      fake().refuse(jobsSave, "stale_version", { status: 429.5 });
    }).toThrow(/stale_version needs a status/);
  });

  // RFC 9110 section 15.5.2: a 401 carries WWW-Authenticate, and httpwire's guard never sends
  // one without.
  it("gives a 401 its challenge, or a made-up one", async () => {
    const me = row("me.get", "GET", "/api/me", (v) => v, [200], ["session_ended", "me_hidden"]);
    const f = createFakeServer({ endpoints: { "me.get": me }, wireVersion: WIRE });
    const sent = async (
      code: string,
      status: number,
      challenge?: string,
    ): Promise<string | null> => {
      f.refuse(me, code, { status, ...(challenge === undefined ? {} : { challenge }) });
      return (await f.fetch("https://x.invalid/api/me")).headers.get("WWW-Authenticate");
    };
    expect(await sent("session_ended", 401, 'Bearer realm="app"')).toBe('Bearer realm="app"');
    expect(await sent("session_ended", 401)).toBe('Cookie realm="fake"');
    expect(await sent("me_hidden", 403, 'Bearer error="insufficient_scope"')).toBe(
      'Bearer error="insufficient_scope"',
    );
    expect(await sent("me_hidden", 403)).toBeNull();
    expect(() => {
      f.refuse(me, "session_ended", { status: 401, challenge: " " });
    }).toThrow(/blank challenge/);
    expect(() => {
      f.refuse(me, "session_ended", { status: 401, challenge: "a\nb" });
    }).toThrow();
  });

  // Every 429 carries a wait: an app's own 429, whose default the document does not publish,
  // needs the caller's.
  it("refuses an app's 429 with no wait", () => {
    const busy = row("store.read", "GET", "/api/store", (v) => v, [200], ["queue_full"]);
    const f = createFakeServer({ endpoints: { "store.read": busy }, wireVersion: WIRE });
    expect(() => f.refuse(busy, "queue_full", { status: 429 })).toThrow("a 429 carries a wait");
  });

  // A negative wait takes the code's default, as Catalog.WriteError logs and replaces it, and
  // a code with no default carries none; a code named like an Object.prototype member has no default.
  it.each([
    { name: "rate_limited", code: "rate_limited", status: 429, header: "1", ms: 1000 },
    { name: "a code with no default", code: "job_held", status: 409, header: null, ms: undefined },
    {
      name: "a code named constructor",
      code: "constructor",
      status: 409,
      header: null,
      ms: undefined,
    },
  ])("a negative wait on $name", async ({ code, status, header, ms }) => {
    const held = row("store.read", "GET", "/api/store", (v) => v, [200], [code]);
    const f = createFakeServer({
      endpoints: { "store.read": held },
      wireVersion: WIRE,
      errorCodes: {},
    });
    f.refuse(held, code, { status, retryAfterMs: -1 });
    const r = await f.fetch("https://x.invalid/api/store");
    expect(r.status).toBe(status);
    expect(r.headers.get("Retry-After")).toBe(header);
    const env = decodeEnvelope(await r.arrayBuffer());
    expect(env?.code).toBe(code);
    expect(env?.retry_after_ms).toBe(ms);
  });

  // The envelope's bounds, decodeEnvelope's rules (envelope.ts).
  it.each<{ name: string; o: RefuseOptions }>([
    { name: "a reason outside the code grammar", o: { reason: "Not A Code" } },
    {
      name: "more than 100 fields",
      o: { fields: Array.from({ length: 101 }, () => ({ path: "", code: "x", message: "" })) },
    },
    {
      name: "an upstream service outside the code grammar",
      o: { upstream: { service: "Up Stream" } },
    },
    {
      name: "an upstream status outside 100 to 599",
      o: { upstream: { service: "tracker", status: 99 } },
    },
    { name: "a detail string holding a line break", o: { detail: { note: "a\nb" } } },
    {
      name: "a detail that is no object",
      o: { detail: [1] as unknown as Record<string, unknown> },
    },
  ])("refuses $name", ({ o }) => {
    const f = fake();
    expect(() => {
      f.refuse(jobsGet, "job_missing", o);
    }).toThrow(/not a valid envelope/);
  });

  // httpwire's Catalog.WriteError: internal_error carries its fixed message and nothing else.
  it("writes internal_error with its fixed message and refuses any other member", async () => {
    const failing = row("jobs.get", "GET", "/api/jobs/{id}", decodeJob, [200], ["internal_error"]);
    const f = createFakeServer({ endpoints: { "jobs.get": failing }, wireVersion: WIRE });
    expect(() => {
      f.refuse(failing, "internal_error", { status: 500, retryAfterMs: 1000 });
    }).toThrow(/internal_error with no other member/);
    f.refuse(failing, "internal_error", { status: 500 });
    const env = decodeEnvelope(await (await f.fetch("https://x.invalid/api/jobs/a")).arrayBuffer());
    expect(env).toMatchObject({ code: "internal_error", message: "internal error" });
  });

  it("answers what it was given at the call, not later edits", async () => {
    const f = fake();
    const detail = { job: "a", attempts: [1] };
    f.refuse(jobsGet, "job_missing", { detail });
    detail.attempts.push(2);
    detail.job = "b";
    const env = decodeEnvelope(await (await f.fetch("https://x.invalid/api/jobs/a")).arrayBuffer());
    expect(env?.detail).toEqual({ job: "a", attempts: [1] });
  });

  it("refuses by path parameters beside an answer", async () => {
    const f = fake();
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    f.refuse(jobsGet, "job_missing", { params: { id: "gone" } });
    expect((await f.fetch("https://x.invalid/api/jobs/gone")).status).toBe(404);
    expect((await f.fetch("https://x.invalid/api/jobs/a")).status).toBe(200);
  });
});

describe("routing", () => {
  it("fails a request to a row with no answer, naming the row", async () => {
    expectReports();
    const f = fake();
    await expect(f.fetch("https://x.invalid/api/jobs/a")).rejects.toThrow(
      "fake server: jobs.get has no answer for GET /api/jobs/a",
    );
    expect(reported).toHaveLength(1);
    expect(String(reported[0])).toMatch(/jobs\.get/);
  });

  it("fails a request no row routes", async () => {
    expectReports();
    const f = fake();
    await expect(f.fetch("https://x.invalid/api/nothing")).rejects.toThrow(
      "fake server: GET /api/nothing matches no row",
    );
    await expect(f.fetch("https://x.invalid/api/jobs/a", { method: "DELETE" })).rejects.toThrow(
      /DELETE \/api\/jobs\/a matches no row/,
    );
    await expect(f.fetch("https://x.invalid/api/jobs/")).rejects.toThrow(/matches no row/);
    await expect(f.fetch("https://x.invalid/api/jobs/a/b")).rejects.toThrow(/matches no row/);
    await expect(f.fetch("https://x.invalid/api")).rejects.toThrow(/matches no row/);
    expect(reported).toHaveLength(5);
    expect(f.calls).toEqual([]);
  });

  it("routes a literal row before a parameter row", async () => {
    const f = fake();
    f.answer(jobsNew, { id: "", name: "" });
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    await f.fetch("https://x.invalid/api/jobs/new");
    await f.fetch("https://x.invalid/api/jobs/news");
    expect(f.calls.map((c) => c.name)).toEqual(["jobs.new", "jobs.get"]);
  });

  it("decodes a segment into its parameter", async () => {
    const f = fake();
    f.answer(jobsGet, { id: "a b", name: "Spaced" }, { params: { id: "a b" } });
    expect((await f.fetch("https://x.invalid/api/jobs/a%20b")).status).toBe(200);
  });

  it("routes the rest of the path and the trailing slash", async () => {
    const f = fake();
    f.answer(filesGet, "deep", { params: { rest: "a/b/c.txt" } });
    f.answer(filesGet, "empty", { params: { rest: "" } });
    f.answer(home, "home");
    expect(await json(await f.fetch("https://x.invalid/api/files/a/b/c.txt"))).toBe("deep");
    expect(await json(await f.fetch("https://x.invalid/api/files/"))).toBe("empty");
    expect(await json(await f.fetch("https://x.invalid/api/"))).toBe("home");
  });

  it("answers HEAD on a read row with no body", async () => {
    const f = fake();
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    const r = await f.fetch("https://x.invalid/api/jobs/a", { method: "HEAD" });
    expect(r.status).toBe(200);
    expect(r.body).toBeNull();
    expect(r.headers.get("Wire-Version")).toBe(WIRE);
  });
});

describe("calls", () => {
  it("records each routed request with its body", async () => {
    const f = fake();
    f.answer(jobsSave, { id: "a", name: "Alpha" });
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    await f.fetch("https://x.invalid/api/jobs?x=1", {
      method: "POST",
      body: JSON.stringify({ name: "Alpha" }),
    });
    await f.fetch(new Request("https://x.invalid/api/jobs", { method: "POST", body: "plain" }));
    await f.fetch(new URL("https://x.invalid/api/jobs/a"));
    expect(f.calls).toEqual([
      { name: "jobs.save", url: "https://x.invalid/api/jobs?x=1", body: { name: "Alpha" } },
      { name: "jobs.save", url: "https://x.invalid/api/jobs", body: "plain" },
      { name: "jobs.get", url: "https://x.invalid/api/jobs/a" },
    ]);
    expect(Object.hasOwn(f.calls[2] ?? {}, "body")).toBe(false);
  });
});

async function readUntil(
  reader: ReadableStreamDefaultReader<Uint8Array>,
  needle: string,
  seen = { text: "" },
): Promise<string> {
  const utf8 = new TextDecoder();
  while (!seen.text.includes(needle)) {
    const { value, done } = await reader.read();
    if (done) {
      throw new Error(`stream ended before ${needle}`);
    }
    seen.text += utf8.decode(value);
  }
  return seen.text;
}

function hello(text: string): Record<string, unknown> {
  const m = /event: sse:hello\ndata: (.*)\n\n/.exec(text);
  return JSON.parse(m?.[1] ?? "null") as Record<string, unknown>;
}

const changed = { source: "store", epoch: EPOCH, rev: 3, kinds: ["budgets", "runs"] };
const listening = {
  feed: 2,
  wire: WIRE,
  sources: [{ source: "store", epoch: EPOCH, floors: { runs: 2 } }],
};

describe("stream", () => {
  it("needs the stream row", () => {
    const { "events.stream": _, ...rest } = endpoints;
    const f = createFakeServer({ endpoints: rest, wireVersion: WIRE });
    expect(() => f.stream()).toThrow(/no events\.stream row/);
  });

  it("serves a hello, then the frames pushed, with ids on all but listening", async () => {
    const f = fake();
    const s = f.stream();
    expect(f.stream()).toBe(s);
    const r = await f.fetch("https://x.invalid/api/events");
    expect(r.status).toBe(200);
    expect(r.headers.get("Content-Type")).toBe("text/event-stream");
    expect(r.headers.get("Wire-Version")).toBe(WIRE);
    expect(s.open).toBe(1);
    const reader = (r.body as ReadableStream<Uint8Array>).getReader();
    const seen = { text: "" };
    const h = hello(await readUntil(reader, "sse:hello", seen));
    expect(h).toMatchObject({ wire: 1, resumed: false, verdict: "fresh", head: "0" });
    expect(h["epoch"]).toMatch(/^[0-9a-f]{16}$/);
    s.push("listening", listening);
    s.push("changed", changed);
    s.push("chart", { points: [1, 2] });
    const text = await readUntil(reader, "chart", seen);
    expect(text).toContain(`event: listening\ndata: ${JSON.stringify(listening)}\n\n`);
    expect(text).not.toMatch(/id: [^\n]*\nevent: listening/);
    expect(text).toContain(
      `id: ${String(h["epoch"])}:1\nevent: changed\ndata: ${JSON.stringify(changed)}\n\n`,
    );
    expect(text).toContain(`id: ${String(h["epoch"])}:2\nevent: chart\n`);
    s.close();
    expect((await reader.read()).done).toBe(true);
    expect(s.open).toBe(0);
  });

  it("answers each cursor with the verdict a hub holding no frames gives", async () => {
    const f = fake();
    const s = f.stream();
    const first = await f.fetch("https://x.invalid/api/events");
    const reader = (first.body as ReadableStream<Uint8Array>).getReader();
    const epoch = String(hello(await readUntil(reader, "sse:hello"))["epoch"]);
    s.push("changed", changed);
    s.push("changed", { ...changed, rev: 4 });
    const verdict = async (cursor: string): Promise<unknown> => {
      const r = await f.fetch("https://x.invalid/api/events", {
        headers: { "Last-Event-ID": cursor },
      });
      const h = hello(
        await readUntil((r.body as ReadableStream<Uint8Array>).getReader(), "sse:hello"),
      );
      return [h["verdict"], h["resumed"], h["head"]];
    };
    expect(await verdict(`${epoch}:2`)).toEqual(["resumed", true, "2"]);
    expect(await verdict(`${epoch}:1`)).toEqual(["gap_floor", false, "2"]);
    expect(await verdict(`${epoch}:3`)).toEqual(["gap_ahead", false, "2"]);
    expect(await verdict(`fedcba9876543210:2`)).toEqual(["epoch_changed", false, "2"]);
    expect(await verdict(`${epoch}:02`)).toEqual(["cursor_invalid", false, "2"]);
    expect(await verdict("junk")).toEqual(["cursor_invalid", false, "2"]);
    s.close();
  });

  it("drops a connection whose request is aborted", async () => {
    const f = fake();
    const s = f.stream();
    const ctl = new AbortController();
    await f.fetch("https://x.invalid/api/events", { signal: ctl.signal });
    expect(s.open).toBe(1);
    ctl.abort();
    expect(s.open).toBe(0);
  });

  it("drops a connection whose reader cancels", async () => {
    const f = fake();
    const s = f.stream();
    const r = await f.fetch("https://x.invalid/api/events");
    await (r.body as ReadableStream<Uint8Array>).cancel();
    expect(s.open).toBe(0);
  });

  it("lets a registered refusal answer the stream row first", async () => {
    const f = fake();
    f.stream();
    f.refuse(streamRow, "sse_unavailable");
    const r = await f.fetch("https://x.invalid/api/events");
    expect(r.status).toBe(503);
    expect(decodeEnvelope(await r.arrayBuffer())?.code).toBe("sse_unavailable");
  });

  it("refuses a push with no connection open", () => {
    const s = fake().stream();
    expect(() => {
      s.push("changed", changed);
    }).toThrow(/no connection open/);
  });

  const kinds65 = Array.from({ length: 65 }, (_, i) => `k${String(i).padStart(2, "0")}`);
  const floors65 = Object.fromEntries(kinds65.map((k) => [k, 1]));
  const brokenFrames: readonly (readonly [string, string, unknown])[] = [
    ["sse:hello", "the hub's own name", {}],
    ["sse:keepalive", "the hub's own name", {}],
    ["", "an empty name", {}],
    ["a\nb", "a name with a newline", {}],
    ["chart", "data that is not JSON", undefined],
    ["changed", "not an object", [changed]],
    ["changed", "an extra member", { ...changed, rows: [] }],
    ["changed", "a missing source", { epoch: EPOCH, rev: 3, kinds: ["runs"] }],
    ["changed", "a source starting with a digit", { ...changed, source: "1store" }],
    ["changed", "a 33-byte source", { ...changed, source: `s${"a".repeat(32)}` }],
    ["changed", "an uppercase epoch", { ...changed, epoch: EPOCH.toUpperCase() }],
    ["changed", "a short epoch", { ...changed, epoch: EPOCH.slice(1) }],
    ["changed", "rev 0", { ...changed, rev: 0 }],
    ["changed", "rev past the bound", { ...changed, rev: 1_000_000_000_000_000 }],
    ["changed", "a fractional rev", { ...changed, rev: 1.5 }],
    ["changed", "rev as text", { ...changed, rev: "3" }],
    ["changed", "no kinds", { ...changed, kinds: [] }],
    ["changed", "65 kinds", { ...changed, kinds: kinds65 }],
    ["changed", "unsorted kinds", { ...changed, kinds: ["runs", "budgets"] }],
    ["changed", "a repeated kind", { ...changed, kinds: ["runs", "runs"] }],
    ["changed", "a kind outside the grammar", { ...changed, kinds: ["Runs"] }],
    ["changed", "a 33-byte kind", { ...changed, kinds: ["a".repeat(33)] }],
    ["changed", "a kind that is not text", { ...changed, kinds: [1] }],
    [
      "listening",
      "over 64 KiB",
      {
        feed: 2,
        sources: Array.from({ length: 1200 }, (_, n) => ({
          source: `s${String(n)}`,
          epoch: EPOCH,
          floors: {},
        })),
      },
    ],
    ["listening", "another feed format", { ...listening, feed: 3 }],
    ["listening", "no feed", { sources: [] }],
    ["listening", "a bad wire", { ...listening, wire: "ABCDEF0123456789" }],
    ["listening", "an extra member", { ...listening, rows: [] }],
    ["listening", "sources not a list", { feed: 2, sources: {} }],
    ["listening", "a source not an object", { feed: 2, sources: ["store"] }],
    [
      "listening",
      "a repeated source",
      { feed: 2, sources: [listening.sources[0], listening.sources[0]] },
    ],
    [
      "listening",
      "a source with an extra member",
      { feed: 2, sources: [{ source: "store", epoch: EPOCH, floors: {}, rev: 1 }] },
    ],
    [
      "listening",
      "a bad epoch",
      { feed: 2, sources: [{ source: "store", epoch: "x", floors: {} }] },
    ],
    [
      "listening",
      "floors not an object",
      { feed: 2, sources: [{ source: "store", epoch: EPOCH, floors: [] }] },
    ],
    [
      "listening",
      "a floor of 0",
      { feed: 2, sources: [{ source: "store", epoch: EPOCH, floors: { runs: 0 } }] },
    ],
    [
      "listening",
      "a floor kind outside the grammar",
      { feed: 2, sources: [{ source: "store", epoch: EPOCH, floors: { "a-b": 1 } }] },
    ],
    [
      "listening",
      "65 kinds over two sources",
      {
        feed: 2,
        sources: [
          {
            source: "a",
            epoch: EPOCH,
            floors: Object.fromEntries(kinds65.slice(0, 33).map((k) => [k, 1])),
          },
          {
            source: "b",
            epoch: EPOCH,
            floors: Object.fromEntries(kinds65.slice(33).map((k) => [k, 1])),
          },
        ],
      },
    ],
    [
      "listening",
      "65 kinds in one source",
      { feed: 2, sources: [{ source: "a", epoch: EPOCH, floors: floors65 }] },
    ],
  ];

  it.each(brokenFrames)("refuses a %s frame with %s", async (event, _why, data) => {
    const f = fake();
    const s = f.stream();
    await f.fetch("https://x.invalid/api/events");
    expect(() => {
      s.push(event, data);
    }).toThrow(TypeError);
    s.close();
  });

  const goodFrames: readonly (readonly [string, string, unknown])[] = [
    [
      "changed",
      "the largest rev and 64 kinds",
      { ...changed, rev: 999_999_999_999_999, kinds: kinds65.slice(1) },
    ],
    ["listening", "no wire, as an open hook writes it", { feed: 2, sources: listening.sources }],
    ["listening", "no sources", { feed: 2, wire: WIRE, sources: [] }],
    [
      "listening",
      "64 kinds over two sources",
      {
        feed: 2,
        sources: [
          {
            source: "a",
            epoch: EPOCH,
            floors: Object.fromEntries(kinds65.slice(0, 32).map((k) => [k, 1])),
          },
          {
            source: "b",
            epoch: EPOCH,
            floors: Object.fromEntries(kinds65.slice(33).map((k) => [k, 999_999_999_999_999])),
          },
        ],
      },
    ],
    ["chart", "any JSON for an app event", [1, "two", null]],
  ];

  it.each(goodFrames)("sends a %s frame with %s", async (event, _why, data) => {
    const f = fake();
    const s = f.stream();
    const r = await f.fetch("https://x.invalid/api/events");
    s.push(event, data);
    const text = await readUntil(
      (r.body as ReadableStream<Uint8Array>).getReader(),
      `event: ${event}`,
    );
    expect(text).toContain(`data: ${JSON.stringify(data)}\n\n`);
    s.close();
  });
});

// Hints as the binder writes them: 128 bits of unpadded base64url (isAccountHint, idempotency.go).
const HINT_A = "AAAAAAAAAAAAAAAAAAAAAA";
const HINT_B = "BBBBBBBBBBBBBBBBBBBBBw";

// httpwire's API.expected (api.go) and wireWriter (writer.go) are the server these hold the fake to.
describe("the expected account", () => {
  const signedIn = (account: string, setsCredential?: readonly string[]) =>
    createFakeServer({
      endpoints,
      wireVersion: WIRE,
      errorCodes,
      account,
      ...(setsCredential === undefined ? {} : { setsCredential }),
    });
  const expectHeader = (v: string | readonly string[]): Headers => {
    const h = new Headers();
    for (const x of typeof v === "string" ? [v] : v) {
      h.append("Account-Expect", x);
    }
    return h;
  };
  const sf = (hint: string): string => `"${hint}"`;

  it("names the resolved account in Account-Hint, with no-store, on every answer", async () => {
    const f = signedIn(HINT_A);
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    f.refuse(jobsGet, "job_missing", { params: { id: "b" } });
    for (const path of ["/api/jobs/a", "/api/jobs/b"]) {
      const r = await f.fetch(`https://x.invalid${path}`);
      expect(r.headers.get("Account-Hint")).toBe(sf(HINT_A));
      expect(r.headers.get("Cache-Control")).toBe("no-store");
    }
    const out = fake();
    out.answer(jobsGet, { id: "a", name: "Alpha" });
    const r = await out.fetch("https://x.invalid/api/jobs/a");
    expect(r.headers.get("Account-Hint")).toBe('""');
    expect(r.headers.get("Cache-Control")).toBe("no-store");
  });

  it("serves a stream with no-store and the hint", async () => {
    const f = signedIn(HINT_A);
    f.stream();
    const ctl = new AbortController();
    const r = await f.fetch("https://x.invalid/api/events", { signal: ctl.signal });
    expect(r.headers.get("Content-Type")).toBe("text/event-stream");
    expect(r.headers.get("Cache-Control")).toBe("no-store");
    expect(r.headers.get("Account-Hint")).toBe(sf(HINT_A));
    ctl.abort();
  });

  it("passes a read without Account-Expect, and a sessionless write to a row setting no credential", async () => {
    const f = signedIn(HINT_A);
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    expect((await f.fetch("https://x.invalid/api/jobs/a")).status).toBe(200);
    expect((await f.fetch("https://x.invalid/api/jobs/a", { method: "HEAD" })).status).toBe(200);
    const out = fake();
    out.answer(jobsSave, { id: "a", name: "Alpha" });
    expect((await out.fetch("https://x.invalid/api/jobs", { method: "POST" })).status).toBe(200);
  });

  it("refuses a session's write without Account-Expect as account_mismatch", async () => {
    const f = signedIn(HINT_A);
    f.answer(jobsSave, { id: "a", name: "Alpha" });
    const r = await f.fetch("https://x.invalid/api/jobs", { method: "POST", body: "{}" });
    expect(r.status).toBe(409);
    expect(r.headers.get("Content-Type")).toBe("application/json");
    expect(r.headers.get("Wire-Version")).toBe(WIRE);
    expect(r.headers.get("Account-Hint")).toBe(sf(HINT_A));
    expect(r.headers.get("Cache-Control")).toBe("no-store");
    expect(decodeEnvelope(await r.arrayBuffer())).toMatchObject({
      code: "account_mismatch",
      request_id: r.headers.get("X-Request-Id"),
    });
    expect(f.calls).toEqual([{ name: "jobs.save", url: "https://x.invalid/api/jobs", body: {} }]);
  });

  it.each([
    ["another account", HINT_A, sf(HINT_B)],
    ["a bare token", HINT_A, HINT_A],
    ["two values", HINT_A, [sf(HINT_A), sf(HINT_A)]],
    ["an unknown escape", HINT_A, '"AAAAAAAAAAAAAAAAAAAA\\A"'],
    ["a non-ASCII character", HINT_A, '"AAAAAAAAAAAAAAAAAAAAAÄ"'],
    ["an account when signed out", "", sf(HINT_A)],
    ["a bare empty value when signed out", "", ""],
  ])("refuses an Account-Expect naming %s", async (_why, account, sent) => {
    const f = createFakeServer({ endpoints, wireVersion: WIRE, errorCodes, account });
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    let headers: Headers;
    try {
      headers = expectHeader(sent);
    } catch {
      return; // Headers refuses the value, so no request can carry it.
    }
    const r = await f.fetch("https://x.invalid/api/jobs/a", { headers });
    expect(r.status).toBe(409);
    expect(decodeEnvelope(await r.arrayBuffer())?.code).toBe("account_mismatch");
  });

  it("answers a HEAD's account_mismatch with no body", async () => {
    const f = signedIn(HINT_A);
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    const r = await f.fetch("https://x.invalid/api/jobs/a", {
      method: "HEAD",
      headers: expectHeader(sf(HINT_B)),
    });
    expect(r.status).toBe(409);
    expect((await r.arrayBuffer()).byteLength).toBe(0);
  });

  it("passes an Account-Expect naming the resolved account, signed in or out", async () => {
    const f = signedIn(HINT_A);
    f.answer(jobsSave, { id: "a", name: "Alpha" });
    const r = await f.fetch("https://x.invalid/api/jobs", {
      method: "POST",
      headers: expectHeader(sf(HINT_A)),
    });
    expect(r.status).toBe(200);
    const out = fake();
    out.answer(jobsSave, { id: "a", name: "Alpha" });
    const r2 = await out.fetch("https://x.invalid/api/jobs", {
      method: "POST",
      headers: expectHeader('""'),
    });
    expect(r2.status).toBe(200);
  });

  it("needs Account-Expect on a write to a credential-setting row, signed out too", async () => {
    const f = signedIn("", ["users.register"]);
    f.answer(register, { id: "u", name: "Una" }, { accountHint: "" });
    const bare = await f.fetch("https://x.invalid/api/users", { method: "POST" });
    expect(bare.status).toBe(409);
    const r = await f.fetch("https://x.invalid/api/users", {
      method: "POST",
      headers: expectHeader('""'),
    });
    expect(r.status).toBe(201);
  });

  it("names a sign-in's account on its answer and keeps it as the session", async () => {
    const f = signedIn("", ["users.register"]);
    f.answer(register, { id: "u", name: "Una" }, { accountHint: HINT_B });
    f.answer(jobsGet, { id: "a", name: "Alpha" });
    const r = await f.fetch("https://x.invalid/api/users", {
      method: "POST",
      headers: expectHeader('""'),
    });
    expect(r.headers.get("Account-Hint")).toBe(sf(HINT_B));
    expect(f.account).toBe(HINT_B);
    const read = await f.fetch("https://x.invalid/api/jobs/a");
    expect(read.headers.get("Account-Hint")).toBe(sf(HINT_B));
    f.account = "";
    const out = await f.fetch("https://x.invalid/api/jobs/a");
    expect(out.headers.get("Account-Hint")).toBe('""');
  });

  it("names the resolved account on a refusal of a credential-setting row", async () => {
    const f = signedIn(HINT_A, ["users.register"]);
    f.refuse(register, "taken", { status: 409 });
    const r = await f.fetch("https://x.invalid/api/users", {
      method: "POST",
      headers: expectHeader(sf(HINT_A)),
    });
    expect(r.status).toBe(409);
    expect(r.headers.get("Account-Hint")).toBe(sf(HINT_A));
    expect(f.account).toBe(HINT_A);
  });

  it("keeps the session on a credential-setting answer that names no account", async () => {
    const f = signedIn(HINT_A, ["users.register"]);
    f.answer(register, { id: "u", name: "Una" });
    const r = await f.fetch("https://x.invalid/api/users", {
      method: "POST",
      headers: expectHeader(sf(HINT_A)),
    });
    expect(r.status).toBe(201);
    expect(r.headers.get("Account-Hint")).toBe(sf(HINT_A));
    expect(f.account).toBe(HINT_A);
  });

  it("takes only the hints the binder writes, and only where it writes them", () => {
    const f = signedIn(HINT_A, ["users.register"]);
    expect(() => {
      f.answer(jobsGet, { id: "a", name: "Alpha" }, { accountHint: HINT_B });
    }).toThrow(/jobs\.get sets no credential/);
    for (const bad of ["hintA", "AAAAAAAAAAAAAAAAAAAAAB", "AAAAAAAAAAAAAAAAAAAAA", `${HINT_A}A`]) {
      expect(() => {
        f.answer(register, { id: "u", name: "Una" }, { accountHint: bad });
      }).toThrow(/not 128 bits of base64url/);
      expect(() => signedIn(bad)).toThrow(/not 128 bits of base64url/);
      expect(() => {
        f.account = bad;
      }).toThrow(/not 128 bits of base64url/);
    }
    expect(() => signedIn(HINT_A, ["users.nope"])).toThrow(/no row users\.nope/);
  });

  it("answers HEAD to a credential-setting GET with method_not_allowed and no hint or body", async () => {
    const f = signedIn(HINT_A, ["jobs.get"]);
    f.answer(jobsGet, { id: "a", name: "Alpha" }, { accountHint: HINT_A });
    const r = await f.fetch("https://x.invalid/api/jobs/a", { method: "HEAD" });
    expect(r.status).toBe(405);
    expect(r.headers.get("Allow")).toBe("GET, PUT");
    expect(r.headers.has("Account-Hint")).toBe(false);
    expect(r.headers.get("Cache-Control")).toBe("no-store");
    expect((await r.arrayBuffer()).byteLength).toBe(0);
    expect(f.calls).toEqual([]);
    expect((await f.fetch("https://x.invalid/api/jobs/a")).status).toBe(200);
  });

  // A Public row reads no account (the binder's accountExpected and admit).
  describe("on a Public row", () => {
    const publicFake = () =>
      createFakeServer({
        endpoints,
        wireVersion: WIRE,
        errorCodes,
        account: HINT_A,
        setsCredential: ["users.register"],
        publicRows: ["home.read", "users.register"],
      });
    it.each([
      ["a read naming the client's account", sf(HINT_A)],
      ["a read naming another account", sf(HINT_B)],
      ["a read naming none", undefined],
    ])("delivers %s with no Account-Hint", async (_, sent) => {
      const f = publicFake();
      f.answer(home, { title: "Home" });
      const r = await f.fetch("https://x.invalid/api/", {
        headers: sent === undefined ? new Headers() : expectHeader(sent),
      });
      expect(r.status).toBe(200);
      expect(r.headers.has("Account-Hint")).toBe(false);
    });
    it("lets a client expecting A sign out, naming the empty hint", async () => {
      const f = publicFake();
      f.answer(register, { id: "u", name: "Una" }, { accountHint: "" });
      const r = await f.fetch("https://x.invalid/api/users", {
        method: "POST",
        headers: expectHeader(sf(HINT_A)),
      });
      expect(r.status).toBe(201);
      expect(r.headers.get("Account-Hint")).toBe('""');
      expect(f.account).toBe("");
    });
    it("names no hint on a refusal", async () => {
      const f = publicFake();
      f.refuse(register, "taken", { status: 409 });
      const r = await f.fetch("https://x.invalid/api/users", { method: "POST" });
      expect(r.status).toBe(409);
      expect(r.headers.has("Account-Hint")).toBe(false);
    });
    it("refuses a publicRows name with no row", () => {
      expect(() =>
        createFakeServer({ endpoints, wireVersion: WIRE, publicRows: ["nothing.here"] }),
      ).toThrow(/publicRows names no row nothing\.here/);
    });
  });
});
