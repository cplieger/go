/** What a value must look like: k kind, n may be null, e known words (a newer server may send others, they pass), i items, f fields (a name ending in ? may be missing), r a named type. */
export interface Shape { k?: string; n?: 1; e?: readonly string[]; i?: Shape; f?: Readonly<Record<string, Shape>>; r?: string }

export interface CallFacts {
  method: string; path: string; needs: string; query?: readonly string[]; header?: readonly string[];
  body?: 1; match?: 1; out?: Shape;
}

/** A part of a request the server refused, with the values it allows. */
export interface Field { path: string; code: string; min?: number; max?: number; allowed?: string[] }

/** The one form of every refusal. */
export interface Refusal { code: string; message: string; request_id: string; fields?: Field[]; detail?: Record<string, unknown>; retry_after_ms?: number }

/** What a call gives back. It never throws. wrong_input was not sent, wrong_answer names the faulty field, no_answer says that a write may have run. */
export type Result<T, C extends string> =
  | { ok: true; value: T; tag?: string }
  | { ok: false; code: C; refusal: Refusal }
  | { ok: false; code: "wrong_answer"; path: string; wanted: string; got: string }
  | { ok: false; code: "wrong_input"; path: string }
  | { ok: false; code: "no_answer"; reason: unknown };

export interface Options { base?: string; fetch?: typeof fetch; signal?: AbortSignal; headers?: Record<string, string>; tag?: string }

class Fault {
  readonly path: string; readonly wanted: string; readonly got: string;
  constructor(path: string, wanted: string, got: string) { this.path = path; this.wanted = wanted; this.got = got; }
}

const kindOf = (v: unknown): string => v === null ? "null" : Array.isArray(v) ? "array" : typeof v;

function check(v: unknown, s: Shape, at: string, named: Readonly<Record<string, Shape>>): void {
  if (v === null && s.n) return;
  if (s.r) return check(v, named[s.r]!, at, named);
  const wrong = (wanted: string): never => { throw new Fault(at, wanted, kindOf(v)); };
  switch (s.k) {
    case undefined: return;
    case "integer": if (!Number.isSafeInteger(v)) wrong("integer"); return;
    case "string":
      if (typeof v !== "string") wrong("string");
      return;
    case "array":
      if (!Array.isArray(v)) wrong("array");
      (v as unknown[]).forEach((x, n) => check(x, s.i!, `${at}[${n}]`, named));
      return;
    case "object": case "map": {
      if (kindOf(v) !== "object") wrong("object");
      const o = v as Record<string, unknown>;
      if (s.k === "map") { for (const [name, x] of Object.entries(o)) check(x, s.i!, `${at}.${name}`, named); return; }
      for (const [name, f] of Object.entries(s.f!)) {
        const key = name.replace(/\?$/, "");
        if (Object.hasOwn(o, key)) check(o[key], f, at ? `${at}.${key}` : key, named);
        else if (key === name) throw new Fault(at ? `${at}.${key}` : key, f.k ?? f.r ?? "any", "missing");
      }
      return;
    }
    default: if (typeof v !== s.k) wrong(s.k!);
  }
}

export async function send(c: CallFacts, input: Record<string, unknown>, o: Options, version: string, named: Readonly<Record<string, Shape>>): Promise<Result<unknown, string>> {
  const headers: Record<string, string> = { ...o.headers, "Api-Version": version };
  const given = (n: string): unknown => Object.hasOwn(input, n) ? input[n] : undefined;
  let badPath = "";
  const path = c.path.replace(/\{(\w+)\}/g, (_, n: string) => {
    const v = String(given(n) ?? "").toWellFormed();
    if (v === "" || v === "." || v === "..") badPath = n; // an address part the browser would remove
    return encodeURIComponent(v);
  });
  if (badPath) return { ok: false, code: "wrong_input", path: badPath };
  const query = new URLSearchParams();
  for (const n of c.query ?? []) for (const v of [given(n)].flat()) if (v !== undefined) query.append(n, String(v));
  for (const n of c.header ?? []) if (given(n) !== undefined) headers[n] = String(given(n));
  if (c.body) headers["Content-Type"] = "application/json";
  if (c.match) headers["If-Match"] = `"${o.tag ?? ""}"`;
  let res: Response, value: unknown;
  try {
    res = await (o.fetch ?? fetch)((o.base ?? "") + path + (query.size ? `?${query}` : ""), {
      method: c.method, headers, ...(c.body ? { body: JSON.stringify(given("body")) } : {}), ...(o.signal ? { signal: o.signal } : {}),
    });
    const text = await res.text();
    value = text === "" ? undefined : JSON.parse(text);
  } catch (reason) {
    return { ok: false, code: "no_answer", reason };
  }
  if (!res.ok) {
    const r = value as Refusal | undefined;
    if (typeof r?.code === "string") return { ok: false, code: r.code, refusal: r };
    return { ok: false, code: "wrong_answer", path: "", wanted: "a refusal", got: `status ${res.status}` };
  }
  try {
    if (c.out) check(value, c.out, "", named);
  } catch (f) {
    if (f instanceof Fault) return { ok: false, code: "wrong_answer", path: f.path, wanted: f.wanted, got: f.got };
    throw f;
  }
  const tag = res.headers.get("ETag")?.slice(1, -1);
  return { ok: true, value, ...(tag ? { tag } : {}) };
}
