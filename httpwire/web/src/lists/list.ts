import { backoff, DOUBT_MS, GAP_MS, HIDDEN_GAP_MS, mono, READ_MS, SLOW_GAP_MS } from "./times.js";
import { accountOf, type At, runOf, versionsOf } from "./wire.js";

/** What `read` hands to the call it makes. */
export interface ReadOptions {
  /** Aborted when the answer is no longer wanted. */
  readonly signal: AbortSignal;
  /** Set on a read that the page makes by itself, which is sent as `Wire-Passive: ?1`. */
  readonly passive?: true;
}

/** What a read answers, which a generated client's result fits. */
export type ReadAnswer<T> =
  | { readonly ok: true; readonly data: T; readonly headers: Headers }
  | {
      readonly ok: false;
      readonly status?: number;
      /**
       * The code of the app's refusal. An answer without one is not from the app but from what
       * stands before it, such as a proxy while the app is away, and refuses nothing.
       */
      readonly code?: string;
      readonly headers?: Headers;
    };

/** Whether a list is right, and since when. */
export interface ListState {
  /**
   * `current`: it shows what the server has. `behind`: the page has not been able to say so for 5
   * seconds. `refused`: it may not be read, or is not there, and is cleared.
   */
  readonly is: "current" | "behind" | "refused";
  /** When the list was last known to be right, or was refused, in Unix milliseconds. */
  readonly since: number;
}

/** How a `now()` ended. */
export type NowResult =
  { readonly ok: true } | { readonly ok: false; readonly why: "refused" | "failed" | "stopped" };

/** A list to show. */
export interface LiveList<T> {
  /** Reads the list with `o`. An answer that is not `ok`, a throw, and 10 seconds without an answer count as failed. */
  readonly read: (o: ReadOptions) => Promise<ReadAnswer<T>>;
  /** Shows what a read brought. */
  readonly draw: (data: T) => void;
  /** Shows nothing: the list was refused, or the account has changed. */
  readonly clear: () => void;
  /** Called when `is` changes, and when `since` does while the list is not current. */
  readonly onState?: (s: ListState) => void;
}

/** A list that is shown. */
export interface ShownList {
  state(): ListState;
  /** Reads the list, and settles when that read is on the screen or answers why not. It never rejects. */
  now(): Promise<NowResult>;
  /** Ends it: nothing is drawn or cleared after this. */
  stop(): void;
}

/** What a list knows of the page it is on. */
export interface Page {
  /** The last word, a new map each time. */
  at(): At;
  /** When that came, on the wall. */
  heardAt(): number;
  /** Since when no word can be relied on, on the clock for waits; undefined while one can. */
  deafSince(): number | undefined;
  /** Whether an answer of the page's own is still for its account; if not, everything has ended. */
  isMine(account: string | null): boolean;
  /** The list has other kinds than before. */
  changed(): void;
  /**
   * The line under way will not do: the caller may read what they could not, which it learns only
   * with its next beat, or it leads to a server that is gone.
   */
  renew(): void;
}

/** A list at work, as the page drives it. */
export interface Running {
  readonly shown: Omit<ShownList, "stop">;
  kinds(): readonly string[];
  /** A word has come: `was` is the one before, and `back` says that none could be relied on until now. */
  word(was: At, back: boolean): void;
  /** Somebody looks again, or the network is back. */
  wake(): void;
  judge(): void;
  end(clear: boolean): void;
}

const REFUSED: ReadonlySet<number | undefined> = new Set([401, 403, 404, 410]);

/** Runs the app's code, whose fault is reported and stops nothing here. */
export function call(f: () => void): void {
  try {
    f();
  } catch (err) {
    reportError(err);
  }
}

type Waiting = ((r: NowResult) => void)[];

function settle(waiting: Waiting, r: NowResult): void {
  for (const done of waiting.splice(0)) {
    done(r);
  }
}

