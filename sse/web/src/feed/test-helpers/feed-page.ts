import type { LifecycleEvent } from "../../lifecycle.js";
import type { Frame, RevalidateContext } from "../../stream.js";
import { createStream } from "../../stream.js";
import { type TabAttachment, type TabFallback, attachToWorker } from "../../tab.js";
import type { FeedRow, FeedSession } from "../../test-helpers/feed-client.js";
import type { TimingConfig } from "../../timing.js";
import { createVersionMap } from "../../versions.js";
import { createFeed } from "../feed.js";
import type { CatchUp, ChangesAnswer, Feed, FeedOptions, Subscription } from "../types.js";
import { FEED_VERSION } from "../version.js";

/** Every kind's row is the fixture's `{key, value}`. */
type Rows = Record<string, FeedRow>;

/** A full read of one kind: its rows and the headers that seed its read. */
export interface KindRead {
  readonly rows: readonly FeedRow[];
  readonly headers: Headers;
}

/** Where a held re-read waits: before its fetch, between its fetch and its seed, or after its seed. */
type PauseAt = "read" | "seed" | "settle";

interface Pause {
  /** Resolves once the re-read reached the pause. */
  readonly reached: Promise<void>;
  release(): void;
}

/** One `watch`: the rows its sink holds and what the feed asked of it. */
interface Watched {
  readonly kind: string;
  readonly rows: Map<string, string>;
  /** `read` calls, the first read excluded. */
  rereads: number;
  /** `performance.now()` of each `read` call after the first. */
  readonly rereadAt: number[];
  /** Reads after the first that answered and seeded. */
  seeds: number;
  readonly subscription: Subscription;
}

export interface FeedPage {
  readonly feed: Feed<Rows>;
  readonly attachment: TabAttachment;
  readonly frames: Frame[];
  readonly events: LifecycleEvent[];
  readonly wires: string[];
  /** `reconnect()` calls the feed made. */
  readonly reconnects: () => number;
  readonly workers: SharedWorker[];
  /**
   * Watches the kind and resolves once its first read settled: `first` answers that read, or a
   * full read taken then does.
   */
  watch(kind: string, first?: KindRead): Promise<Watched>;
  /** The screen's Retry: `reread()`, resolved once that read settled. */
  reread(watched: Watched): Promise<void>;
  /** Holds the next read of the watch after its first at `at` until it is released. */
  pause(watched: Watched, at: PauseAt): Pause;
  /** Throws from `feed.onFrame`, which the stream runtime reports as `frame_rejected`. */
  readonly throws: () => number;
  /** Sends a test-only message to the newest worker this page spawned. */
  send(message: Readonly<Record<string, unknown>>): void;
  /** While `on`, the page answers no heartbeat of its worker, as one the browser froze. */
  sleep(on: boolean): void;
  /** Stops every watch, then leaves and ends the stream, so a finished test holds no connection. */
  detach(): void;
}

export interface FeedPageOptions {
  readonly session: FeedSession;
  /** Kind to source, as a generated client declares them. */
  readonly kinds: Readonly<Record<string, string>>;
  readonly logged: readonly string[];
  /**
   * The shipped `feed/worker.ts?sharedworker&url`, or `test-helpers/worker-entry.ts` for a page
   * that sets `heartbeatMs` or sends a test message; only a test file can import either.
   */
  readonly workerUrl: string;
  /** Names the SharedWorker: pages with one name share a worker. */
  readonly worker: string;
  /** `false` takes the per-tab fallback. */
  readonly supported?: boolean;
  /** Worker URL query options of `worker-entry.ts` beyond the stream. */
  readonly query?: Readonly<Record<string, string>>;
  readonly coalesceMs?: number;
  readonly random?: () => number;
  /** The feed's backoff timing. */
  readonly timing?: FeedOptions<Rows>["timing"];
  /** How a read that failed settles: rejected, or resolved with no seed (`ok: false`). */
  readonly failedRead?: "reject" | "resolve";
  /** `false` counts the feed's `reconnect()` calls without reconnecting the link. */
  readonly forwardReconnect?: boolean;
  /** The per-tab fallback stream's timing and revalidation. */
  readonly streamTiming?: Partial<TimingConfig>;
  readonly revalidate?: (ctx: RevalidateContext) => Promise<void>;
  /** Worker URL query options of every respawned worker, on top of `query`. */
  readonly respawnQuery?: Readonly<Record<string, string>>;
  /** The tab's and the worker's heartbeat; the watchdog fires after three silent beats. */
  readonly heartbeatMs?: number;
  /**
   * Each respawn takes a new worker name. The OS ending a worker frees its name, while a
   * silenced worker is still alive, so a respawn under its name would reach it again.
   */
  readonly freshRespawn?: boolean;
}

