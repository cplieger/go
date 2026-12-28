import type { LifecycleEvent } from "../lifecycle.js";
import type { Frame } from "../stream.js";
import type { TabAttachment } from "../tab.js";
import type { TimingConfig } from "../timing.js";

/**
 * The `changes.get` answer: the rows of every asked kind changed since the request's revision. The
 * feed checks it before a sink sees a row; one with a member of another form is reported with
 * `reportError`, and its kinds re-read in full.
 */
export interface ChangesAnswer<R extends Record<string, unknown>> {
  readonly source: string;
  readonly epoch: string;
  readonly rev: number;
  /** The log no longer holds `since`, or the answer would pass its cap: every asked kind re-reads in full. */
  readonly full: boolean;
  readonly upserts: { readonly [K in keyof R]?: readonly R[K][] };
  readonly removed: { readonly [K in keyof R]?: readonly string[] };
  /** Asked kinds with no row form on the wire: each re-reads in full. */
  readonly signals?: readonly string[];
}

/**
 * `retry`: the request may succeed if sent again (network, timeout, a `NoEffect` 429 or 503).
 * `refused`: the server or the client refuses it (invalid, decode, any other http code).
 */
export type CatchUpFailure = "retry" | "refused";

/**
 * Sends one `changes.get` request. The feed aborts `signal` once every subscription the request
 * still answers has stopped, or the connection's view no longer holds its source. Every catch-up
 * is a read the feed starts on its own, so send it with httpwire's `Wire-Passive: ?1`.
 */
export type CatchUp<R extends Record<string, unknown>> = (
  q: {
    readonly source: string;
    readonly epoch: string;
    readonly since: number;
    readonly kinds: readonly string[];
  },
  signal: AbortSignal,
) => Promise<
  | { readonly ok: true; readonly answer: ChangesAnswer<R> }
  | { readonly ok: false; readonly failure: CatchUpFailure }
>;

/** Where one subscription's changes go. A sink's keyed `upsert` and `remove` tolerate a repeat delivery of a row. */
export interface FeedSink<Row> {
  upsert?(rows: readonly Row[]): void;
  remove?(keys: readonly string[]): void;
  /**
   * Reads the kind in full and returns that read's promise, calling `seed` with each response's
   * headers (every page's) before it settles; a call after it settled or `signal` aborted is
   * ignored. A read that rejects, throws, or settles with no `seed` call has failed, and the
   * feed makes it again on the backoff curve while the subscription stands. Pages by
   * keyset or a stable snapshot, or restarts an offset traversal when the collection changed;
   * stages pages by key, shows them only once the read succeeded unaborted, passes `signal` to
   * its requests and commits no row once it aborted: the feed aborts a read of a lost source.
   * `passive` is false for the first read of a `watch` and for `reread()`, the reads a view or a
   * person asks for, and true for every read the feed starts on its own (a re-read a frame or a
   * catch-up calls for, a retry after a failed read): send a passive read with httpwire's
   * `Wire-Passive: ?1` (`PASSIVE_HEADER`), so the server counts it as a poll, not activity.
   */
  read(
    seed: (headers: Headers) => void,
    signal: AbortSignal,
    opts: { readonly passive: boolean },
  ): PromiseLike<unknown>;
  /** Drops every row the sink shows: its source left the connection's view. */
  clear(): void;
}

/** The stream every tab shares through the shipped `@cplieger/sse/feed/worker` entry. */
export interface FeedStream {
  /** The stream's root-relative path, such as `/api/events`. */
  readonly path: string;
  /** The entry's served URL: the app bundle's `BUNDLE_URLS` value for it. */
  readonly worker: string;
  /** How the worker loads; default `"classic"`, as a webbundle `Classic` entry is built. */
  readonly type?: WorkerType;
  /**
   * Receives the tab's lifecycle records, from the shared stream or the tab's own: `state` for a
   * connection status, with `tab_attached` for the one a tab finds when it joins a running stream,
   * and `auth_lost` for a credential the server no longer takes.
   */
  readonly onLifecycle?: (ev: LifecycleEvent) => void;
}

