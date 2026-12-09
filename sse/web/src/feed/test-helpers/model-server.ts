import { vi } from "vitest";
import type { Frame } from "../../stream.js";
import { createFeed } from "../feed.js";
import type { CatchUp, ChangesAnswer, Feed, FeedSink, Subscription } from "../types.js";
import { FEED_VERSION } from "../version.js";
import { KINDS, LOGGED_SOURCES } from "./generated-client.js";
import { changed, listening, position } from "./feed-harness.js";

// A server for the feed's model-based properties: logged and unlogged sources, each with its
// epoch, revisions, per-kind floors, rows and change log, one stream that drops and reconnects,
// reads paged by keyset two keys at a time, and every page and catch-up answered from a snapshot
// taken when it is asked, delivered whenever the property picks it. Every breach of an invariant the feed promises is recorded in
// `violations` instead of thrown, because the feed calls the sinks inside its own promise chains.

export type ModelKind = keyof typeof KINDS;

interface ModelRow {
  readonly id: string;
  /** The revision of the commit that wrote the row. */
  readonly v: number;
  /** The epoch it was written in: revisions compare only within one. */
  readonly epoch: string;
}

type ModelRows = Readonly<Record<ModelKind, ModelRow>>;

const SIGNAL_KINDS: ReadonlySet<string> = new Set(["settings"]);
const WIRE = "0123456789abcdef";
const PAGE = 2;
const QUEUE_KEYS = ["q", "r", "s"];

interface Change {
  readonly rev: number;
  readonly kind: string;
  readonly key: string;
}

interface ModelSource {
  readonly name: string;
  readonly logged: boolean;
  readonly kinds: readonly ModelKind[];
  epoch: string;
  rev: number;
  /** The log holds every change above this revision. */
  trimmedTo: number;
  floors: Map<string, number>;
  readonly rows: Map<string, Map<string, ModelRow>>;
  log: Change[];
}

interface Sent {
  readonly frame: Frame;
  readonly source: string;
  readonly epoch: string;
}

interface Pending {
  readonly what: "page" | "catchup";
  readonly source: string;
  /** The sink whose read asked for this page. */
  readonly sink: ModelSink | null;
  /** The read's signal: an aborted read is no longer in flight. */
  readonly signal?: AbortSignal;
  /** Answers it; `answer` is the catch-up answer the sinks' writes come from. */
  deliver(): ChangesAnswer<ModelRows> | null;
  fail(refused: boolean): void;
}

type CatchUpResult = Awaited<ReturnType<CatchUp<ModelRows>>>;

/** A screen's rows for one subscription: pages staged by key, shown once their read succeeded. */
class ModelSink implements FeedSink<ModelRow> {
  readonly rows = new Map<string, ModelRow>();
  sub: Subscription | null = null;
  /** Its newest read failed, and no read since has answered. */
  failed = false;
  /** A frame naming its kind, or a listening frame of its source, arrived since its newest read. */
  heard = false;

  constructor(
    private readonly world: ModelWorld,
    readonly kind: ModelKind,
  ) {}

  upsert(rows: readonly ModelRow[]): void {
    this.fromAnswer();
    for (const r of rows) {
      const held = this.rows.get(r.id);
      if (held?.epoch === r.epoch && r.v < held.v) {
        this.world.violations.push(
          `${this.kind}/${r.id}: moved back from ${String(held.v)} to ${String(r.v)} within one epoch`,
        );
      }
      this.rows.set(r.id, r);
    }
  }

  remove(keys: readonly string[]): void {
    this.fromAnswer();
    for (const k of keys) {
      this.rows.delete(k);
    }
  }

  read(seed: (headers: Headers) => void, signal: AbortSignal): Promise<void> {
    return this.world.read(this, seed, signal);
  }

  clear(): void {
    this.rows.clear();
  }

  show(staged: ReadonlyMap<string, ModelRow>): void {
    this.rows.clear();
    for (const [k, r] of staged) {
      this.rows.set(k, r);
    }
  }

  private fromAnswer(): void {
    if (this.world.answering() === null) {
      this.world.violations.push(`${this.kind}: rows written outside a catch-up answer`);
    }
  }
}

export class ModelWorld {
  readonly violations: string[] = [];
  readonly pending: Pending[] = [];
  readonly sinks: ModelSink[] = [];
  readonly feed: Feed<ModelRows>;
  readonly reconnect = vi.fn<() => void>();
  readonly reset = vi.fn<(change: string) => void>();
  /** Catch-ups and re-reads the feed has asked for. */
  requests = 0;
  private readonly sources = new Map<string, ModelSource>();
  private readonly issued = new Map<string, Set<number>>();
  private epochs = 0;
  private connected = false;
  private resumable = false;
  private missed: Sent[] = [];
  private readonly sent: Sent[] = [];
  private current: ChangesAnswer<ModelRows> | null = null;

