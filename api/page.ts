/** What a value must look like: k kind, n may be null, e known words (a newer server may send others, they pass), i items, f fields (a name ending in ? may be missing), r a named type, l and h the lowest and highest value of a number, length of a text or count of a list. Only what is sent is held to l and h, by the server; a form can stop there itself. */
export interface Shape { k?: string; n?: 1; e?: readonly string[]; i?: Shape; f?: Readonly<Record<string, Shape>>; r?: string; l?: number; h?: number }

export interface CallFacts {
  method: string; path: string; needs: string; query?: readonly string[]; header?: readonly string[];
  /** The kinds of change (changes.watch) after which its answer is old. */
  shows?: readonly string[];
  /** What it gives when that is no JSON value. */
  gives?: "file" | "stream" | "socket" | "redirect" | "form"; types?: readonly string[];
  /** So many ms the server may wait before it answers. */
  hold?: number;
  body?: 1; upload?: 1; match?: 1; once?: 1; out?: Shape;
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
    case "number": if (!Number.isFinite(v)) wrong("number"); return;
    default: if (typeof v !== s.k) wrong(s.k!);
  }
}

/** The path and query of a call, or the name of the part the browser would remove. */
function locate(c: CallFacts, input: Record<string, unknown>): { at: string } | { bad: string } {
  let bad = "";
  const path = c.path.replace(/\{(\w+)\}/g, (_, n: string) => {
    const v = String(own(input, n) ?? "").toWellFormed();
    if (v === "" || v === "." || v === ".." || /[\/\\]/.test(v)) bad = n; // the browser or the server's front would not take it
    return encodeURIComponent(v);
  });
  if (bad) return { bad };
  const query = new URLSearchParams();
  for (const n of c.query ?? []) for (const v of [own(input, n)].flat()) if (v !== undefined && v !== null) query.append(n, String(v));
  return { at: path + (query.size ? `?${query}` : "") };
}

const own = (o: Record<string, unknown>, n: string): unknown => Object.hasOwn(o, n) ? o[n] : undefined;

/** An ETag without its quotes; a proxy that compresses marks it with W/. */
const tagOf = (res: Response): string | undefined => /^(?:W\/)?"(.*)"$/.exec(res.headers.get("ETag") ?? "")?.[1];

type Statuses = Readonly<Record<string, { readonly status: number }>>;

/** A refusal is one only in its form and with the status its code has; anything else comes from somebody in between. */
async function refusalOf(res: Response, known: Statuses): Promise<Result<never, string>> {
  const r = await res.json().catch(() => undefined) as Refusal | undefined;
  if (typeof r?.code === "string" && typeof r.message === "string" && typeof r.request_id === "string" && (r.fields === undefined || Array.isArray(r.fields))
    && (Object.hasOwn(known, r.code) ? known[r.code]!.status === res.status : true)) return { ok: false, code: r.code, refusal: r };
  return { ok: false, code: "wrong_answer", path: "", wanted: "a refusal", got: `status ${res.status}` };
}

/** Whose page this is, as the server said first. All it sends later is meant for them: when somebody else signs in beside it, the server refuses with other_caller, and the page is to be loaded anew. */
let mine = "";
const byCookie = (headers: Headers): boolean => !headers.has("Authorization");
const mean = (headers: Headers): void => { if (mine && byCookie(headers) && !headers.has("Api-Caller")) headers.set("Api-Caller", mine); };
const learn = (headers: Headers, res: Response): void => { if (!mine && byCookie(headers)) mine = res.headers.get("Api-Caller") ?? ""; };

/** A redirect is never one of ours: a sign-in in front of the app, or a wrong address. A write must not follow it. */
const away = (res: Response): boolean => res.type === "opaqueredirect" || (res.status >= 300 && res.status < 400);