/** Reads and draws one list whenever a word names another version than the one shown. */
export function runList<T>(list: LiveList<T>, page: Page): Running {
  let kinds: readonly string[] = [];
  let versions: ReadonlyMap<string, string> | undefined; // of what is drawn
  let way: AbortController | undefined; // of the read under way
  let first = true;
  let due = true;
  let over = false;
  let fails = 0;
  let again = 0; // no read before this; below 0 while nobody has asked since the last one began
  let started = -Infinity;
  let gap = GAP_MS; // grows while each read is followed at once by the next one
  let asOf = Date.now();
  let doubt: number | undefined = mono();
  let refused: number | undefined;
  let state: ListState = { is: "current", since: asOf };
  let next: ReturnType<typeof setTimeout> | undefined;
  let later: ReturnType<typeof setTimeout> | undefined;
  const asking: Waiting = []; // answered by the read under way
  const asked: Waiting = []; // answered by the one after it

  function judge(): void {
    clearTimeout(later);
    const left = Math.min(doubt ?? Infinity, page.deafSince() ?? Infinity) + DOUBT_MS - mono();
    const is = refused !== undefined ? "refused" : left <= 0 ? "behind" : "current";
    if (is === "current" && left < Infinity) {
      later = setTimeout(judge, left);
    }
    const was = state;
    const s = (state = { is, since: refused ?? asOf });
    if (is !== was.is || (is !== "current" && s.since !== was.since)) {
      call(() => list.onState?.(s));
    }
  }

  function go(): void {
    clearTimeout(next);
    if (over || way !== undefined || !(due || asked.length > 0)) {
      return;
    }
    const least = document.visibilityState === "hidden" ? Math.max(HIDDEN_GAP_MS, gap) : gap;
    const wait = Math.max(started + (asked.length > 0 ? GAP_MS : least), again) - mono();
    if (wait > 0) {
      next = setTimeout(go, wait);
    } else {
      void read();
    }
  }

  function refuse(): void {
    way?.abort();
    way = undefined;
    versions = undefined;
    doubt = undefined;
    due = false;
    fails = 0;
    if (refused === undefined) {
      refused = Date.now();
      call(list.clear);
    }
    settle(asking, { ok: false, why: "refused" });
  }

  // What the last word means for this list. A read that ends asks again if one came meanwhile.
  function heed(): void {
    const at = page.at();
    const said = kinds.map((k) => at.get(k));
    if (said.includes(null)) {
      refuse();
    } else if (kinds.length === 0) {
      return;
    } else if (kinds.every((k, i) => versions?.get(k) === said[i])) {
      asOf = Math.max(asOf, page.heardAt());
      if (fails === 0) {
        doubt = undefined;
        due = false;
      }
    } else {
      doubt ??= mono();
      due ||= !said.includes(undefined); // undefined: this word is from before the list was asked for
    }
  }

  async function answer(o: ReadOptions): Promise<ReadAnswer<T>> {
    try {
      return await list.read(o);
    } catch {
      return { ok: false };
    }
  }

  async function read(): Promise<void> {
    const mine = (way = new AbortController());
    const { signal } = mine;
    const before = page.at();
    const began = Date.now();
    const used = first || asked.length > 0;
    asking.push(...asked.splice(0));
    first = due = false;
    again = -1;
    const close = mono() - started < 2 * gap;
    gap = close && !used ? Math.min(2 * gap, SLOW_GAP_MS) : GAP_MS;
    started = mono();
    const limit = setTimeout(() => {
      mine.abort();
    }, READ_MS);
    const a = await Promise.race([
      answer(used ? { signal } : { signal, passive: true }),
      new Promise<ReadAnswer<T>>((resolve) => {
        signal.addEventListener("abort", () => {
          resolve({ ok: false });
        });
      }),
    ]);
    clearTimeout(limit);
    if (way !== mine || !page.isMine(accountOf(a.headers))) {
      return;
    }
    const got = a.ok ? versionsOf(a.headers) : undefined;
    const said = page.at() !== before; // meanwhile
    if (said && got !== undefined && [...got.keys()].some((k) => page.at().get(k) === null)) {
      kinds = [...got.keys()];
      page.changed();
      refuse();
    } else if (a.ok && got !== undefined) {
      versions = got;
      kinds = [...got.keys()];
      asOf = began;
      fails = 0;
      // Not every browser ends the line to a server that was killed.
      const gone = [...got].some(([k, v]) => {
        const w = before.get(k);
        return typeof w === "string" && runOf(w) !== runOf(v);
      });
      if (refused !== undefined || (gone && !said)) {
        page.renew();
      }
      doubt = refused = undefined;
      page.changed();
      call(() => {
        list.draw(a.data);
      });
      settle(asking, { ok: true });
      if (said) {
        heed();
      }
    } else if (!a.ok && a.code !== undefined && REFUSED.has(a.status)) {
      const at = a.headers && versionsOf(a.headers);
      refuse();
      if (at !== undefined) {
        versions = at; // it is not there: another version can bring it
        kinds = [...at.keys()];
        page.changed();
      }
    } else {
      if (a.ok && fails === 0) {
        reportError(new Error("liveLists: a read's answer names no list in List-Version"));
      }
      doubt ??= mono();
      const wait = backoff(fails++);
      again = again < 0 ? mono() + wait : 0;
      due = true;
      settle(asking, { ok: false, why: "failed" });
    }
    if (!over) {
      way = undefined;
      judge();
      go();
    }
  }

  judge();
  queueMicrotask(go); // so that a now() right after show() is answered by the first read

  return {
    shown: {
      state: () => state,
      now: () =>
        new Promise((resolve) => {
          if (over) {
            resolve({ ok: false, why: "stopped" });
            return;
          }
          asked.push(resolve);
          again = 0;
          go();
        }),
    },
    kinds: () => kinds,
    word(was, back) {
      if (back || kinds.some((k) => was.get(k) !== page.at().get(k))) {
        again = 0;
      }
      heed();
      judge();
      go();
    },
    wake() {
      if (refused !== undefined || fails > 0) {
        again = 0;
        due = true;
      }
      go();
    },
    judge,
    end(clear) {
      over = true;
      clearTimeout(next);
      clearTimeout(later);
      way?.abort();
      way = undefined;
      if (clear) {
        call(list.clear);
      }
      settle(asking, { ok: false, why: "stopped" });
      settle(asked, { ok: false, why: "stopped" });
    },
  };
}
