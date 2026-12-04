import { describe, expect, it } from "vitest";
import transportFile from "../../testdata/transport.json?raw";
import { decodeEnvelope } from "../envelope.js";
import { idempotencyKeyHeader } from "../headers.js";
import {
  createFakeServer,
  serveTransportCase,
  TRANSPORT_FIXTURE,
  type TransportCase,
  type TransportWant,
} from "./index.js";

const corpus = JSON.parse(transportFile) as {
  readonly wireVersion: string;
  readonly errorCodes: unknown;
  readonly rows: readonly {
    readonly name: string;
    readonly method: string;
    readonly path: string;
    readonly codes: readonly string[];
    readonly statuses: readonly number[];
  }[];
  readonly cases: readonly unknown[];
};

const ORIGIN = "https://app.invalid";
const WIRE = /^[0-9a-f]{16}$/;
// RFC 9110 section 5.6.7 IMF-fixdate, the HTTP-date form a sender generates.
const IMF_DATE = /^[A-Z][a-z]{2}, (\d{2}) ([A-Z][a-z]{2}) (\d{4}) (\d{2}):(\d{2}):(\d{2}) GMT$/;
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const TRANSPORT_HEADERS = [
  "content-type",
  "if-none-match",
  "idempotency-key",
  "wire-version",
  "account-expect",
  "authorization",
  "proxy-authorization",
  "cookie",
];
const SENT_HEADERS = [
  "Content-Type",
  "Wire-Version",
  "If-Match",
  "If-None-Match",
  "Idempotency-Key",
  "Account-Expect",
];

function mediaType(h: Headers): string {
  return (h.get("Content-Type") ?? "").split(";")[0]?.trim().toLowerCase() ?? "";
}

function retryAfterHeader(h: Headers): number | undefined {
  const v = h.get("Retry-After");
  if (v === null) {
    return undefined;
  }
  if (/^\d+$/.test(v)) {
    return Number(v) * 1000;
  }
  const m = IMF_DATE.exec(v);
  const month = MONTHS.indexOf(m?.[2] ?? "");
  if (m === null || month < 0) {
    return undefined;
  }
  const [day, year, hour, min, sec] = [m[1], m[3], m[4], m[5], m[6]].map(Number);
  const at = Date.UTC(year ?? 0, month, day, hour, min, sec);
  return Math.max(0, at - Date.now());
}

