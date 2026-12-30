import type { PageSays } from "./host.js";
import { type Line, openLine } from "./line.js";
import { BEAT_MS, WORKER_MS } from "./times.js";
import type { Said } from "./wire.js";

/** How one page hears: through the shared worker, or by itself. */
export interface Link {
  /** Listens for these lists; `wake` when the page has just woken. */
  show(kinds: readonly string[], wake: boolean): void;
  /** Has the line replaced. */
  renew(): void;
  /** Has the line replaced if it still runs for `account`. */
  replace(account: string): void;
  /** Says that the page goes; `show` brings it back. */
  leave(): void;
  close(): void;
}

/**
 * Attaches to the shared worker, or asks by itself where there is none: a line for each tab would
 * take the few connections a browser opens to one server without HTTPS.
 */
export function connect(worker: string, live: string, now: string, said: (m: Said) => void): Link {
  let kinds: readonly string[] = [];
  let port: MessagePort | undefined;
  let alone: Line | undefined;
  let silent = 0; // workers in a row that did not answer
  let limit: ReturnType<typeof setTimeout> | undefined;

  const send = (more: PageSays): void => {
    if (port !== undefined) {
      port.postMessage({ kinds, ...more } satisfies PageSays);
      limit ??= setTimeout(gone, WORKER_MS);
    }
  };
  const leave = (): void => {
    clearTimeout(limit);
    limit = undefined;
    port?.postMessage({} satisfies PageSays);
  };
  const drop = (): void => {
    leave();
    port?.close();
    port = undefined;
  };
  const beat = setInterval(() => {
    send({});
  }, BEAT_MS);

  function byItself(): void {
    drop();
    alone = openLine(live, now, said, true);
    alone.show(kinds);
  }
  function attach(): void {
    try {
      const w = new SharedWorker(worker, { type: "module", name: JSON.stringify([live, now]) });
      const mine = (port = w.port);
      w.onerror = () => {
        if (port === mine) {
          byItself();
        }
      };
      mine.onmessage = ({ data }: MessageEvent<Said>) => {
        clearTimeout(limit);
        limit = undefined;
        silent = 0;
        said(data);
      };
      send({});
    } catch {
      byItself();
    }
  }
  // A phone ends a worker without a sign, so silence is all there is to go by.
  function gone(): void {
    drop();
    if (++silent >= 3) {
      byItself();
    } else {
      attach();
    }
  }
  attach();

  return {
    show(next, wake) {
      kinds = next;
      if (alone === undefined) {
        send({ wake });
        return;
      }
      alone.show(kinds);
      if (wake) {
        alone.wake();
      }
    },
    renew() {
      send({ renew: true });
    },
    replace(account) {
      send({ replace: account });
    },
    leave,
    close() {
      clearInterval(beat);
      drop();
      alone?.stop();
    },
  };
}
