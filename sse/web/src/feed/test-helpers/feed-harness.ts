import { vi } from "vitest";
import type { Frame } from "../../stream.js";
import { createFeed } from "../feed.js";
import type {
  CatchUp,
  ChangesAnswer,
  CatchUpFailure,
  Feed,
  FeedOptions,
  FeedSink,
  Subscription,
} from "../types.js";
import { FEED_VERSION } from "../version.js";
import { encodeChanged, encodeListening, formatPosition } from "./wire-encode.js";
import { KINDS, LOGGED_SOURCES } from "./generated-client.js";

export const E1 = "9f2c4e1a7b3d5f60819a2b3c4d5e6f70";
export const E2 = "41ab0c9d8e7f6a5b4c3d2e1f00112233";

interface Row {
  readonly id: string;
}
type Rows = Readonly<Record<"2fa" | "budgets" | "runs" | "queue" | "settings", Row>>;

interface SourceFloors {
  readonly source: string;
  readonly epoch: string;
  readonly floors: Readonly<Record<string, number>>;
}

export function listening(
  sources: readonly SourceFloors[],
  wire: string | null = null,
  feed: number = FEED_VERSION,
): Frame {
  const data = encodeListening(
    {
      wire,
      sources: sources.map((s) => ({
        source: s.source,
        epoch: s.epoch,
        floors: new Map(Object.entries(s.floors)),
      })),
    },
    feed,
  );
  return { type: "listening", data, id: null };
}

export function changed(
  source: string,
  epoch: string,
  rev: number,
  kinds: readonly string[],
): Frame {
  return { type: "changed", data: encodeChanged({ source, epoch, rev, kinds }), id: null };
}

/** Response headers carrying a Feed-Position of each `[source, epoch, rev]`. */
export function position(...ps: readonly (readonly [string, string, number])[]): Headers {
  const h = new Headers();
  if (ps.length > 0) {
    h.set(
      "Feed-Position",
      formatPosition(ps.map(([source, epoch, rev]) => ({ source, epoch, rev }))),
    );
  }
  return h;
}

