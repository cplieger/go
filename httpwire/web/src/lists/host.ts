import { openLine } from "./line.js";
import type { Said } from "./wire.js";

/** What a page says to the shared worker. Without `kinds` it leaves. */
export interface PageSays {
  /** Every list the page shows now. */
  readonly kinds?: readonly string[];
  /** The page has just woken. */
  readonly wake?: boolean;
  /** The line is to be replaced. */
  readonly renew?: boolean;
  /** The account of a line that has turned out to be an old one. */
  readonly replace?: string;
}

/** One line for every page that is attached. `name` is the worker's own, which holds the addresses to ask. */
export function createHost(name: string): (port: MessagePort) => void {
  const [live, now] = JSON.parse(name) as [string, string];
  const pages = new Map<MessagePort, readonly string[]>();
  let last: Said = { here: true };
  const line = openLine(live, now, (m) => {
    last = "at" in m ? m : { here: true };
    for (const port of pages.keys()) {
      port.postMessage(m);
    }
  });
  return (port) => {
    port.onmessage = ({ data }: MessageEvent<PageSays>) => {
      if (data.kinds === undefined) {
        pages.delete(port);
        line.show([...pages.values()].flat());
        return;
      }
      const isNew = !pages.has(port);
      pages.set(port, data.kinds);
      port.postMessage(isNew ? last : { here: true });
      line.show([...pages.values()].flat());
      if (isNew) {
        line.rouse();
      }
      if (data.wake === true) {
        line.wake();
      }
      if (data.renew === true) {
        line.renew();
      }
      if (data.replace !== undefined) {
        line.replace(data.replace);
      }
    };
  };
}
