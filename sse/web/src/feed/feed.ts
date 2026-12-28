import { jitter } from "../reducer.js";
import type { Frame } from "../stream.js";
import { createStream } from "../stream.js";
import { type SharedWorkerLike, type TabAttachment, attachToWorker } from "../tab.js";
import { DEFAULT_TIMING } from "../timing.js";
import { createVersionMap } from "../versions.js";
import { rootPath } from "./stream-path.js";
import type {
  CatchUp,
  ChangesAnswer,
  Feed,
  FeedOptions,
  FeedSink,
  FeedStream,
  Subscription,
} from "./types.js";
import { FEED_VERSION, FeedVersionMismatch } from "./version.js";
import type { ChangedFrame, ListeningFrame } from "./wire.js";
import {
  MAX_REV,
  parseChanged,
  parseListening,
  parsePosition,
  validEpoch,
  validKind,
  validSource,
} from "./wire.js";

const DEFAULT_COALESCE_MS = 50;
const MAX_COALESCE_MS = 1_000;
/** One name for every tab: the worker URL, which carries the stream path, tells feeds apart. */
const WORKER_NAME = "@cplieger/sse/feed";
/**
 * Not the document's base: createFeed may run with none, and the sentinel has no query or
 * fragment, so the check sees only what the worker string carries.
 */
const ENTRY_CHECK_BASE = "https://feed.invalid";

interface Watermark {
  readonly epoch: string;
  readonly rev: number;
}

/** One `sink.read` call: the fold of its seeds, which settles into the subscription's position. */
interface Read {
  readonly controller: AbortController;
  /** A page carried no position for the source. */
  missing: boolean;
  /** The lowest seed on the one epoch its pages named, or `"two"` once they named two. */
  at: Watermark | "two" | null;
  /** A frame of its kind or source arrived while it was in flight. */
  dirty: boolean;
  /** Where its source stood when it began: a server that is up to date answers no less. */
  readonly from: Watermark | null;
}

interface Sub {
  readonly kind: string;
  readonly src: Src;
  readonly sink: FeedSink<unknown>;
  watermark: Watermark | null;
  marked: boolean;
  /** A full read is owed once the source's retry wait ends, whatever its frames say. */
  due: boolean;
  /** The read in flight: frames only mark the subscription until it settles. */
  read: Read | null;
  /** An other-epoch read was read again at once since the source's last listening frame. */
  otherEpochStaled: boolean;
  /** A full read a catch-up called for has not come back up to date: the next waits on the curve. */
  behind: boolean;
  /** Consecutive reads that gave no position, or one from before a frame; any other resets it. */
  failures: number;
  /** The backoff wait before the next of them. */
  wait: ReturnType<typeof setTimeout> | null;
  stopped: boolean;
}

/** A subscription an in-flight answer still applies to: `holds` decides it. */
type Held = Sub & { watermark: Watermark };

interface Flight {
  readonly epoch: string;
  readonly since: number;
  /** The highest floor of its kinds when it was sent: a server that is up to date answers it. */
  readonly floor: number;
  /** The subscriptions its answer applies to: one the feed starts reading leaves it. */
  readonly subs: Set<Sub>;
  readonly controller: AbortController;
}

interface Src {
  readonly name: string;
  readonly logged: boolean;
  epoch: string | null;
  /** The epoch its rows were read under, kept through a lost track, where `epoch` is not. */
  shown: string | null;
  floors: Map<string, number>;
  readonly subs: Set<Sub>;
  timer: ReturnType<typeof setTimeout> | null;
  inFlight: Flight | null;
  again: boolean;
  /** Consecutive catch-ups that failed as `retry` or answered from before a frame. */
  retries: number;
  /** The backoff wait after such a catch-up: none of the source's goes out during it. */
  retryWait: ReturnType<typeof setTimeout> | null;
}

type ByKind<T> = Readonly<Record<string, readonly T[] | undefined>>;