  constructor() {
    for (const [kind, name] of Object.entries(KINDS) as [ModelKind, string][]) {
      let src = this.sources.get(name);
      if (src === undefined) {
        src = {
          name,
          logged: (LOGGED_SOURCES as readonly string[]).includes(name),
          kinds: [],
          epoch: this.newEpoch(),
          rev: 1,
          trimmedTo: 1,
          floors: new Map(),
          rows: new Map(),
          log: [],
        };
        this.sources.set(name, src);
      }
      (src.kinds as ModelKind[]).push(kind);
      const keys = SIGNAL_KINDS.has(kind) ? ["doc"] : src.logged ? ["a", "b", "c"] : QUEUE_KEYS;
      src.rows.set(kind, new Map(keys.map((id) => [id, { id, v: 1, epoch: src.epoch }])));
    }
    this.feed = createFeed<ModelRows>({
      feedVersion: FEED_VERSION,
      kinds: KINDS,
      logged: LOGGED_SOURCES,
      catchUp: (q, signal) => this.catchUp(q, signal),
      reconnect: this.reconnect,
      reset: this.reset,
      random: () => 0.5,
    });
  }

  /** The catch-up answer being delivered, which every sink write must come from. */
  answering(): ChangesAnswer<ModelRows> | null {
    return this.current;
  }

  /** What a fresh full read of `kind` returns now. */
  expected(kind: ModelKind): ReadonlyMap<string, ModelRow> {
    return this.rowsOf(kind);
  }

  commit(kind: ModelKind, key: string, del: boolean): void {
    const src = this.sourceOf(kind);
    src.rev++;
    src.floors.set(kind, src.rev);
    const rows = this.rowsOf(kind);
    if (del) {
      rows.delete(key);
    } else {
      rows.set(key, { id: key, v: src.rev, epoch: src.epoch });
    }
    src.log.push({ rev: src.rev, kind, key });
    this.publish(changed(src.name, src.epoch, src.rev, [kind]), src);
  }

  drop(): void {
    if (this.connected) {
      this.connected = false;
      this.missed = [];
    }
  }

  /** A connection whose hello resumed replays what it missed before its listening frame. */
  connect(resume: boolean): void {
    if (this.connected) {
      return;
    }
    this.connected = true;
    const replay = resume && this.resumable ? this.missed : [];
    this.missed = [];
    this.resumable = true;
    for (const s of replay) {
      this.send(s);
    }
    const all = [...this.sources.values()].map((s) => ({
      source: s.name,
      epoch: s.epoch,
      floors: Object.fromEntries(s.floors),
    }));
    this.deliverFrame(listening(all, WIRE));
  }

  /** A swap of the source's handle: a new epoch at a lower revision, its open hook's frame. */
  reopen(name: string): void {
    const src = this.mustSource(name);
    src.epoch = this.newEpoch();
    src.rev = Math.max(1, Math.floor(src.rev / 2));
    src.trimmedTo = src.rev;
    src.floors = new Map();
    src.log = [];
    for (const kind of src.kinds) {
      const rows = this.rowsOf(kind);
      if (SIGNAL_KINDS.has(kind)) {
        rows.set("doc", { id: "doc", v: src.rev, epoch: src.epoch });
      } else {
        rows.delete("a");
      }
    }
    this.publish(listening([{ source: src.name, epoch: src.epoch, floors: {} }]), src);
  }

  /** A process restart: every source gets a new epoch, the in-memory one its first revision. */
  restart(): void {
    for (const src of this.sources.values()) {
      src.epoch = this.newEpoch();
      src.floors = new Map();
      src.log = [];
      if (!src.logged) {
        src.rev = 1;
        for (const kind of src.kinds) {
          const rows = this.rowsOf(kind);
          rows.clear();
          for (const id of QUEUE_KEYS) {
            rows.set(id, { id, v: 1, epoch: src.epoch });
          }
        }
      }
      src.trimmedTo = src.rev;
    }
    this.connected = false;
    this.resumable = false;
    this.missed = [];
  }

  trim(name: string): void {
    const src = this.mustSource(name);
    src.trimmedTo = src.rev;
    src.log = [];
  }