/** A full read of the kind from the session, or null when it fails. */
export async function readKind(session: FeedSession, kind: string): Promise<KindRead | null> {
  try {
    const response = await fetch(`${session.base}/read?kind=${encodeURIComponent(kind)}`);
    if (!response.ok) {
      return null;
    }
    const body = (await response.json()) as { rows: FeedRow[] };
    return { rows: body.rows, headers: response.headers };
  } catch {
    return null;
  }
}

/** The session's stream as the root path the feed worker's `stream` parameter takes. */
export const streamPath = (session: FeedSession): string =>
  `${new URL(session.base).pathname}/events`;

/** The session's `changes.get` as a feed's `catchUp`. */
export function catchUpOf(session: FeedSession): CatchUp<Rows> {
  return async (q, signal) => {
    const params = new URLSearchParams({
      source: q.source,
      epoch: q.epoch,
      since: String(q.since),
      kinds: q.kinds.join(","),
    });
    let response: Response;
    try {
      response = await fetch(`${session.base}/changes?${params.toString()}`, { signal });
    } catch {
      return { ok: false, failure: "retry" };
    }
    if (response.status === 503 || response.status === 429) {
      return { ok: false, failure: "retry" };
    }
    if (!response.ok) {
      return { ok: false, failure: "refused" };
    }
    return { ok: true, answer: (await response.json()) as ChangesAnswer<Rows> };
  };
}