// The exact value of a JSON number token when it is an integer, so a token rounding onto a safe
// integer is told apart from the integer itself.
function exactInteger(source: string): bigint | undefined {
  const m = /^(-?)(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(source);
  if (m === null) {
    return undefined;
  }
  const frac = m[3] ?? "";
  const digits = BigInt((m[2] ?? "") + frac);
  const exp = Number(m[4] ?? "0") - frac.length;
  if (Math.abs(exp) > 400) {
    return digits === 0n ? 0n : undefined;
  }
  let n: bigint;
  if (exp >= 0) {
    n = digits * 10n ** BigInt(exp);
  } else {
    const p = 10n ** BigInt(-exp);
    if (digits % p !== 0n) {
      return undefined;
    }
    n = digits / p;
  }
  return m[1] === "-" ? -n : n;
}

function parseJSON(buf: ArrayBuffer): unknown {
  const text = new TextDecoder("utf-8", { fatal: true }).decode(buf);
  return JSON.parse(text, (_key, value: unknown, context?: { readonly source?: string }) => {
    if (typeof value === "number" && Number.isSafeInteger(value) && context?.source !== undefined) {
      if (exactInteger(context.source) !== BigInt(value)) {
        throw new SyntaxError(`${context.source} is not the integer ${String(value)}`);
      }
    }
    return value;
  }) as unknown;
}

// Rule 1's checks that a case's spec and options can fail.
function invalid(c: TransportCase): boolean {
  const { spec, opts } = c;
  const url = new URL(spec.path, ORIGIN);
  const names = Object.keys(spec.headers ?? {}).map((n) => n.toLowerCase());
  const read = spec.method === "GET" || spec.method === "HEAD";
  return (
    url.origin !== ORIGIN ||
    url.username !== "" ||
    url.password !== "" ||
    new Set(names).size !== names.length ||
    names.some((n) => TRANSPORT_HEADERS.includes(n)) ||
    (spec.ifNoneMatch !== undefined && spec.method !== "GET") ||
    (spec.replay !== undefined &&
      (read ||
        spec.ifNoneMatch !== undefined ||
        spec.body?.kind === "bytes" ||
        Object.values(spec.answers).some((a) => a.body === "bytes"))) ||
    Object.keys(spec.answers).some((s) => Number(s) < 200 || Number(s) > 299) ||
    !routeMatches(spec.route, spec.method, url.pathname) ||
    (opts?.key !== undefined) !== (spec.replay !== undefined)
  );
}

function routeMatches(route: string, method: string, path: string): boolean {
  const [rm, pattern] = route.split(" ");
  if (rm !== method || pattern === undefined) {
    return false;
  }
  const want = pattern.split("/");
  const got = path.split("/");
  return (
    want.length === got.length &&
    want.every((w, i) => (/^\{\w+\}$/.test(w) ? (got[i] ?? "") !== "" : w === got[i]))
  );
}

// A transport written from the client contract's rules 1 to 10, "Reading a body" and "Media
// types and Retry-After", so each case's want is checked against what the fixture really serves.
async function clientRequest(c: TransportCase, fetchFn: typeof fetch): Promise<TransportWant> {
  const { spec } = c;
  const opts = c.opts ?? {};
  const ep = TRANSPORT_FIXTURE.endpoints[spec.operation];
  if (ep === undefined) {
    throw new Error(`no row ${spec.operation}`);
  }
  if (invalid(c)) {
    return { ok: false, failure: "invalid", status: 0 };
  }
  const headers = new Headers(spec.headers);
  const write = spec.method !== "GET" && spec.method !== "HEAD";
  if (write) {
    headers.set("Wire-Version", TRANSPORT_FIXTURE.wireVersion);
  }
  if (spec.ifNoneMatch !== undefined) {
    headers.set("If-None-Match", spec.ifNoneMatch);
  }
  if (opts.key !== undefined) {
    const h = idempotencyKeyHeader(opts.key);
    if (h === undefined) {
      return { ok: false, failure: "invalid", status: 0 };
    }
    headers.set("Idempotency-Key", h);
  }
  let body: string | undefined;
  if (spec.body?.kind === "json") {
    body = JSON.stringify(spec.body.value);
    headers.set("Content-Type", "application/json");
  } else if (spec.body?.kind === "bytes") {
    body = spec.body.value;
    headers.set("Content-Type", spec.body.type);
  }
  if (opts.abort === "beforeSend") {
    return { ok: false, failure: "cancelled", status: 0, sent: false };
  }
  const ctrl = new AbortController();
  let source: "timeout" | "cancelled" | undefined;
  const timer =
    opts.timeoutMs === undefined
      ? undefined
      : setTimeout(() => {
          source ??= "timeout";
          ctrl.abort();
        }, opts.timeoutMs);
  try {
    let res: Response;
    try {
      res = await fetchFn(new URL(spec.path, ORIGIN).href, {
        method: spec.method,
        headers,
        signal: ctrl.signal,
        mode: "same-origin",
        cache: "no-store",
        redirect: "manual",
        credentials: "omit",
        ...(body === undefined ? {} : { body }),
      });
    } catch {
      return { ok: false, failure: source ?? "network", status: 0, sent: true };
    }
    if (opts.abort === "duringBody") {
      source ??= "cancelled";
      ctrl.abort();
    }
    return await choose(c, res, write, () => source);
  } finally {
    clearTimeout(timer);
  }
}

async function choose(
  c: TransportCase,
  res: Response,
  write: boolean,
  aborted: () => "timeout" | "cancelled" | undefined,
): Promise<TransportWant> {
  const { spec } = c;
  const { status } = res;
  const retry = retryAfterHeader(res.headers);
  const after = retry === undefined ? {} : { retryAfterMs: retry };
  if (res.type === "opaqueredirect") {
    return { ok: false, failure: "unexpected", status: 0 };
  }
  const wire = res.headers.get("Wire-Version");
  if (wire === null || !WIRE.test(wire) || (write && wire !== TRANSPORT_FIXTURE.wireVersion)) {
    await res.body?.cancel();
    return { ok: false, failure: "unexpected", status, ...after };
  }
  if (status === 304) {
    await res.body?.cancel();
    return spec.method === "GET" && spec.ifNoneMatch !== undefined
      ? { ok: true, status: 304, notModified: true }
      : { ok: false, failure: "decode", status };
  }
  let buf: ArrayBuffer;
  try {
    buf = await res.arrayBuffer();
  } catch {
    const src = aborted();
    return src === undefined
      ? { ok: false, failure: "truncated", status, ...after }
      : { ok: false, failure: src, status: 0, sent: true };
  }
  const shape = spec.answers[status];
  if (shape !== undefined) {
    return answered(c, res, buf, shape);
  }
  if (status >= 400 && status <= 599) {
    let env;
    try {
      env =
        mediaType(res.headers) === "application/json" ? decodeEnvelope(parseJSON(buf)) : undefined;
    } catch {
      env = undefined;
    }
    if (env === undefined) {
      return { ok: false, failure: "unexpected", status, ...after };
    }
    const ms = env.retry_after_ms ?? retry;
    const envAfter = ms === undefined ? {} : { retryAfterMs: ms };
    if (!spec.codes.includes(env.code)) {
      return { ok: false, failure: "refused", status, code: env.code, ...envAfter };
    }
    return {
      ok: false,
      failure: "http",
      status,
      code: env.code,
      noEffect: spec.noEffect.includes(env.code),
      preLookup: spec.preLookup.includes(env.code),
      ...envAfter,
    };
  }
  return { ok: false, failure: "decode", status };
}

function answered(
  c: TransportCase,
  res: Response,
  buf: ArrayBuffer,
  shape: TransportCase["spec"]["answers"][number],
): TransportWant {
  const { status } = res;
  const ep = TRANSPORT_FIXTURE.endpoints[c.spec.operation];
  try {
    switch (shape.body) {
      case "none":
        if (buf.byteLength !== 0) {
          return { ok: false, failure: "decode", status };
        }
        return { ok: true, status };
      case "json":
        if (mediaType(res.headers) !== "application/json" || ep === undefined) {
          return { ok: false, failure: "decode", status };
        }
        return { ok: true, status, data: ep.decode(parseJSON(buf), status) };
      case "bytes":
        if (!shape.types.includes(mediaType(res.headers))) {
          return { ok: false, failure: "decode", status };
        }
        return { ok: true, status, data: new TextDecoder("utf-8", { fatal: true }).decode(buf) };
    }
  } catch {
    return { ok: false, failure: "decode", status };
  }
}

function catalogStatus(code: string): number | undefined {
  return Object.hasOwn(TRANSPORT_FIXTURE.errorCodes, code)
    ? TRANSPORT_FIXTURE.errorCodes[code]?.status
    : undefined;
}

describe("TRANSPORT_FIXTURE", () => {
  it("holds the shared corpus the Go parse checks", () => {
    expect(TRANSPORT_FIXTURE.wireVersion).toBe(corpus.wireVersion);
    expect(TRANSPORT_FIXTURE.errorCodes).toEqual(corpus.errorCodes);
    expect(TRANSPORT_FIXTURE.cases).toEqual(corpus.cases);
    const rows = Object.values(TRANSPORT_FIXTURE.endpoints).map(
      ({ name, method, path, codes, statuses }) => ({ name, method, path, codes, statuses }),
    );
    expect(rows).toEqual(corpus.rows);
  });

  it("keys each endpoint by its row name", () => {
    for (const [name, ep] of Object.entries(TRANSPORT_FIXTURE.endpoints)) {
      expect(ep.name).toBe(name);
    }
  });

  it("gives each case a spec its row declares", () => {
    for (const c of TRANSPORT_FIXTURE.cases) {
      const ep = TRANSPORT_FIXTURE.endpoints[c.spec.operation];
      expect(ep, c.name).toBeDefined();
      expect(c.spec.method, c.name).toBe(ep?.method);
      expect(c.spec.route, c.name).toBe(`${ep?.method ?? ""} ${ep?.path ?? ""}`);
      expect(c.spec.codes, c.name).toEqual(ep?.codes);
      expect(Object.keys(c.spec.answers).map(Number).sort(), c.name).toEqual(
        [...(ep?.statuses ?? [])].sort(),
      );
      expect(
        c.spec.preLookup.every((code) => c.spec.noEffect.includes(code)),
        c.name,
      ).toBe(true);
      expect(
        c.spec.noEffect.every((code) => c.spec.codes.includes(code)),
        c.name,
      ).toBe(true);
    }
  });

  it("covers each row, an If-Match row, a Keyed row and both two-status rows", () => {
    const rows = new Set(TRANSPORT_FIXTURE.cases.map((c) => c.spec.operation));
    expect([...rows].sort()).toEqual(Object.keys(TRANSPORT_FIXTURE.endpoints).sort());
    const statuses = (row: string) =>
      new Set(
        TRANSPORT_FIXTURE.cases.flatMap((c) =>
          c.spec.operation === row && c.want.ok ? [c.want.status] : [],
        ),
      );
    expect(statuses("events.wait")).toEqual(new Set([200, 204]));
    expect(statuses("users.register")).toEqual(new Set([200, 201]));
    expect(
      TRANSPORT_FIXTURE.cases.some((c) => c.spec.headers?.["If-Match"] !== undefined && c.want.ok),
    ).toBe(true);
    expect(TRANSPORT_FIXTURE.cases.some((c) => c.opts?.key !== undefined && c.want.ok)).toBe(true);
    const names = TRANSPORT_FIXTURE.cases.map((c) => c.name);
    expect(new Set(names).size).toBe(names.length);
  });

  // A raw answer is one the decoder-checked fake would refuse to give, so it never stands in
  // for an answer the fake can check.
  it.each(
    TRANSPORT_FIXTURE.cases.flatMap((c) =>
      c.exchanges.flatMap((x) => (x.answer.kind === "raw" ? [{ c, a: x.answer }] : [])),
    ),
  )("$c.name answers what the fake cannot", ({ c, a }) => {
    const ep = TRANSPORT_FIXTURE.endpoints[c.spec.operation];
    if (ep === undefined) {
      throw new Error("no row");
    }
    if (a.status >= 200 && a.status < 300) {
      const fake = createFakeServer(TRANSPORT_FIXTURE);
      expect(() => {
        fake.answer(ep, JSON.parse(a.body), { status: a.status });
      }).toThrow();
      return;
    }
    let env;
    try {
      env = decodeEnvelope(JSON.parse(a.body));
    } catch {
      env = undefined;
    }
    expect(env === undefined || !ep.codes.includes(env.code)).toBe(true);
  });

  it.each(TRANSPORT_FIXTURE.cases)("$name", async (c) => {
    const served = serveTransportCase(c);
    const got = await clientRequest(c, served.fetch);
    expect(got).toEqual(c.want);
    expect(served.sent).toHaveLength(c.exchanges.length);
    for (const [i, x] of c.exchanges.entries()) {
      const req = served.sent[i];
      if (req === undefined) {
        continue;
      }
      expect(req.method).toBe(x.request.method);
      expect(new URL(req.url).pathname).toBe(x.request.path);
      for (const name of SENT_HEADERS) {
        expect(req.headers.get(name) ?? undefined, name).toBe(x.request.headers[name]);
      }
      const body = await req.text();
      const want = c.spec.body;
      expect(body === "" ? undefined : body).toBe(
        want === undefined
          ? undefined
          : want.kind === "json"
            ? JSON.stringify(want.value)
            : want.value,
      );
    }
  });
});

describe("serveTransportCase", () => {
  const byName = (name: string): TransportCase => {
    const c = TRANSPORT_FIXTURE.cases.find((x) => x.name === name);
    if (c === undefined) {
      throw new Error(name);
    }
    return c;
  };
  const read = byName("read answers the tag a save sends");
  const withAnswer = (answer: TransportCase["exchanges"][number]["answer"]): TransportCase => ({
    ...read,
    exchanges: [{ request: { method: "GET", path: "/api/notes/n1", headers: {} }, answer }],
  });
  const reported: unknown[] = [];
  const listen = (e: ErrorEvent) => {
    e.preventDefault();
    reported.push(e.error);
  };
  const raw = {
    kind: "raw",
    status: 200,
    headers: { "Content-Type": "application/json", "Wire-Version": TRANSPORT_FIXTURE.wireVersion },
    body: '{"id":"n1","text":"first","tag":"t"}',
  } as const;

  it("rejects and reports a request past the case's exchanges", async () => {
    reported.length = 0;
    globalThis.addEventListener("error", listen);
    try {
      const served = serveTransportCase(read);
      await (await served.fetch(`${ORIGIN}/api/notes/n1`)).arrayBuffer();
      await expect(served.fetch(`${ORIGIN}/api/notes/n1`)).rejects.toThrow();
      expect(reported).toHaveLength(1);
      expect(served.sent).toHaveLength(2);
    } finally {
      globalThis.removeEventListener("error", listen);
    }
  });

  it("rejects and reports a request the exchange does not name", async () => {
    reported.length = 0;
    globalThis.addEventListener("error", listen);
    try {
      await expect(
        serveTransportCase(withAnswer(raw)).fetch(`${ORIGIN}/api/notes/n2`),
      ).rejects.toThrow();
      const put = serveTransportCase(read).fetch(`${ORIGIN}/api/notes/n1`, { method: "PUT" });
      await expect(put).rejects.toThrow();
      expect(reported).toHaveLength(2);
    } finally {
      globalThis.removeEventListener("error", listen);
    }
  });

  it("answers a raw exchange's status, headers and body as written", async () => {
    const res = await serveTransportCase(withAnswer(raw)).fetch(`${ORIGIN}/api/notes/n1`);
    expect(res.status).toBe(200);
    expect(res.headers.get("Wire-Version")).toBe(TRANSPORT_FIXTURE.wireVersion);
    expect(await res.text()).toBe(raw.body);
  });

  it("answers a refusal with the catalog's envelope", async () => {
    const save = byName("save over a newer tag is stale");
    const res = await serveTransportCase(save).fetch(`${ORIGIN}/api/notes/n1`, { method: "PUT" });
    const env = decodeEnvelope(await res.json());
    expect(res.status).toBe(catalogStatus("stale_version"));
    expect(env?.code).toBe("stale_version");
    expect(env?.remediation).toBe(TRANSPORT_FIXTURE.errorCodes["stale_version"]?.remediation);
  });

  it("rejects a network exchange with a TypeError", async () => {
    await expect(
      serveTransportCase(withAnswer({ kind: "network" })).fetch(`${ORIGIN}/api/notes/n1`),
    ).rejects.toBeInstanceOf(TypeError);
  });

  it("answers an opaque redirect as status 0 with no headers", async () => {
    const res = await serveTransportCase(withAnswer({ kind: "opaqueRedirect" })).fetch(
      `${ORIGIN}/api/notes/n1`,
    );
    expect(res.type).toBe("opaqueredirect");
    expect(res.status).toBe(0);
    expect([...res.headers]).toEqual([]);
  });

  it("cuts a body after its bytes", async () => {
    const cut = { ...raw, kind: "cutAfter", bytes: 4 } as const;
    const res = await serveTransportCase(withAnswer(cut)).fetch(`${ORIGIN}/api/notes/n1`);
    expect(res.status).toBe(200);
    const reader = (res.body as ReadableStream<Uint8Array>).getReader();
    let got = 0;
    await expect(
      (async () => {
        for (;;) {
          const r = await reader.read();
          if (r.done) {
            return;
          }
          got += r.value.byteLength;
        }
      })(),
    ).rejects.toThrow();
    expect(got).toBe(4);
  });

  it("delays an answer, and rejects with the signal's reason when it aborts first", async () => {
    const start = Date.now();
    const res = await serveTransportCase(withAnswer({ kind: "delay", ms: 30, answer: raw })).fetch(
      `${ORIGIN}/api/notes/n1`,
    );
    expect(Date.now() - start).toBeGreaterThanOrEqual(25);
    expect(res.status).toBe(200);
    const ctrl = new AbortController();
    const late = serveTransportCase(withAnswer({ kind: "delay", ms: 10_000, answer: raw })).fetch(
      `${ORIGIN}/api/notes/n1`,
      { signal: ctrl.signal },
    );
    ctrl.abort(new DOMException("stop", "AbortError"));
    await expect(late).rejects.toMatchObject({ name: "AbortError" });
  });

  it("fails a body's read once the request signal aborts", async () => {
    const ctrl = new AbortController();
    const res = await serveTransportCase(withAnswer(raw)).fetch(`${ORIGIN}/api/notes/n1`, {
      signal: ctrl.signal,
    });
    ctrl.abort();
    await expect(res.arrayBuffer()).rejects.toThrow();
  });
});