  /** Delivers again a frame of the current connection's epochs, as a duplicate would arrive. */
  replay(pick: number): void {
    if (!this.connected) {
      return;
    }
    const live = this.sent.filter((s) => this.mustSource(s.source).epoch === s.epoch);
    const s = live[pick % Math.max(1, live.length)];
    if (s !== undefined) {
      this.deliverFrame(s.frame);
    }
  }

  /** A screen watches `kind`, which starts its first read. */
  open(kind: ModelKind): void {
    const sink = new ModelSink(this, kind);
    this.sinks.push(sink);
    sink.sub = this.feed.watch(kind, sink);
  }

  /** The screen of one sink reads again, as a Retry button or a refresh does. */
  refresh(pick: number): void {
    this.sinks[pick % Math.max(1, this.sinks.length)]?.sub?.reread();
  }

  /**
   * Quiesces: answers everything, then gives each sink whose failed re-read nothing has retried
   * one commit of its kind, since only a frame retries a failed read that heard none (rule 3).
   */
  async quiesce(): Promise<void> {
    await this.drain();
    for (const s of this.sinks.filter((x) => x.failed && !x.heard)) {
      this.commit(s.kind, s.kind === "settings" ? "doc" : s.kind === "queue" ? "q" : "a", false);
    }
    await this.drain();
  }

  /** Answers (or fails) one pending read or catch-up and lets the feed apply it. */
  async settle(pick: number, fail: false | "retry" | "refused" = false): Promise<void> {
    const [p] = this.pending.splice(pick % Math.max(1, this.pending.length), 1);
    if (p === undefined) {
      return;
    }
    if (fail === false) {
      this.current = p.deliver();
    } else {
      p.fail(fail === "refused");
    }
    await vi.advanceTimersByTimeAsync(0);
    this.current = null;
  }

  /** Answers everything pending and runs every timer, until nothing is left to send. */
  async drain(): Promise<void> {
    for (let round = 0; round < 200; round++) {
      while (this.pending.length > 0) {
        await this.settle(0);
      }
      await vi.advanceTimersByTimeAsync(60_000);
      if (this.pending.length === 0) {
        return;
      }
    }
    this.violations.push("the feed never stops asking");
  }

  /**
   * One paged read: each page is its own pending step, asked when the page before it answered,
   * so a commit can land between two pages. A failed page fails the read; a refused first page
   * settles it with no seed.
   */
  read(sink: ModelSink, seed: (headers: Headers) => void, signal: AbortSignal): Promise<void> {
    this.requests++;
    if (
      this.pending.some((p) => p.what === "page" && p.sink === sink && p.signal?.aborted !== true)
    ) {
      this.violations.push(`${sink.kind}: a second read while one is in flight`);
    }
    sink.heard = false;
    const { promise, resolve, reject } = Promise.withResolvers<undefined>();
    const staged = new Map<string, ModelRow>();
    const ask = (after: string | null): void => {
      const page = this.page(sink.kind, after);
      this.pending.push({
        what: "page",
        source: KINDS[sink.kind],
        sink,
        signal,
        deliver: () => {
          if (signal.aborted) {
            reject(new Error("read aborted"));
            return null;
          }
          seed(page.headers);
          for (const r of page.rows) {
            staged.set(r.id, r);
          }
          if (page.next === null) {
            sink.failed = false;
            sink.show(staged);
            resolve(undefined);
          } else {
            ask(page.next);
          }
          return null;
        },
        fail: (refused) => {
          sink.failed = true;
          if (refused && after === null) {
            resolve(undefined);
          } else {
            reject(new Error("read failed"));
          }
        },
      });
    };
    ask(null);
    return promise;
  }

  private catchUp(
    q: Parameters<CatchUp<ModelRows>>[0],
    signal: AbortSignal,
  ): Promise<CatchUpResult> {
    this.requests++;
    if (
      this.pending.some(
        (p) => p.what === "catchup" && p.source === q.source && p.signal?.aborted !== true,
      )
    ) {
      this.violations.push(`${q.source}: a second catch-up while one is in flight`);
    }
    if (this.issued.get(`${q.source}/${q.epoch}`)?.has(q.since) !== true) {
      this.violations.push(
        `${q.source}: catch-up pairs epoch ${q.epoch} with ${String(q.since)}, never issued in it`,
      );
    }
    const src = this.mustSource(q.source);
    if (!src.logged) {
      this.violations.push(`${q.source}: catch-up of an unlogged source`);
    }
    const answer = this.changes(src, q);
    const { promise, resolve } = Promise.withResolvers<CatchUpResult>();
    this.pending.push({
      what: "catchup",
      source: q.source,
      sink: null,
      signal,
      deliver: () => {
        // A fetch the feed aborted rejects, as the read path's does.
        if (signal.aborted) {
          resolve({ ok: false, failure: "retry" });
          return null;
        }
        resolve({ ok: true, answer });
        return answer;
      },
      fail: (refused) => {
        resolve({ ok: false, failure: refused ? "refused" : "retry" });
      },
    });
    return promise;
  }