const wrong = (f: unknown): Result<never, string> => f instanceof Fault
  ? { ok: false, code: "wrong_answer", path: f.path, wanted: f.wanted, got: f.got }
  : { ok: false, code: "wrong_answer", path: "", wanted: "an answer as described", got: String(f) };

export async function send(c: CallFacts, input: Record<string, unknown>, o: Options, version: string, named: Readonly<Record<string, Shape>>, known: Statuses): Promise<Result<unknown, string>> {
  const to = locate(c, input);
  if ("bad" in to) return { ok: false, code: "wrong_input", path: to.bad };
  let headers: Headers, body: BodyInit | undefined, part = "headers";
  try {
    headers = new Headers(o.headers);
    headers.set("Api-Version", version);
    mean(headers);
    for (part of c.header ?? []) if (own(input, part) !== undefined) headers.set(part, String(own(input, part)));
    if (c.match) headers.set(part = "If-Match", `"${o.tag ?? ""}"`);
    if (c.once && !headers.has("Idempotency-Key")) headers.set("Idempotency-Key", crypto.randomUUID());
    part = "body";
    if (c.body) { headers.set("Content-Type", "application/json"); body = JSON.stringify(own(input, "body")); }
    if (c.upload) { const b = own(input, "body") as Blob; headers.set("Content-Type", b.type || "application/octet-stream"); body = b; }
  } catch {
    return { ok: false, code: "wrong_input", path: part };
  }
  // A lost line can hang for minutes. Large content takes the time it takes.
  const patience = c.upload || c.gives === "file" ? 0 : (c.once ? 20_000 : 60_000) + (c.hold ?? 0);
  let res: Response, file: Blob | undefined, text = "";
  for (let again = c.once ? 2 : 0; ; again--) {
    try {
      const ends = [...(o.signal ? [o.signal] : []), ...(patience ? [AbortSignal.timeout(patience)] : [])];
      res = await (o.fetch ?? fetch)((o.base ?? "") + to.at, {
        method: c.method, headers, redirect: "manual", ...(body !== undefined ? { body } : {}), ...(ends.length ? { signal: AbortSignal.any(ends) } : {}),
      });
      if (away(res)) return { ok: false, code: "no_answer", reason: new Error("sent to another address") };
      learn(headers, res);
      if (!res.ok) return await refusalOf(res, known);
      if (c.gives === "file") file = await res.blob();
      else text = await res.text();
      break;
    } catch (reason) {
      if (again === 0 || o.signal?.aborted) return { ok: false, code: "no_answer", reason };
      await new Promise((go) => setTimeout(go, 1000 * (3 - again))); // a phone's line comes back within seconds
    }
  }
  let value: unknown = file;
  try {
    if (file) {
      const type = res.headers.get("Content-Type") ?? "";
      if (!c.types?.some((t) => t.split(";")[0] === type.split(";")[0])) throw new Fault("", c.types?.join(" or ") ?? "", type);
    } else if (text !== "") value = JSON.parse(text);
    if (c.out) check(value, c.out, "", named);
  } catch (f) {
    return wrong(f);
  }
  const tag = tagOf(res);
  return { ok: true, value, ...(tag ? { tag } : {}) };
}

/** The address of a call for a picture, a video, a download link or a WebSocket; "" when a part of it is empty. */
export function locateFor(c: CallFacts, input: Record<string, unknown>, base = ""): string {
  const to = locate(c, input);
  return "bad" in to ? "" : base + to.at;
}

export interface WatchOptions extends Omit<Options, "signal" | "tag"> {
  /** Keep the line also while nobody looks at the page. */
  whileHidden?: boolean;
  /** Called each time the line is gone although it should not be: what you show may be old until the next message. It comes back by itself. */
  broken?: () => void;
  /** Called once when it ends for good: the server refuses, or an answer is wrong. */
  ended?: (why: Result<never, string>) => void;
}

