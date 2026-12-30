import type { ReadAnswer, ReadOptions } from "./list.js";
import { accountOf, versionHeader } from "./wire.js";

/** How often a read of several pages begins again when the list changes under it. */
const RESTARTS = 2;

/**
 * A `read` for a list with "Load more": the first `n()` pages, one after another. `one` reads the
 * page after `last`, the first when that is undefined, and answers undefined when `last` was the
 * end. A list that keeps changing meanwhile is shown at the first page's version, so the next word
 * has it read again.
 */
export function pages<T>(
  n: () => number,
  one: (last: T | undefined, o: ReadOptions) => Promise<ReadAnswer<T>> | undefined,
): (o: ReadOptions) => Promise<ReadAnswer<readonly T[]>> {
  return async (o) => {
    for (let restarts = 0; ; restarts++) {
      const data: T[] = [];
      let headers: Headers | undefined;
      let same = true;
      do {
        const a = await one(data.at(-1), o);
        if (a === undefined) {
          break;
        }
        if (!a.ok) {
          return a;
        }
        headers ??= a.headers;
        if (accountOf(a.headers) !== accountOf(headers)) {
          return { ok: false, headers: a.headers };
        }
        same &&= versionHeader(a.headers) === versionHeader(headers);
        data.push(a.data);
      } while (data.length < n() && (same || restarts === RESTARTS));
      if (headers === undefined) {
        return { ok: false };
      }
      if (same || restarts === RESTARTS) {
        return { ok: true, data, headers };
      }
    }
  };
}