const own = <T>(table: ByKind<T>, kind: string): readonly T[] =>
  (Object.hasOwn(table, kind) ? table[kind] : undefined) ?? [];

const isObject = (v: unknown): v is Readonly<Record<string, unknown>> =>
  typeof v === "object" && v !== null && !Array.isArray(v);
const isText = (v: unknown): v is string => typeof v === "string";

/**
 * What makes a catch-up answer unusable, by member and never by value; null when every member the
 * feed reads is sound. A row's own form is the app's decoder's to check. `revision` below `since`
 * is refused on the request's epoch only: another epoch numbers anew.
 */
function answerFault(answer: unknown, source: string, flight: Flight): string | null {
  if (!isObject(answer)) {
    return "it is no object";
  }
  const { epoch, rev, signals, upserts, removed } = answer;
  if (answer["source"] !== source) {
    return "source is not the one asked for";
  }
  if (!isText(epoch) || !validEpoch(epoch)) {
    return "epoch is not an epoch";
  }
  if (!Number.isSafeInteger(rev) || (rev as number) < 0 || (rev as number) > MAX_REV) {
    return "rev is not a revision";
  }
  if (epoch === flight.epoch && (rev as number) < flight.since) {
    return "rev is before the one asked from";
  }
  if (typeof answer["full"] !== "boolean") {
    return "full is not true or false";
  }
  if (signals !== undefined && !(Array.isArray(signals) && signals.every(isText))) {
    return "signals is not a list of kinds";
  }
  if (!isObject(upserts) || !Object.values(upserts).every(Array.isArray)) {
    return "upserts is not a list of rows for each kind";
  }
  if (
    !isObject(removed) ||
    !Object.values(removed).every((keys) => Array.isArray(keys) && keys.every(isText))
  ) {
    return "removed is not a list of keys for each kind";
  }
  return null;
}

type SharedWorkerCtor = new (
  url: string,
  options: { readonly name: string; readonly type: WorkerType },
) => SharedWorkerLike;

// webbundle writes neither a fragment nor a stream parameter, so either means a misconfigured
// entry URL; refused rather than repaired. Every option refusal names the option and its rule,
// never its value: a URL can carry credentials, and a name outside its grammar is unchecked text.
function checkWorker(worker: string): void {
  let url: URL;
  try {
    url = new URL(worker, ENTRY_CHECK_BASE);
  } catch {
    throw new RangeError("createFeed: stream.worker is not a URL");
  }
  // An empty fragment leaves `hash` empty.
  if (url.href.includes("#")) {
    throw new RangeError("createFeed: stream.worker has a fragment");
  }
  if (url.searchParams.has("stream")) {
    throw new RangeError('createFeed: stream.worker has its own "stream" parameter');
  }
}

// The fallback takes no revalidation, as the entry's host takes none: the listening frame decides.
function attachStream(s: FeedStream, onFrame: (frame: Frame) => boolean): TabAttachment {
  const type = s.type ?? "classic";
  const onLifecycle = s.onLifecycle === undefined ? {} : { onLifecycle: s.onLifecycle };
  return attachToWorker({
    spawn: () => {
      // Both exist only in a page, as SharedWorker is exposed to Window alone
      // (https://html.spec.whatwg.org/multipage/workers.html#sharedworker), and attachToWorker
      // spawns only where SharedWorker is present.
      const page = globalThis as unknown as {
        readonly SharedWorker: SharedWorkerCtor;
        readonly document: { readonly baseURI: string };
      };
      const url = new URL(s.worker, page.document.baseURI);
      url.searchParams.set("stream", s.path);
      return new page.SharedWorker(url.href, { name: WORKER_NAME, type });
    },
    fallback() {
      const versions = createVersionMap();
      const headers: Record<string, string> = {};
      const stream = createStream({
        url: s.path,
        versions,
        headers,
        onFrame,
        ...onLifecycle,
        revalidate: () => Promise.resolve(),
      });
      return { stream, versions, headers };
    },
    onFrame,
    ...onLifecycle,
  });
}