  private changes(
    src: ModelSource,
    q: Parameters<CatchUp<ModelRows>>[0],
  ): ChangesAnswer<ModelRows> {
    this.record(src);
    const head = { source: src.name, epoch: src.epoch, rev: src.rev };
    if (q.epoch !== src.epoch || q.since < src.trimmedTo || q.since > src.rev) {
      return { ...head, full: true, upserts: {}, removed: {} };
    }
    const upserts: Partial<Record<ModelKind, ModelRow[]>> = {};
    const removed: Partial<Record<ModelKind, string[]>> = {};
    const signals: string[] = [];
    for (const kind of q.kinds as readonly ModelKind[]) {
      const keys = [
        ...new Set(src.log.filter((c) => c.rev > q.since && c.kind === kind).map((c) => c.key)),
      ];
      if (keys.length === 0) {
        continue;
      }
      if (SIGNAL_KINDS.has(kind)) {
        signals.push(kind);
        continue;
      }
      const rows = this.rowsOf(kind);
      upserts[kind] = keys.flatMap((k) => {
        const r = rows.get(k);
        return r === undefined ? [] : [r];
      });
      removed[kind] = keys.filter((k) => !rows.has(k));
    }
    return { ...head, full: false, upserts, removed, signals };
  }

  /**
   * The page after the key `after`, taken now: its rows, the key the next page starts after (null
   * on the last page), and its headers, which carry no position for an unlogged source.
   */
  private page(
    kind: ModelKind,
    after: string | null,
  ): {
    readonly rows: readonly ModelRow[];
    readonly next: string | null;
    readonly headers: Headers;
  } {
    const src = this.sourceOf(kind);
    this.record(src);
    const rest = [...this.rowsOf(kind).values()]
      .filter((r) => after === null || r.id > after)
      .sort((a, b) => (a.id < b.id ? -1 : 1));
    const rows = rest.slice(0, PAGE);
    return {
      rows,
      next: rest.length > PAGE ? (rows.at(-1)?.id ?? null) : null,
      headers: src.logged ? position([src.name, src.epoch, src.rev]) : position(),
    };
  }

  private record(src: ModelSource): void {
    const key = `${src.name}/${src.epoch}`;
    let set = this.issued.get(key);
    if (set === undefined) {
      set = new Set();
      this.issued.set(key, set);
    }
    set.add(src.rev);
  }

  private publish(frame: Frame, src: ModelSource): void {
    const s = { frame, source: src.name, epoch: src.epoch };
    if (this.connected) {
      this.send(s);
    } else {
      this.missed.push(s);
    }
  }

  private send(s: Sent): void {
    this.sent.push(s);
    this.deliverFrame(s.frame);
  }

  private deliverFrame(frame: Frame): void {
    const names = frameNames(frame);
    for (const s of this.sinks) {
      if (names.sources.has(KINDS[s.kind]) || names.kinds.has(s.kind)) {
        s.heard = true;
      }
    }
    try {
      this.feed.onFrame(frame);
    } catch (e: unknown) {
      this.violations.push(`onFrame threw: ${String(e)}`);
    }
  }

  private newEpoch(): string {
    return (++this.epochs).toString(16).padStart(32, "0");
  }

  private sourceOf(kind: ModelKind): ModelSource {
    return this.mustSource(KINDS[kind]);
  }

  private mustSource(name: string): ModelSource {
    const src = this.sources.get(name);
    if (src === undefined) {
      throw new Error(`no source ${name}`);
    }
    return src;
  }

  private rowsOf(kind: ModelKind): Map<string, ModelRow> {
    const rows = this.sourceOf(kind).rows.get(kind);
    if (rows === undefined) {
      throw new Error(`no rows of ${kind}`);
    }
    return rows;
  }
}

/** The sources a listening frame names, or the kinds a changed frame names. */
function frameNames(frame: Frame): { sources: Set<string>; kinds: Set<string> } {
  const data = JSON.parse(frame.data) as {
    readonly kinds?: readonly string[];
    readonly sources?: readonly { readonly source: string }[];
  };
  return {
    sources: new Set((data.sources ?? []).map((x) => x.source)),
    kinds: new Set(data.kinds ?? []),
  };
}
