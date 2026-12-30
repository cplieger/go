import { connect } from "./link.js";
import { call, type LiveList, type Page, type Running, runList, type ShownList } from "./list.js";
import { BEAT_MS, LATE_MS, mono } from "./times.js";
import { ask, type At, type Said } from "./wire.js";

/** Where the lists are listened for. */
export interface LiveListsOptions {
  /** The path of the stream that says at which version each list is. */
  readonly live: string;
  /** The path of the plain answer that says the same. */
  readonly now: string;
  /** The served URL of the `@cplieger/httpwire/lists/worker` script. */
  readonly worker: string;
  /**
   * Called once when another account is signed in, or nobody is any more. Every list is cleared
   * and stopped by then, so the page starts again, for example by a reload.
   */
  readonly onAccount?: () => void;
}

/** The lists of one page. */
export interface LiveLists {
  /** Reads and draws a list now, and again whenever the server has another version of it. */
  show<T>(list: LiveList<T>): ShownList;
  /** Stops every list, and stops to listen. */
  close(): void;
}

/** Keeps every list that is shown the same as on the server. */
export function liveLists(o: LiveListsOptions): LiveLists {
  const now = new URL(o.now, document.baseURI).href;
  const lists = new Set<Running>();
  const events = new AbortController();
  let account: string | undefined; // of this page's first answer that named one
  let word: Extract<Said, { at: At }> | undefined; // the last, until it counts
  let at: At = new Map();
  let heardAt = 0;
  let deafSince: number | undefined;
  let late: ReturnType<typeof setTimeout> | undefined;
  let kinds: readonly string[] = [];
  let confirming = false;
  let over = false;

  const link = connect(o.worker, new URL(o.live, document.baseURI).href, now, said);

  function doubt(): void {
    if (kinds.length > 0) {
      deafSince ??= mono();
      for (const l of lists) {
        l.judge();
      }
    }
  }
  // A worker hands on the word it has, which is old when both have slept.
  function hearing(since = Date.now()): void {
    deafSince = undefined;
    clearTimeout(late);
    late = setTimeout(doubt, since + BEAT_MS + LATE_MS - Date.now());
  }
  function tell(wake = false): void {
    const was = kinds;
    kinds = [...new Set([...lists].flatMap((l) => l.kinds()))];
    if (was.length === 0 || kinds.length === 0) {
      hearing(); // nothing was or is listened for, so nothing is late
    }
    if (wake || kinds.join() !== was.join()) {
      link.show(kinds, wake);
    }
    queueMicrotask(heed); // once the read that has just ended is drawn
  }

  function end(changed: boolean): void {
    if (over) {
      return;
    }
    over = true;
    events.abort();
    clearTimeout(late);
    link.close();
    for (const l of lists) {
      l.end(changed);
    }
    lists.clear();
    if (changed) {
      call(() => o.onAccount?.());
    }
  }
  function isMine(theirs: string | null): boolean {
    account ??= theirs ?? undefined;
    if (theirs !== null && theirs !== account) {
      end(true);
    }
    return !over;
  }

  // A word counts when its line runs for this page's account. It can come before the page's first
  // answer says which that is. Where the two differ, a call of the page's own says which is old.
  function heed(): void {
    if (over || word === undefined || (word.account !== null && account === undefined)) {
      return;
    }
    if (word.account !== null && word.account !== account) {
      if (kinds.length > 0) {
        void confirm(word.account);
      }
      return;
    }
    const was = at;
    const back = deafSince !== undefined;
    ({ at, heardAt } = word);
    word = undefined;
    hearing(heardAt);
    for (const l of lists) {
      l.word(was, back);
    }
  }
  async function confirm(theirs: string): Promise<void> {
    if (confirming) {
      return;
    }
    confirming = true;
    const m = await ask(now, kinds);
    confirming = false;
    if (m !== undefined && (!("at" in m) || isMine(m.account))) {
      said(m);
      link.replace(theirs);
    }
  }

  function said(m: Said): void {
    if (over || "here" in m) {
      return;
    }
    if ("out" in m) {
      end(true);
    } else if ("lost" in m) {
      doubt();
    } else {
      word = m;
      heed();
    }
  }

  function wake(): void {
    for (const l of lists) {
      l.wake();
    }
    tell(true);
  }
  const { signal } = events;
  addEventListener("online", wake, { signal });
  addEventListener(
    "pagehide",
    () => {
      link.leave();
    },
    { signal },
  );
  addEventListener(
    "pageshow",
    (ev) => {
      if (ev.persisted) {
        wake();
      }
    },
    { signal },
  );
  document.addEventListener("resume", wake, { signal });
  document.addEventListener(
    "visibilitychange",
    () => {
      if (document.visibilityState === "visible") {
        wake();
      }
    },
    { signal },
  );

  const page: Page = {
    at: () => at,
    heardAt: () => heardAt,
    deafSince: () => deafSince,
    isMine,
    changed: tell,
    renew: () => {
      link.renew();
    },
  };
  return {
    show(list) {
      const l = runList(list, page);
      const stop = (): void => {
        l.end(false);
        if (lists.delete(l)) {
          tell();
        }
      };
      if (over) {
        stop();
      } else {
        lists.add(l);
      }
      return { ...l.shown, stop };
    },
    close() {
      end(false);
    },
  };
}