/** A tab of an app on the change feed: `createFeed` fed by `attachToWorker` over a fixture session. */
export function feedPage(opts: FeedPageOptions): FeedPage {
  const frames: Frame[] = [];
  const events: LifecycleEvent[] = [];
  const wires: string[] = [];
  const workers: SharedWorker[] = [];
  let reconnects = 0;
  let throws = 0;
  let attachment: TabAttachment | null = null;
  let asleep = false;
  const options: FeedOptions<Rows> = {
    feedVersion: FEED_VERSION,
    kinds: opts.kinds,
    logged: opts.logged,
    catchUp: catchUpOf(opts.session),
    onWire: (wire) => wires.push(wire),
    reconnect() {
      reconnects++;
      if (opts.forwardReconnect !== false) {
        attachment?.reconnect();
      }
    },
    reset(change) {
      attachment?.reset(change);
    },
    ...(opts.coalesceMs === undefined ? {} : { coalesceMs: opts.coalesceMs }),
    ...(opts.random === undefined ? {} : { random: opts.random }),
    ...(opts.timing === undefined ? {} : { timing: opts.timing }),
  };
  const feed = createFeed(options);
  const onFrame = (frame: Frame): void => {
    frames.push(frame);
    try {
      feed.onFrame(frame);
    } catch (e: unknown) {
      throws++;
      throw e;
    }
  };
  const onLifecycle = (event: LifecycleEvent): void => {
    events.push(event);
  };
  const query = new URLSearchParams({
    stream: streamPath(opts.session),
    ...(opts.heartbeatMs === undefined ? {} : { heartbeat: String(opts.heartbeatMs) }),
    ...opts.query,
  });
  const urlOf = (q: URLSearchParams): string =>
    `${opts.workerUrl}${opts.workerUrl.includes("?") ? "&" : "?"}${q.toString()}`;
  const url = urlOf(query);
  const respawnUrl = urlOf(
    new URLSearchParams({ ...Object.fromEntries(query), ...opts.respawnQuery }),
  );
  attachment = attachToWorker({
    ...(opts.supported === undefined ? {} : { supported: opts.supported }),
    ...(opts.heartbeatMs === undefined ? {} : { heartbeatMs: opts.heartbeatMs }),
    spawn() {
      const name =
        opts.freshRespawn === true && workers.length > 0
          ? `${opts.worker}-respawn-${String(workers.length)}`
          : opts.worker;
      const worker = new SharedWorker(workers.length > 0 ? respawnUrl : url, {
        name,
        type: "module",
      });
      const post = worker.port.postMessage.bind(worker.port);
      worker.port.postMessage = ((message: { readonly type?: string }) => {
        if (!asleep || message.type !== "heartbeat_ack") {
          post(message);
        }
      }) as typeof worker.port.postMessage;
      workers.push(worker);
      return worker;
    },
    fallback(): TabFallback {
      const versions = createVersionMap();
      const headers: Record<string, string> = {};
      const stream = createStream({
        url: `${opts.session.base}/events`,
        versions,
        headers,
        onFrame,
        onLifecycle,
        revalidate: opts.revalidate ?? (() => Promise.resolve()),
        ...(opts.streamTiming === undefined ? {} : { timing: opts.streamTiming }),
      });
      return { stream, versions, headers };
    },
    onFrame,
    onLifecycle,
  });
  const live = attachment;
  const settled = new Map<Watched, Promise<unknown>>();
  const pauses = new Map<Watched, { at: PauseAt; reach: () => void; released: Promise<void> }>();
  const subscriptions: Subscription[] = [];
  return {
    feed,
    attachment: live,
    frames,
    events,
    wires,
    reconnects: () => reconnects,
    workers,
    async watch(kind, given) {
      const rows = new Map<string, string>();
      let subscription: Subscription | null = null;
      let first: KindRead | null | undefined = given;
      const watched: Watched = {
        kind,
        rows,
        rereads: 0,
        rereadAt: [],
        seeds: 0,
        get subscription(): Subscription {
          if (subscription === null) {
            throw new Error("watch has not returned");
          }
          return subscription;
        },
      };
      let reads = 0;
      const read = async (seed: (headers: Headers) => void): Promise<void> => {
        const n = reads++;
        const pause = n === 0 ? undefined : pauses.get(watched);
        if (n > 0) {
          watched.rereads++;
          watched.rereadAt.push(performance.now());
          pauses.delete(watched);
        }
        const wait = async (at: PauseAt): Promise<void> => {
          if (pause?.at === at) {
            pause.reach();
            await pause.released;
          }
        };
        await wait("read");
        const answer = n === 0 && first !== undefined ? first : await readKind(opts.session, kind);
        first = undefined;
        await wait("seed");
        if (answer === null) {
          if (n === 0) {
            throw new Error(`the first read of ${kind} failed`);
          }
          if (opts.failedRead === "reject") {
            throw new Error(`the re-read of ${kind} failed`);
          }
          return;
        }
        rows.clear();
        for (const r of answer.rows) {
          rows.set(r.key, r.value);
        }
        seed(answer.headers);
        if (n > 0) {
          watched.seeds++;
        }
        await wait("settle");
      };
      subscription = feed.watch(kind, {
        upsert(upserts) {
          for (const r of upserts) {
            rows.set(r.key, r.value);
          }
        },
        remove(keys) {
          for (const k of keys) {
            rows.delete(k);
          }
        },
        read(seed) {
          const p = read(seed);
          settled.set(watched, p);
          return p;
        },
        clear() {
          rows.clear();
        },
      });
      subscriptions.push(subscription);
      await settled.get(watched);
      return watched;
    },
    async reread(watched) {
      const before = settled.get(watched);
      watched.subscription.reread();
      const p = settled.get(watched);
      if (p === before) {
        throw new Error("reread started no read");
      }
      await p?.catch(() => undefined);
    },
    pause(watched, at) {
      let reach = (): void => undefined;
      let release = (): void => undefined;
      const reached = new Promise<void>((resolve) => {
        reach = resolve;
      });
      const released = new Promise<void>((resolve) => {
        release = resolve;
      });
      pauses.set(watched, { at, reach, released });
      return { reached, release };
    },
    throws: () => throws,
    send(message) {
      workers[workers.length - 1]?.port.postMessage(message);
    },
    sleep(on) {
      asleep = on;
    },
    detach() {
      for (const s of subscriptions.splice(0)) {
        s.stop();
      }
      pauses.clear();
      live.detach("logout");
    },
  };
}
