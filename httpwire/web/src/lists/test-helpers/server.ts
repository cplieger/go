import { PASSIVE_HEADER } from "../../headers.js";

/** One request the server saw. */
interface Call {
  readonly what: "live" | "now" | "read";
  /** The lists asked for, or the list read. */
  readonly kinds: readonly string[];
  readonly passive: boolean;
  /** When it came, on the test's clock. */
  readonly at: number;
}

interface OpenLine {
  readonly kinds: readonly string[];
  readonly account: string | null;
  readonly send: (text: string) => void;
  readonly end: () => void;
}

export const LIVE = "/api/lists/live";
export const NOW = "/api/lists/now";

const utf8 = new TextEncoder();

/** What a generated client's read answers. */
type ClientAnswer =
  | { ok: true; status: 200; data: string; headers: Headers }
  | { ok: false; failure: "http"; status: number; code: string; headers: Headers }
  | { ok: false; failure: "unexpected"; status: number; headers: Headers }
  | { ok: false; failure: "network"; status: 0 };

/**
 * A server behind `fetch`, on the test's clock: a word when a line opens, 100 ms after a change and
 * every 15 seconds. The data of a list is its version.
 */
export class Server {
  readonly versions = new Map<string, string>();
  readonly calls: Call[] = [];
  readonly lines = new Set<OpenLine>();
  /** How many calls and lines that were not answered to their end were given up. */
  givenUp = 0;
  /** The raw account hint of every answer; null names none. */
  account: string | null = null;
  /** What becomes of a new line: `held` never answers, `head` answers and stays silent, a number refuses. */
  line: "works" | "held" | "head" | "ends" | number = "works";
  /** What a call of `lists.now` answers. */
  now: "works" | "held" | number = "works";
  /** How long a call of `lists.now` takes after it has looked. */
  late = 0;
  /** What a read of a list answers, by list. */
  readonly reads = new Map<string, "held" | number>();
  /** Whether a refused read is answered by a proxy, with a status alone. */
  bare = false;
  /** How long a read takes. */
  slow = 0;
  /** Lists the caller may not read. */
  readonly secret = new Set<string>();
  /** The version a read names in place of the list's. */
  readonly ahead = new Map<string, string>();

  constructor(...kinds: string[]) {
    for (const k of kinds) {
      this.versions.set(k, "a.1");
    }
    setInterval(() => {
      this.#word();
    }, 15_000);
  }

  /** The list changes; every line says so 100 ms later. */
  change(kind: string, version: string): void {
    this.versions.set(kind, version);
    setTimeout(() => {
      this.#word();
    }, 100);
  }
  /** Says a word at once. */
  say(): void {
    this.#word();
  }
  /** Ends every line. */
  cut(): void {
    for (const l of [...this.lines]) {
      l.end();
    }
  }
  /** Every open line is dead, and nobody is told. */
  stall(): void {
    this.lines.clear();
  }
  count(what: Call["what"], since = 0): number {
    return this.calls.filter((c) => c.what === what && c.at >= since).length;
  }
  /** When each call of `what` came, counted from `from`. */
  times(what: Call["what"], from: number): number[] {
    return this.calls.filter((c) => c.what === what && c.at >= from).map((c) => c.at - from);
  }