/**
 * `reconnect`: the app attaches the stream itself and passes each frame to `onFrame`. `stream`:
 * `createFeed` attaches the tab to the shared worker, or to its own stream where there is no
 * `SharedWorker`.
 */
export type FeedOptions<R extends Record<string, unknown>> = FeedOptionsBase<R> &
  (
    | {
        /** Reconnects the stream, keeping its cursor; called once per lost-track episode. */
        readonly reconnect: () => void;
        /** Called by `reset(change)` with its `change`: the app's `TabAttachment.reset(change)`. */
        readonly reset: (change: string) => void;
        readonly stream?: never;
      }
    | { readonly stream: FeedStream; readonly reconnect?: never; readonly reset?: never }
  );

interface FeedOptionsBase<R extends Record<string, unknown>> {
  /** The generated `FEED_VERSION`; `createFeed` throws `FeedVersionMismatch` unless it is this package's. */
  readonly feedVersion: number;
  /** The generated `KINDS`: each kind's source. */
  readonly kinds: Readonly<Record<string, string>>;
  /** The generated `LOGGED_SOURCES`: the sources a catch-up can read. */
  readonly logged: readonly string[];
  readonly catchUp: CatchUp<R>;
  /** How long frames gather before one catch-up or re-read: default 50, 0 to 1,000. */
  readonly coalesceMs?: number;
  /** Receives each listening frame's `wire`, the version of the server's API such as `3.4`, in any feed format, before anything else is read. A throw is reported with `reportError`. */
  readonly onWire?: (serverVersion: string) => void;
  /** A failed read's backoff curve; default `DEFAULT_TIMING`'s. */
  readonly timing?: Pick<TimingConfig, "baseMs" | "capMs">;
  /** In [0, 1): the backoff's jitter; default `Math.random`. */
  readonly random?: () => number;
}

export interface Subscription {
  /** The sink no longer listens; a read in flight is aborted. */
  stop(): void;
  /**
   * Reads the kind again at once, as a screen's Retry does. Does nothing while a read is in
   * flight or after `stop()`; during a failed read's backoff wait it ends the wait.
   */
  reread(): void;
}

export interface Feed<R extends Record<string, unknown>> {
  /**
   * Starts the kind's first read through `sink.read` before it returns. Throws `RangeError` for
   * an undeclared kind.
   */
  watch<K extends string>(kind: K, sink: FeedSink<K extends keyof R ? R[K] : never>): Subscription;
  /**
   * `true` when the frame was the feed's (`changed` or `listening`). Throws for a feed frame that
   * loses track (it fails the parse, or is a `changed` frame on another epoch than its source's),
   * so the stream runtime reports it; a frame written in another feed format never throws.
   */
  onFrame(frame: Frame): boolean;
  /** Called after each applied listening frame of `source`; returns the unsubscribe. */
  onListening(source: string, listener: () => void): () => void;
  /**
   * Called after each frame the feed took: one `onFrame` returned `true` for without throwing,
   * on whichever path it arrived (the app's `onFrame`, the shared worker, the fallback stream).
   * `frame` is the delivered frame itself, not a copy: a listener must not mutate it. A
   * `listening` frame of another feed format, or a `changed` frame of an undeclared source, is
   * taken and reported though it changes nothing. Returns the unsubscribe.
   */
  onDelivered(listener: (frame: Frame) => void): () => void;
  /**
   * For an account change: aborts every read and catch-up, forgets each source's epoch and floors
   * and each subscription's position, calls each sink's `clear()`, starts each subscription's full
   * read, then resets the stream (`stream`'s attachment's `reset(change)`, else the app's `reset`).
   * A seed or answer of a read or catch-up from before the call is ignored. Each tab calls it from
   * its own transport's account-change announcement with the generation that announcement carries,
   * the same in every tab; `change` is compared only for equality and passed to no other tab.
   */
  reset(change: string): void;
  /** This tab's attachment to the stream `stream` named; null when the app attaches it itself. */
  readonly attachment: TabAttachment | null;
}
