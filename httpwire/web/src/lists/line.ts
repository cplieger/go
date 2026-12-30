import {
  ASK_MS,
  backoff,
  BEAT_MS,
  FIRST_WORD_MS,
  LINE_AGAIN_MS,
  mono,
  RECENT_MS,
  SILENT_MS,
} from "./times.js";
import { accountOf, ask, MAX_KINDS, MAX_WORD, request, type Said, texts, wordOf } from "./wire.js";

/** Hears at which version each list is, over a line where one works and with plain calls where none does. */
export interface Line {
  /** Listens for these lists; one that is not on the line under way takes a new line. */
  show(kinds: readonly string[]): void;
  /** Ends a pause, so that a page that has just come does not wait it out. */
  rouse(): void;
  /** Takes a new line unless this one was heard from a moment ago: after sleep it can be dead without a sign. */
  wake(): void;
  /** Takes a new line. */
  renew(): void;
  /** Takes a new line if this one still runs for `account`. */
  replace(account: string): void;
  stop(): void;
}

const EVENT = "event: lists\ndata: ";

/** Starts to listen. With `plain` it never opens a line, it only asks. */
export function openLine(live: string, now: string, say: (m: Said) => void, plain = false): Line {
  let want: readonly string[] = [];
  let kinds: readonly string[] = [];
  let way = new AbortController();
  let account: string | null = null;
  let turn = 0; // goes up when what is under way is no longer wanted
  let seen = 0; // the turn the loop is in
  let over = false;
  let none = 0; // lines in a row that never said a word
  let short = 0; // lines in a row that ended before a second word was due
  let failed = 0; // calls in a row that failed
  let lineAt = 0; // when a line is tried again
  let fresh = 0; // when this line began or was last heard from
  let rouse = (): void => undefined;

  const restart = (): void => {
    turn++;
    account = null;
    way.abort();
    rouse();
  };
  const pause = (ms?: number): Promise<void> =>
    new Promise((resolve) => {
      rouse = resolve;
      if (turn !== seen) {
        resolve();
      } else if (ms !== undefined) {
        setTimeout(resolve, ms);
      }
    });

  // Answers whether the line ever said a word: one that did not is no line, whatever ended it.
  async function listen(asked: readonly string[]): Promise<boolean> {
    const mine = (way = new AbortController());
    const end = (): void => {
      mine.abort();
    };
    let limit = setTimeout(end, FIRST_WORD_MS);
    let spoke = false;
    fresh = Date.now();
    try {
      const res = await request(live, asked, mine.signal);
      if (res.status === 401) {
        say({ out: true });
      }
      account = accountOf(res.headers);
      let rest = "";
      for await (const part of texts(res)) {
        const blocks = (rest + part).split("\n\n");
        rest = blocks.pop() ?? "";
        for (const b of blocks) {
          const at = b.startsWith(EVENT) ? wordOf(b.slice(EVENT.length), asked) : undefined;
          if (at !== undefined && !mine.signal.aborted) {
            spoke = true;
            none = 0;
            fresh = Date.now();
            clearTimeout(limit);
            limit = setTimeout(end, SILENT_MS);
            say({ at, account, heardAt: fresh });
          }
        }
        if (rest.length > MAX_WORD) {
          return spoke;
        }
      }
    } catch {
      // Cut, refused or silent: the caller goes on.
    } finally {
      clearTimeout(limit);
      end();
    }
    return spoke;
  }

  async function run(): Promise<void> {
    while (!over) {
      seen = turn;
      kinds = want;
      if (kinds.length === 0) {
        await pause();
        continue;
      }
      if (plain || none >= 2) {
        way = new AbortController();
        const m = await ask(now, kinds, way);
        const ok = m !== undefined && "at" in m;
        if (m !== undefined) {
          say(m);
        }
        if (ok) {
          fresh = Date.now();
          // Calls failed too, so the lines had failed with the whole server and are worth a try.
          lineAt = failed > 0 ? 0 : lineAt;
          failed = 0;
        } else {
          say({ lost: true });
        }
        if (plain || !ok || mono() < lineAt) {
          await pause(ok ? ASK_MS : Math.min(ASK_MS, backoff(failed++)));
          continue;
        }
      }
      const began = mono();
      const spoke = await listen(kinds);
      say({ lost: true });
      if (turn !== seen) {
        continue;
      }
      if (spoke) {
        short = mono() - began < BEAT_MS ? short + 1 : 1;
        await pause(Math.min(ASK_MS, backoff(short - 1)));
      } else if (++none >= 2) {
        lineAt = mono() + LINE_AGAIN_MS;
      } else {
        const t = turn;
        void ask(now, kinds).then((m) => {
          if (m !== undefined && turn === t && none > 0) {
            say(m); // unless a line has spoken since
          }
        });
      }
    }
  }
  void run();

  return {
    show(next) {
      want = [...new Set(next)].sort().slice(0, MAX_KINDS);
      if (want.some((k) => !kinds.includes(k)) || (want.length === 0 && kinds.length > 0)) {
        restart();
      }
    },
    rouse() {
      rouse();
    },
    wake() {
      lineAt = 0;
      failed = 0;
      if (Math.abs(Date.now() - fresh) > RECENT_MS) {
        restart();
      }
    },
    renew: restart,
    replace(old) {
      if (account === old) {
        restart();
      }
    },
    stop() {
      over = true;
      way.abort();
    },
  };
}