  readonly fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    const what = url.pathname === LIVE ? "live" : url.pathname === NOW ? "now" : "read";
    const kinds =
      what === "read" ? [url.pathname.slice("/api/".length)] : url.searchParams.getAll("kind");
    const passive = req.headers.get(PASSIVE_HEADER) === "?1";
    this.calls.push({ what, kinds, passive, at: performance.now() });
    const signal = init?.signal ?? req.signal;
    const does =
      what === "live" ? this.line : what === "now" ? this.now : this.reads.get(kinds[0] ?? "");
    const headers = this.#headers();
    if (what === "read" && this.slow > 0) {
      const version = this.versions.get(kinds[0] ?? "") ?? "";
      await Promise.race([new Promise((r) => setTimeout(r, this.slow)), aborted(signal)]);
      return this.#read(kinds[0] ?? "", version, headers);
    }
    if (does === "held") {
      signal.addEventListener("abort", () => this.givenUp++);
      return aborted(signal);
    }
    if (typeof does === "number") {
      if (what === "read" && !this.bare && (does === 404 || does === 410)) {
        const kind = kinds[0] ?? "";
        headers.set("List-Version", `${kind}="${this.versions.get(kind) ?? ""}"`);
      }
      return reply(null, { status: does, headers });
    }
    if (what === "live") {
      return this.#open(kinds, signal, does === "head", does === "ends");
    }
    if (what === "now") {
      const text = this.#text(kinds);
      if (this.late > 0) {
        await Promise.race([new Promise((r) => setTimeout(r, this.late)), aborted(signal)]);
      }
      return reply(text, { headers });
    }
    return this.#read(kinds[0] ?? "", this.versions.get(kinds[0] ?? "") ?? "", headers);
  };

  /** Reads a list as a generated client does. */
  readonly client = async (
    kind: string,
    o: { readonly signal?: AbortSignal; readonly passive?: true },
  ): Promise<ClientAnswer> => {
    try {
      const res = await fetch(`/api/${kind}`, {
        ...(o.signal && { signal: o.signal }),
        headers: o.passive === true ? { [PASSIVE_HEADER]: "?1" } : {},
      });
      const { status, headers } = res;
      return res.ok
        ? { ok: true, status: 200, data: await res.text(), headers }
        : this.bare
          ? { ok: false, failure: "unexpected", status, headers }
          : { ok: false, failure: "http", status, code: "refused", headers };
    } catch {
      return { ok: false, failure: "network", status: 0 };
    }
  };

  #headers(): Headers {
    return new Headers(this.account === null ? {} : { "Account-Hint": this.account });
  }
  #read(kind: string, version: string, headers: Headers): Response {
    headers.set("List-Version", `${kind}="${this.ahead.get(kind) ?? version}"`);
    return reply(version, { headers });
  }
  #text(kinds: readonly string[]): string {
    const may = kinds.filter((k) => this.versions.has(k) && !this.secret.has(k));
    return JSON.stringify({ at: Object.fromEntries(may.map((k) => [k, this.versions.get(k)])) });
  }
  #word(): void {
    for (const l of this.lines) {
      l.send(`event: lists\ndata: ${this.#text(l.kinds)}\n\n`);
    }
  }
  #open(kinds: readonly string[], signal: AbortSignal, silent: boolean, ends: boolean): Response {
    const lines = this.lines;
    const body = new ReadableStream<Uint8Array>({
      start: (ctl) => {
        if (ends) {
          ctl.close();
          return;
        }
        const l: OpenLine = {
          kinds,
          account: this.account,
          send: (text) => {
            ctl.enqueue(utf8.encode(text));
          },
          end: () => {
            lines.delete(l);
            ctl.close();
          },
        };
        signal.addEventListener("abort", () => {
          lines.delete(l);
          ctl.error(signal.reason);
        });
        if (!silent) {
          lines.add(l);
          l.send(`event: lists\ndata: ${this.#text(kinds)}\n\n`);
        }
      },
    });
    const headers = this.#headers();
    headers.set("Content-Type", "text/event-stream");
    return reply(body, { headers });
  }
}

function aborted(signal: AbortSignal): Promise<never> {
  return new Promise((_, reject) => {
    signal.addEventListener("abort", () => {
      reject(new DOMException("aborted", "AbortError"));
    });
  });
}

/** A `Response` whose body is read in promises alone; Firefox reads a real one in tasks of its own. */
function reply(
  body: string | ReadableStream<Uint8Array> | null,
  { status = 200, headers }: { status?: number; headers: Headers },
): Response {
  const text = typeof body === "string" ? body : "";
  const stream =
    body instanceof ReadableStream
      ? body
      : new ReadableStream<Uint8Array>({
          start(ctl) {
            ctl.enqueue(utf8.encode(text));
            ctl.close();
          },
        });
  return {
    ok: status === 200,
    status,
    headers,
    body: stream,
    text: () => Promise.resolve(text),
  } as unknown as Response;
}
