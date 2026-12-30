/** How long a new line, or a plain call, may take to say its first word. */
export const FIRST_WORD_MS = 4000;
/** The server's beat: a word comes at least this often. The page asks its worker for a sign of life as often. */
export const BEAT_MS = 15_000;
/** A line without a word for this long is dead: two beats and a little. */
export const SILENT_MS = 35_000;
/** How often plain calls ask where there is no line. */
export const ASK_MS = 3000;
/** How long plain calls ask before a line is tried again. */
export const LINE_AGAIN_MS = 60_000;
/** A line younger than this, or one that said a word since, is kept when a page wakes. */
export const RECENT_MS = 2000;
/** How long a shared worker may take to answer before another one is taken. */
export const WORKER_MS = 2000;
/** A word this much later than the beat makes the page doubt. */
export const LATE_MS = 5000;
/** How old a doubt is before the page says it. */
export const DOUBT_MS = 5000;
/** How long one read may take. */
export const READ_MS = 10_000;
/** The least time from the start of one read of a list to the next: while somebody looks, and while nobody does. */
export const GAP_MS = 250;
export const HIDDEN_GAP_MS = 1000;
/** The longest that time grows to while a list keeps changing, below `DOUBT_MS`: such a list is not behind. */
export const SLOW_GAP_MS = 4000;

/** The wait after failure number `n`, counted from 0: 500 ms doubling to 30 s, less up to half so that pages spread out. */
export function backoff(n: number): number {
  return Math.min(30_000, 500 * 2 ** n) * (1 - Math.random() / 2);
}

/** A clock for waits. The one on the wall can be set back. */
export function mono(): number {
  return performance.now();
}