/**
 * Builds the change feed of one tab. Throws `FeedVersionMismatch` when `o.feedVersion` is not
 * `FEED_VERSION`, then `RangeError` for a `coalesceMs` outside 0 to 1,000, a kind, source or
 * logged name outside its grammar, a `stream.path` that is not root-relative, or a `stream.worker`
 * that is not a URL or has a fragment or its own `stream` parameter; the error names the option
 * (a `logged` index, a `kinds` entry's index in `Object.entries` order), never its value. With
 * `stream`, it attaches the tab before it returns.
 */
export function createFeed<R extends Record<string, unknown>>(o: FeedOptions<R>): Feed<R> {
  type CatchUpResult = Awaited<ReturnType<CatchUp<R>>>;
  if (o.feedVersion !== FEED_VERSION) {
    throw new FeedVersionMismatch(o.feedVersion, FEED_VERSION);
  }
  const coalesceMs = o.coalesceMs ?? DEFAULT_COALESCE_MS;
  if (!(coalesceMs >= 0 && coalesceMs <= MAX_COALESCE_MS)) {
    throw new RangeError("createFeed: coalesceMs is not a number from 0 to 1,000");
  }
  if (o.stream !== undefined && !rootPath(o.stream.path)) {
    throw new RangeError("createFeed: stream.path is not a root-relative path");
  }
  if (o.stream !== undefined) {
    checkWorker(o.stream.worker);
  }
  for (const [i, name] of o.logged.entries()) {
    if (!validSource(name)) {
      throw new RangeError(`createFeed: logged[${String(i)}] is not a source name`);
    }
  }
  const logged = new Set(o.logged);
  const sources = new Map<string, Src>();
  const kindSource = new Map<string, Src>();
  for (const [i, [kind, source]] of Object.entries(o.kinds).entries()) {
    if (!validKind(kind)) {
      throw new RangeError(`createFeed: kinds entry ${String(i)} is not a kind name`);
    }
    if (!validSource(source)) {
      throw new RangeError(`createFeed: kinds entry ${String(i)} names no source name`);
    }
    let src = sources.get(source);
    if (src === undefined) {
      src = {
        name: source,
        logged: logged.has(source),
        epoch: null,
        shown: null,
        floors: new Map(),
        subs: new Set(),
        timer: null,
        inFlight: null,
        again: false,
        retries: 0,
        retryWait: null,
      };
      sources.set(source, src);
    }
    kindSource.set(kind, src);
  }
  const listeners = new Map<string, Set<() => void>>();
  const delivered = new Set<(frame: Frame) => void>();
  // Rule 8. `otherFormat`: the newest listening frame was written in another feed format.
  // `lostTrack`: the sources whose next valid listening frame ends the lost-track episode, or
  // `null` outside one; a connection's frame ends it whatever it names.
  let otherFormat = false;
  let lostTrack: Set<Src> | null = null;
  const timing = {
    baseMs: o.timing?.baseMs ?? DEFAULT_TIMING.baseMs,
    capMs: o.timing?.capMs ?? DEFAULT_TIMING.capMs,
  };
  const random = o.random ?? Math.random;
  let attachment: TabAttachment | null = null;
  const reconnect =
    o.stream === undefined
      ? o.reconnect
      : () => {
          attachment?.reconnect();
        };
  const resetStream =
    o.stream === undefined
      ? o.reset
      : (change: string) => {
          attachment?.reset(change);
        };

  // The wait after the nth consecutive failure: the stream runtime's reconnect delay for attempt n.
  function backoff(n: number): number {
    return Math.max(coalesceMs, jitter(n - 1, random(), timing));
  }

  function endWait(sub: Sub): void {
    if (sub.wait !== null) {
      clearTimeout(sub.wait);
      sub.wait = null;
    }
  }

  function positionOf(src: Src, headers: Headers): Watermark | null {
    const value = headers.get("Feed-Position");
    const parsed = value === null ? null : parsePosition(value);
    const p = parsed?.ok === true ? parsed.positions.find((m) => m.source === src.name) : undefined;
    return p === undefined ? null : { epoch: p.epoch, rev: p.rev };
  }

  function schedule(src: Src): void {
    src.timer ??= setTimeout(() => {
      src.timer = null;
      flush(src);
    }, coalesceMs);
  }

  function mark(sub: Sub): void {
    sub.marked = true;
    schedule(sub.src);
  }

  function floorOf(src: Src, kind: string): number {
    return src.floors.get(kind) ?? 0;
  }

  function compare(sub: Sub, wm: Watermark): void {
    if (wm.rev >= floorOf(sub.src, sub.kind)) {
      sub.marked = false;
    } else {
      mark(sub);
    }
  }

  // Rule 1. A position before the source's first listening frame waits for that frame.
  function check(sub: Sub, wm: Watermark, from: Watermark | null): void {
    sub.watermark = wm;
    const { src } = sub;
    if (src.epoch !== null && wm.epoch !== src.epoch) {
      otherEpoch(sub);
      return;
    }
    const late = from?.epoch === wm.epoch && wm.rev < from.rev;
    if (late && !src.logged) {
      // The server answered from before a frame it had sent, so reading at once may give the same.
      waitToRead(sub);
      return;
    }
    if (!late) {
      upToDate(sub);
    }
    if (src.epoch !== null) {
      compare(sub, wm);
    }
  }

  function upToDate(sub: Sub): void {
    sub.failures = 0;
    sub.behind = false;
  }

  // The full read a catch-up calls for: at once, or on the curve when the last one it called for
  // did not come back up to date.
  function readFor(sub: Sub): void {
    if (sub.behind) {
      waitToRead(sub);
    } else {
      sub.behind = true;
      stale(sub);
    }
  }

  // The first such read since the source's listening frame is read again at once, a later one on
  // the curve: the server may have moved on, with its listening frame still under way.
  function otherEpoch(sub: Sub): void {
    if (sub.otherEpochStaled) {
      waitToRead(sub);
    } else {
      sub.otherEpochStaled = true;
      stale(sub);
    }
  }

  // Reads the subscription again after its next step on the curve, unless a listening frame or
  // reread() does so earlier.
  function waitToRead(sub: Sub): void {
    sub.failures++;
    sub.wait = setTimeout(() => {
      sub.wait = null;
      if (sub.src.retryWait === null) {
        stale(sub);
      } else {
        sub.due = true;
      }
    }, backoff(sub.failures));
  }

  function fold(r: Read, wm: Watermark | null): void {
    if (wm === null) {
      r.missing = true;
    } else if (r.at === null) {
      r.at = wm;
    } else if (r.at !== "two") {
      r.at = r.at.epoch !== wm.epoch ? "two" : wm.rev < r.at.rev ? wm : r.at;
    }
  }

  // Every read the feed starts on its own is passive; only watch's first read and reread() pass
  // false.
  function stale(sub: Sub, passive = true): void {
    endWait(sub);
    // A replaced read left running could still commit rows the new one does not vouch for.
    sub.read?.controller.abort();
    sub.watermark = null;
    sub.marked = false;
    sub.due = false;
    // After the reset above: leaving may flush the source, which must not ask for this sub.
    leaveFlight(sub);
    const { src } = sub;
    const from = src.epoch === null ? null : { epoch: src.epoch, rev: floorOf(src, sub.kind) };
    const controller = new AbortController();
    const r: Read = { controller, missing: false, at: null, dirty: false, from };
    sub.read = r;
    // A seed after the read settled or aborted folds into a read nothing reads again.
    const seed = (headers: Headers): void => {
      fold(r, positionOf(sub.src, headers));
    };
    let read: PromiseLike<unknown>;
    try {
      read = sub.sink.read(seed, r.controller.signal, { passive });
    } catch {
      // A throw is a failed read, whatever it seeded.
      read = Promise.reject(new Error("feed: sink.read threw"));
    }
    Promise.resolve(read).then(
      () => {
        settleRead(sub, r, true);
      },
      () => {
        settleRead(sub, r, false);
      },
    );
  }

  function settleRead(sub: Sub, r: Read, ok: boolean): void {
    if (sub.read !== r) {
      return;
    }
    sub.read = null;
    if (!ok || (!r.missing && r.at === null)) {
      waitToRead(sub);
      return;
    }
    sub.marked = false;
    if (r.at === "two") {
      otherEpoch(sub);
    } else if (r.missing) {
      sub.failures = 0;
      if (r.dirty) {
        mark(sub);
      }
    } else if (r.at !== null) {
      check(sub, r.at, r.from);
    }
  }

  // Rule 3's check of one subscription of a kind a frame names. A watermark on another epoch is a
  // seed rule 1 holds for the source's next listening frame.
  function touch(sub: Sub): void {
    const wm = sub.watermark;
    if (sub.read !== null) {
      sub.marked = true;
      sub.read.dirty = true;
    } else if (wm === null) {
      mark(sub);
    } else if (wm.epoch === sub.src.epoch) {
      compare(sub, wm);
    }
  }

  // Rules 4 and 6: after coalesceMs, one catch-up of the source's marked subscriptions, and one
  // stale() for each marked one a catch-up cannot answer.
  function flush(src: Src): void {
    // A retry wait holds every subscription of the source, a no-watermark one's stale() included.
    if (src.retryWait !== null) {
      return;
    }
    const ask: Sub[] = [];
    for (const sub of src.subs) {
      if (sub.due) {
        stale(sub);
      } else if (!sub.marked || sub.read !== null || sub.wait !== null) {
        continue;
      } else if (sub.watermark === null || !src.logged) {
        stale(sub);
      } else if (sub.watermark.epoch === src.epoch) {
        ask.push(sub);
      }
    }
    if (ask.length === 0 || src.epoch === null) {
      return;
    }
    if (src.inFlight !== null) {
      src.again = true;
      return;
    }
    send(src, src.epoch, ask);
  }

  function send(src: Src, epoch: string, subs: readonly Sub[]): void {
    const kinds = [...new Set(subs.map((s) => s.kind))].sort();
    const since = Math.min(...subs.map((s) => s.watermark?.rev ?? 0));
    for (const s of subs) {
      s.marked = false;
    }
    const floor = Math.max(...kinds.map((k) => floorOf(src, k)));
    const controller = new AbortController();
    const flight: Flight = { epoch, since, floor, subs: new Set(subs), controller };
    src.inFlight = flight;
    let answer: Promise<CatchUpResult>;
    try {
      answer = o.catchUp({ source: src.name, epoch, since, kinds }, flight.controller.signal);
    } catch {
      answer = Promise.resolve({ ok: false, failure: "retry" });
    }
    answer.then(
      (r) => {
        settleCatchUp(src, flight, r);
      },
      () => {
        settleCatchUp(src, flight, { ok: false, failure: "retry" });
      },
    );
  }

  // A later flight may be in flight already: a sink's callback can stop this one's last
  // subscription mid-settle, and stop() ends it and sends the queued catch-up.
  function endFlight(src: Src, flight: Flight): void {
    if (src.inFlight !== flight) {
      return;
    }
    src.inFlight = null;
    if (src.again) {
      src.again = false;
      if (src.timer !== null) {
        clearTimeout(src.timer);
        src.timer = null;
      }
      flush(src);
    }
  }

  // A flight that serves no subscription would hold back the source's next catch-up.
  function leaveFlight(sub: Sub): void {
    const flight = sub.src.inFlight;
    if (flight?.subs.delete(sub) === true && flight.subs.size === 0) {
      flight.controller.abort();
      endFlight(sub.src, flight);
    }
  }

  function holds(s: Sub, flight: Flight): s is Held {
    return !s.stopped && s.watermark?.epoch === flight.epoch;
  }

  // Checked at each subscription's turn: a sink's callback may stop or re-read a later one.
  function eachHeld(flight: Flight, fn: (s: Held) => void): void {
    for (const s of flight.subs) {
      if (holds(s, flight)) {
        fn(s);
      }
    }
  }

  function settleCatchUp(src: Src, flight: Flight, r: CatchUpResult): void {
    if (flight.controller.signal.aborted) {
      return;
    }
    // The source's epoch moved or was forgotten since the request: its listening frame decides.
    if (src.epoch !== flight.epoch) {
      endFlight(src, flight);
      return;
    }
    try {
      const fault = r.ok ? answerFault(r.answer, src.name, flight) : null;
      if (fault !== null) {
        reportError(new Error(`feed: the catch-up answer is refused: ${fault}`));
      }
      if (r.ok && fault === null && r.answer.epoch === flight.epoch) {
        if (r.answer.rev < flight.floor) {
          // Its rows are right, but asking at once may give the same answer again.
          waitToAsk(src);
        } else {
          src.retries = 0;
        }
        applyAnswer(flight, r.answer);
      } else if (r.ok || r.failure === "refused") {
        // Rule 5: an answer on another epoch cannot be placed in the request's numbering, so it is
        // one of the server that restored the source, and each list reads in full.
        const moved = r.ok && fault === null;
        src.retries = 0;
        eachHeld(flight, (s) => {
          s.otherEpochStaled ||= moved;
          readFor(s);
        });
      } else {
        waitToAsk(src);
        eachHeld(flight, (s) => {
          s.marked = true;
        });
      }
    } finally {
      endFlight(src, flight);
    }
  }

  function waitToAsk(src: Src): void {
    src.retries++;
    src.retryWait = setTimeout(() => {
      src.retryWait = null;
      flush(src);
    }, backoff(src.retries));
  }

  // Rule 5, for an answer on the request's epoch.
  function applyAnswer(flight: Flight, a: ChangesAnswer<R>): void {
    if (a.full) {
      eachHeld(flight, (s) => {
        if (!newer(s, a.rev)) {
          readFor(s);
        }
      });
      return;
    }
    const signals = new Set(a.signals ?? []);
    const upserts = a.upserts as ByKind<unknown>;
    const removed = a.removed as ByKind<string>;
    eachHeld(flight, (s) => {
      try {
        applyRows(
          s,
          flight.epoch,
          a.rev,
          signals.has(s.kind),
          own(upserts, s.kind),
          own(removed, s.kind),
        );
      } catch (e: unknown) {
        reportError(e);
        if (!s.stopped && s.read === null) {
          readFor(s);
        }
      }
    });
  }

  // A seed newer than the answer already holds the answer's rows or newer ones: it needs neither
  // them nor a read, only its own comparison.
  function newer(s: Held, rev: number): boolean {
    if (s.watermark.rev <= rev) {
      return false;
    }
    compare(s, s.watermark);
    return true;
  }

  // A sink that cannot take the answer's rows of its kind (no upsert, or removals and no remove)
  // is re-read: moving its watermark would show rows the answer changed as covered.
  function applyRows(
    s: Held,
    epoch: string,
    rev: number,
    signal: boolean,
    rows: readonly unknown[],
    keys: readonly string[],
  ): void {
    const sink = s.sink;
    if (newer(s, rev)) {
      return;
    }
    if (signal || sink.upsert === undefined || (keys.length > 0 && sink.remove === undefined)) {
      readFor(s);
      return;
    }
    const wm = s.watermark;
    // The sink's own upsert may stop or re-read it, and that read then decides it.
    const untouched = (): boolean => !s.stopped && s.watermark === wm;
    if (rows.length > 0) {
      sink.upsert(rows);
    }
    if (keys.length > 0 && untouched()) {
      sink.remove?.(keys);
    }
    if (untouched()) {
      s.watermark = { epoch, rev };
      upToDate(s);
      compare(s, s.watermark);
    }
  }

  // An app callback's throw is reported, never left to stop the frame that called it.
  function callApp(fn: () => void): void {
    try {
      fn();
    } catch (e: unknown) {
      reportError(e);
    }
  }

  // Every subscription waits as before the source's first listening frame (rule 1), so nothing
  // scheduled under the old floors is sent. A running retry wait ends with nothing marked to send.
  function forget(): void {
    for (const src of sources.values()) {
      src.epoch = null;
      src.floors = new Map();
      src.again = false;
      if (src.timer !== null) {
        clearTimeout(src.timer);
        src.timer = null;
      }
      for (const sub of src.subs) {
        sub.marked = false;
      }
    }
  }

  // Throws so the stream runtime reports the frame as rejected.
  function loseTrack(reason: string): never {
    const known = [...sources.values()].filter((s) => s.epoch !== null);
    const first = lostTrack === null;
    lostTrack = new Set([...(lostTrack ?? []), ...known]);
    forget();
    if (first) {
      callApp(reconnect);
    }
    throw new Error(`feed: ${reason}`);
  }

  function onListeningData(data: string): void {
    const r = parseListening(data);
    const wire = r.frozen?.wire ?? null;
    if (wire !== null && o.onWire !== undefined) {
      const onWire = o.onWire;
      callApp(() => {
        onWire(wire);
      });
    }
    if (r.kind === "other_format") {
      if (!otherFormat) {
        otherFormat = true;
        forget();
      }
      return;
    }
    if (otherFormat && r.frozen === null) {
      return;
    }
    otherFormat = false;
    if (r.kind === "invalid") {
      loseTrack(r.reason);
    }
    onListeningFrame(r.listening);
  }

  function onChangedData(data: string): void {
    if (otherFormat) {
      return;
    }
    const r = parseChanged(data);
    if (!r.ok) {
      loseTrack(r.reason);
    }
    onChangedFrame(r.changed);
  }

  function onListeningFrame(l: ListeningFrame): void {
    const applied: string[] = [];
    for (const ls of l.sources) {
      const src = sources.get(ls.source);
      if (src === undefined) {
        continue;
      }
      const floors = [...ls.floors].filter(([k]) => kindSource.get(k) === src);
      // A connection's view may have narrowed under the same source name: what was read or is
      // being read under the old epoch may hold rows the new view withholds.
      const moved = l.wire !== null && src.shown !== null && src.shown !== ls.epoch;
      if (moved) {
        lose(src);
      }
      src.shown = ls.epoch;
      if (src.retryWait !== null) {
        clearTimeout(src.retryWait);
        src.retryWait = null;
      }
      if (src.epoch === ls.epoch) {
        for (const [k, f] of floors) {
          src.floors.set(k, Math.max(f, src.floors.get(k) ?? 0));
        }
      } else {
        src.epoch = ls.epoch;
        src.floors = new Map(floors);
      }
      for (const sub of src.subs) {
        sub.otherEpochStaled = false;
        const wm = sub.watermark;
        if (wm?.epoch === src.epoch && sub.wait !== null) {
          // Its read was ahead of this frame, which names the epoch the read found.
          endWait(sub);
          sub.failures = 0;
        }
        if (moved) {
          sub.otherEpochStaled = true;
          stale(sub);
        } else if (sub.wait !== null) {
          stale(sub);
        } else if (sub.read === null && wm !== null && wm.epoch !== src.epoch) {
          sub.otherEpochStaled = true;
          stale(sub);
        } else {
          touch(sub);
        }
      }
      applied.push(src.name);
      lostTrack?.delete(src);
    }
    // Only a connection's frame carries wire, and it names every source of that connection's view:
    // a source the new view no longer holds never sends a frame again.
    if (l.wire !== null) {
      const named = new Set(l.sources.map((ls) => ls.source));
      for (const src of sources.values()) {
        if (!named.has(src.name)) {
          lose(src);
        }
      }
    }
    if (l.wire !== null || lostTrack?.size === 0) {
      lostTrack = null;
    }
    for (const name of applied) {
      for (const listener of [...(listeners.get(name) ?? [])]) {
        callApp(listener);
      }
    }
  }

  // The source's subscriptions wait with no position for the next listening frame that names it.
  function lose(src: Src): void {
    src.epoch = null;
    src.shown = null;
    src.floors = new Map();
    src.again = false;
    for (const t of [src.timer, src.retryWait]) {
      if (t !== null) {
        clearTimeout(t);
      }
    }
    src.timer = null;
    src.retryWait = null;
    src.inFlight?.controller.abort();
    src.inFlight = null;
    for (const sub of src.subs) {
      sub.read?.controller.abort();
      sub.read = null;
      endWait(sub);
      sub.watermark = null;
      sub.marked = false;
      sub.due = false;
      callApp(() => {
        sub.sink.clear();
      });
    }
  }

  function onChangedFrame(c: ChangedFrame): void {
    const src = sources.get(c.source);
    if (src === undefined || src.epoch === null) {
      return;
    }
    if (src.epoch !== c.epoch) {
      loseTrack("changed frame on another epoch than its source's current one");
    }
    const kinds = new Set(c.kinds.filter((k) => kindSource.get(k) === src));
    for (const k of kinds) {
      src.floors.set(k, Math.max(c.rev, src.floors.get(k) ?? 0));
    }
    for (const sub of src.subs) {
      if (kinds.has(sub.kind)) {
        touch(sub);
      }
    }
  }

  function stop(sub: Sub): void {
    if (sub.stopped) {
      return;
    }
    sub.stopped = true;
    sub.read?.controller.abort();
    sub.read = null;
    endWait(sub);
    sub.src.subs.delete(sub);
    leaveFlight(sub);
  }

  function take(frame: Frame): boolean {
    if (frame.type === "changed") {
      onChangedData(frame.data);
      return true;
    }
    if (frame.type === "listening") {
      onListeningData(frame.data);
      return true;
    }
    return false;
  }

  // The one closure every path hands its frames to, so each path reports the same frames.
  function onFrame(frame: Frame): boolean {
    const taken = take(frame);
    if (taken && delivered.size > 0) {
      for (const listener of [...delivered]) {
        callApp(() => {
          listener(frame);
        });
      }
    }
    return taken;
  }

  if (o.stream !== undefined) {
    attachment = attachStream(o.stream, onFrame);
  }

  return {
    attachment,
    onFrame,
    watch(kind, sink): Subscription {
      const src = kindSource.get(kind);
      if (src === undefined) {
        throw new RangeError("createFeed: watch names a kind the feed does not declare");
      }
      const sub: Sub = {
        kind,
        src,
        sink,
        watermark: null,
        marked: false,
        due: false,
        read: null,
        otherEpochStaled: false,
        behind: false,
        failures: 0,
        wait: null,
        stopped: false,
      };
      src.subs.add(sub);
      stale(sub, false);
      return {
        stop: () => {
          stop(sub);
        },
        reread: () => {
          if (!sub.stopped && sub.read === null) {
            stale(sub, false);
          }
        },
      };
    },
    onListening(source, listener) {
      let set = listeners.get(source);
      if (set === undefined) {
        set = new Set();
        listeners.set(source, set);
      }
      const entry = (): void => {
        listener();
      };
      set.add(entry);
      return () => {
        set.delete(entry);
      };
    },
    reset(change) {
      for (const src of sources.values()) {
        lose(src);
        src.retries = 0;
      }
      // A sink's clear() may already have started a read, which is this account's.
      for (const src of sources.values()) {
        for (const sub of [...src.subs]) {
          sub.failures = 0;
          sub.otherEpochStaled = false;
          if (!sub.stopped && sub.read === null) {
            stale(sub);
          }
        }
      }
      callApp(() => {
        resetStream(change);
      });
    },
    onDelivered(listener) {
      const entry = (frame: Frame): void => {
        listener(frame);
      };
      delivered.add(entry);
      return () => {
        delivered.delete(entry);
      };
    },
  };
}