/** Runs a function of the page; its fault goes to the console and stops nothing here. */
const safely = (f: () => void): void => { try { f(); } catch (e) { setTimeout(() => { throw e; }); } };

const silence = 45_000; // the server says something every 15 s

/** Follows a stream until the function it returns is called. It comes back by itself after a break and goes on after the last message that had a position. */
export function follow(c: CallFacts, input: Record<string, unknown>, each: (message: unknown) => void, o: WatchOptions, version: string, named: Readonly<Record<string, Shape>>, known: Statuses): () => void {
  let stopped = false, tries = 0, last = "", line: AbortController | undefined, wake: (() => void) | undefined;
  const page = typeof document === "undefined" ? undefined : document;
  const hidden = (): boolean => !o.whileHidden && page?.visibilityState === "hidden";
  const looked = (): void => { if (hidden()) line?.abort(); else wake?.(); };
  const pause = (ms: number): Promise<void> => new Promise((go) => {
    const t = ms > 0 ? setTimeout(() => go(), ms) : undefined;
    wake = () => { clearTimeout(t); go(); };
  });
  const end = (why?: Result<never, string>): void => {
    if (stopped) return;
    stopped = true;
    page?.removeEventListener("visibilitychange", looked);
    line?.abort();
    wake?.();
    if (why) safely(() => o.ended?.(why));
  };
  const once = async (): Promise<number> => {
    const to = locate(c, input);
    if ("bad" in to) { end({ ok: false, code: "wrong_input", path: to.bad }); return 0; }
    const from = last ? `${to.at.includes("?") ? "&" : "?"}after=${encodeURIComponent(last)}` : "";
    const quiet = new AbortController();
    line = quiet;
    let timer = setTimeout(() => quiet.abort(), silence);
    let headers: Headers;
    try { headers = new Headers(o.headers); } catch { end({ ok: false, code: "wrong_input", path: "headers" }); return 0; }
    try {
      headers.set("Api-Version", version);
      headers.set("Accept", "text/event-stream");
      mean(headers);
      const res = await (o.fetch ?? fetch)((o.base ?? "") + to.at + from, { headers, redirect: "manual", signal: quiet.signal });
      if (!res.ok || !res.body) {
        const why = await refusalOf(res, known);
        if (!why.ok && why.code === "invalid_next" && last) { last = ""; return 0; } // the place is gone: begin again
        if (res.status < 500 && res.status !== 429) end(why);
        return !why.ok && "refusal" in why ? why.refusal.retry_after_ms ?? 0 : 0;
      }
      const text = res.body.pipeThrough(new TextDecoderStream()).getReader();
      for (let rest = "", data = "", id = last; ;) {
        const got = await text.read();
        if (got.done) return 0;
        clearTimeout(timer);
        timer = setTimeout(() => quiet.abort(), silence);
        tries = 0;
        const lines = (rest + got.value).split("\n");
        rest = lines.pop()!;
        for (const l of lines) {
          if (l.startsWith("data: ")) data += l.slice(6);
          else if (l.startsWith("id: ")) id = l.slice(4);
          else if (l === "" && data !== "") {
            let message: unknown;
            try {
              message = JSON.parse(data);
              if (c.out) check(message, c.out, "", named);
            } catch (f) { end(wrong(f)); return 0; } // it would come again and again
            data = "";
            if (stopped) return 0;
            safely(() => each(message));
            last = id;
          }
        }
      }
    } catch {
      return 0; // the line broke
    } finally {
      clearTimeout(timer);
      quiet.abort();
    }
  };
  page?.addEventListener("visibilitychange", looked);
  void (async () => {
    while (!stopped) {
      if (hidden()) { await pause(0); continue; }
      const wait = await once();
      if (stopped || hidden()) continue;
      safely(() => o.broken?.());
      await pause(Math.max(wait, Math.min(30_000, 500 * 2 ** tries++) * (0.5 + Math.random() / 2)));
    }
  })();
  return () => end();
}