interface Deferred<T> {
  readonly promise: Promise<T>;
  resolve(v: T): void;
  reject(e: unknown): void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

type CatchUpResult = Awaited<ReturnType<CatchUp<Rows>>>;

interface CatchUpCall {
  readonly q: Parameters<CatchUp<Rows>>[0];
  readonly signal: AbortSignal;
  readonly result: Deferred<CatchUpResult>;
  answer(a: Partial<ChangesAnswer<Rows>> & { readonly rev: number }): Promise<void>;
  fail(failure: CatchUpFailure): Promise<void>;
}

/** One `read` call, which the test seeds and settles in any order: `resolve` without a seed is a failed read. */
interface Read {
  seed(headers: Headers): void;
  readonly signal: AbortSignal;
  /** The `passive` flag the feed passed. */
  readonly passive: boolean;
  resolve(): void;
  reject(e: unknown): void;
  /** Seeds each of `pages` in order, resolves, and lets the feed settle the read. */
  answer(...pages: readonly Headers[]): Promise<void>;
}

/** A sink that records every call (`read`, `upsert`, `remove`, `clear`); each `read` returns a read the test settles. */
export interface RecordingSink extends FeedSink<Row> {
  readonly log: string[];
  readonly reads: Read[];
  readonly upserted: Row[];
  readonly removed: string[];
}

export function sink(
  opts: { readonly upsert?: boolean; readonly remove?: boolean } = {},
): RecordingSink {
  const log: string[] = [];
  const reads: Read[] = [];
  const upserted: Row[] = [];
  const removed: string[] = [];
  const s: RecordingSink = {
    log,
    reads,
    upserted,
    removed,
    read(seed, signal, { passive }) {
      log.push("read");
      const d = deferred<undefined>();
      const read: Read = {
        seed,
        signal,
        passive,
        resolve: () => {
          d.resolve(undefined);
        },
        reject: d.reject,
        async answer(...pages) {
          for (const p of pages) {
            seed(p);
          }
          d.resolve(undefined);
          await settle();
        },
      };
      reads.push(read);
      return d.promise;
    },
    clear() {
      log.push("clear");
    },
  };
  if (opts.remove !== false) {
    s.remove = (keys: readonly string[]): void => {
      log.push(`remove ${keys.join(",")}`);
      removed.push(...keys);
    };
  }
  if (opts.upsert !== false) {
    s.upsert = (rows: readonly Row[]): void => {
      log.push(`upsert ${rows.map((r) => r.id).join(",")}`);
      upserted.push(...rows);
    };
  }
  return s;
}

/** The newest read `s` was asked for. */
export function lastRead(s: RecordingSink): Read {
  const r = s.reads.at(-1);
  if (r === undefined) {
    throw new Error("the sink was asked for no read");
  }
  return r;
}

/** Watches `kind` and answers its first read with `pages`, as a screen's first load does. */
export async function watchAt(
  feed: Feed<Rows>,
  kind: string,
  s: RecordingSink,
  ...pages: readonly Headers[]
): Promise<Subscription> {
  const sub = feed.watch(kind, s);
  await lastRead(s).answer(...pages);
  return sub;
}

/**
 * A sink whose every `read` fails at once, or every read after a first that seeds `first`;
 * `times` holds the fake clock at each call.
 */
export function failingSink(
  how: "reject" | "noseed" = "reject",
  first?: Headers,
): FeedSink<Row> & { readonly times: number[] } {
  const times: number[] = [];
  return {
    times,
    upsert() {
      // Rows are not this sink's subject.
    },
    read(seed) {
      times.push(Date.now());
      if (first !== undefined && times.length === 1) {
        seed(first);
        return Promise.resolve();
      }
      return how === "reject" ? Promise.reject(new Error("read failed")) : Promise.resolve();
    },
    clear() {
      // Rows are not this sink's subject.
    },
  };
}

/** Lets every settled promise run its continuations. */
export async function settle(): Promise<void> {
  await vi.advanceTimersByTimeAsync(0);
}
export async function advance(ms: number): Promise<void> {
  await vi.advanceTimersByTimeAsync(ms);
}

/** Sends one `changed` frame for `kind` every 10 ms, each at the next revision, until the clock reads `to`. */
export function bumper(
  feed: Feed<Rows>,
  kind: string,
  source: string,
  epoch: string,
  rev = 1_000,
): (to: number) => Promise<void> {
  let next = rev;
  return async (to) => {
    while (Date.now() < to) {
      await advance(10);
      feed.onFrame(changed(source, epoch, ++next, [kind]));
    }
  };
}

export interface Harness {
  readonly feed: Feed<Rows>;
  readonly calls: CatchUpCall[];
  readonly reconnect: ReturnType<typeof vi.fn<() => void>>;
  readonly reset: ReturnType<typeof vi.fn<(change: string) => void>>;
  readonly wires: string[];
}

export function harness(over: Partial<Omit<FeedOptions<Rows>, "stream">> = {}): Harness {
  const calls: CatchUpCall[] = [];
  const wires: string[] = [];
  const reconnect = vi.fn<() => void>();
  const reset = vi.fn<(change: string) => void>();
  const catchUp: CatchUp<Rows> = (q, signal) => {
    const result = deferred<CatchUpResult>();
    calls.push({
      q,
      signal,
      result,
      async answer(a) {
        result.resolve({
          ok: true,
          answer: {
            source: q.source,
            epoch: q.epoch,
            full: false,
            upserts: {},
            removed: {},
            ...a,
          },
        });
        await settle();
      },
      async fail(failure) {
        result.resolve({ ok: false, failure });
        await settle();
      },
    });
    return result.promise;
  };
  const feed = createFeed<Rows>({
    feedVersion: FEED_VERSION,
    kinds: KINDS,
    logged: LOGGED_SOURCES,
    catchUp,
    reconnect,
    reset,
    onWire: (w) => wires.push(w),
    ...over,
  });
  return { feed, calls, reconnect, reset, wires };
}
