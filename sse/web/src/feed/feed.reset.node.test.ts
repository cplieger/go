import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  FAKE_CLOCK,
  type ScriptedFetch,
  flush,
  helloFrame,
  scriptedFetch,
} from "../test-helpers/scripted-fetch.js";
import {
  type SharedWorkerLike,
  type TabAttachment,
  type TabFallback,
  attachToWorker,
} from "../tab.js";
import { createOnlineManager } from "../online.js";
import { createStream } from "../stream.js";
import { fakeOnline, fakeVisibility } from "../test-helpers/stream-harness.js";
import { createVersionMap } from "../versions.js";
import { createVisibilityManager } from "../visibility.js";
import { type WorkerHost, createWorkerHost } from "../worker.js";
import { createFeed } from "./feed.js";
import { feedHostOptions } from "./host-options.js";
import {
  E1,
  E2,
  type RecordingSink,
  advance,
  changed,
  harness,
  lastRead,
  listening,
  position,
  settle,
  sink,
  watchAt,
} from "./test-helpers/feed-harness.js";
import { KINDS, LOGGED_SOURCES } from "./test-helpers/generated-client.js";
import type { Feed, FeedSink } from "./types.js";
import { FEED_VERSION } from "./version.js";

interface Row {
  readonly id: string;
}

const COALESCE = 50;
const store = (floors: Readonly<Record<string, number>>, epoch = E1) =>
  listening([{ source: "store", epoch, floors }]);
const at = (rev: number, epoch = E1): Headers => position(["store", epoch, rev]);

/** A sink that shows a read's rows once the read succeeded unaborted, as the sink contract asks. */
function accountSink(): {
  readonly sink: FeedSink<Row>;
  readonly shown: string[];
  readonly reads: { release(rows: readonly string[], page: Headers): Promise<void> }[];
} {
  const shown: string[] = [];
  const reads: { release(rows: readonly string[], page: Headers): Promise<void> }[] = [];
  return {
    shown,
    reads,
    sink: {
      read(seed, signal) {
        return new Promise<void>((resolve) => {
          reads.push({
            async release(rows, page) {
              seed(page);
              if (!signal.aborted) {
                shown.splice(0, shown.length, ...rows);
              }
              resolve();
              await settle();
            },
          });
        });
      },
      clear() {
        shown.length = 0;
      },
    },
  };
}

describe("Feed.reset in one tab", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("an account's read released after the reset shows nothing: the sink shows only the next account's", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 1 }));
    const s = accountSink();
    h.feed.watch("runs", s.sink);
    h.feed.reset("b");
    await s.reads[1]?.release(["b1"], at(1, E2));
    await s.reads[0]?.release(["a1"], at(1));
    expect(s.shown).toEqual(["b1"]);
  });

  it("a catch-up in flight across the reset is aborted and its answer applies nothing, on the same epoch", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 1 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, at(1));
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    await advance(COALESCE);
    const old = h.calls[0];
    if (old === undefined) {
      throw new Error("no catch-up went out");
    }
    h.feed.reset("b");
    lastRead(s).seed(at(1));
    lastRead(s).resolve();
    await settle();
    h.feed.onFrame(store({ runs: 1 }));
    await old.answer({ rev: 2, upserts: { runs: [{ id: "old" }] } });
    expect({ aborted: old.signal.aborted, upserted: s.upserted }).toEqual({
      aborted: true,
      upserted: [],
    });
  });

  it("a read the sink's clear() starts is the one read: reset starts no second read over it", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 1 }));
    const signals: AbortSignal[] = [];
    let sub: { reread(): void } | null = null;
    const s: FeedSink<Row> = {
      read(_seed, signal) {
        signals.push(signal);
        return new Promise(() => undefined);
      },
      clear() {
        sub?.reread();
      },
    };
    sub = h.feed.watch("runs", s);
    signals.length = 0;
    h.feed.reset("b");
    h.feed.reset("c");
    expect(signals.map((x) => x.aborted)).toEqual([true, false]);
  });

  it("calls the app's reset with the change, and never its reconnect", () => {
    const h = harness();
    h.feed.reset("b");
    expect({ reset: h.reset.mock.calls, reconnect: h.reconnect.mock.calls.length }).toEqual({
      reset: [["b"]],
      reconnect: 0,
    });
  });

  it("a seed of a read from before the reset is ignored", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 5 }));
    const s = sink();
    h.feed.watch("runs", s);
    const before = lastRead(s);
    h.feed.reset("b");
    const after = lastRead(s);
    after.seed(at(7));
    before.seed(at(2));
    after.resolve();
    before.resolve();
    await settle();
    h.feed.onFrame(store({ runs: 5 }));
    await advance(COALESCE);
    expect(h.calls).toEqual([]);
  });
});

describe("Feed.reset over the shared worker", () => {
  let sf: ScriptedFetch;
  let host: WorkerHost;
  const feeds: Feed<Record<string, Row>>[] = [];

  beforeEach(() => {
    vi.useFakeTimers(FAKE_CLOCK);
    sf = scriptedFetch();
    const h = createWorkerHost({
      ...feedHostOptions("https://app.test/w.js?stream=/api/events"),
      fetch: sf.fetch,
      onlineSeed: true,
    });
    host = h;
    vi.stubGlobal("document", { baseURI: "https://app.test/" });
    vi.stubGlobal(
      "SharedWorker",
      class {
        readonly port: MessagePort;
        readonly addEventListener = (): void => undefined;
        constructor() {
          const channel = new MessageChannel();
          h.attach(channel.port1);
          this.port = channel.port2;
        }
      },
    );
  });
  afterEach(async () => {
    for (const f of feeds.splice(0)) {
      f.attachment?.detach();
    }
    host.close();
    await flush();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  function tab(): { readonly feed: Feed<Record<string, Row>>; readonly sink: RecordingSink } {
    const feed = createFeed<Record<string, Row>>({
      feedVersion: FEED_VERSION,
      kinds: KINDS,
      logged: LOGGED_SOURCES,
      catchUp: () => new Promise(() => undefined),
      stream: { path: "/api/events", worker: "/w.js" },
    });
    feeds.push(feed);
    const s = sink();
    feed.watch("runs", s);
    return { feed, sink: s };
  }

  async function openLatest(): Promise<void> {
    await flush(10);
    sf.connections.at(-1)?.push(helloFrame());
    await flush(10);
  }

  it("two tabs resetting for one change while its connection opens reconnect the worker once, and each tab's sinks clear", async () => {
    const a = tab();
    const b = tab();
    await openLatest();
    a.feed.reset("b");
    b.feed.reset("b");
    await flush(10);
    expect({ connects: sf.connections.length, a: a.sink.log, b: b.sink.log }).toEqual({
      connects: 2,
      a: ["read", "clear", "read"],
      b: ["read", "clear", "read"],
    });
  });

  it("a reset after the reset's connection opened reconnects once more", async () => {
    const a = tab();
    await openLatest();
    a.feed.reset("b");
    await openLatest();
    a.feed.reset("b");
    await flush(10);
    expect(sf.connections).toHaveLength(3);
  });

  it("a newer change supersedes a reset whose connection is still opening", async () => {
    const a = tab();
    const b = tab();
    await openLatest();
    sf.expect({ holdHeaders: true });
    a.feed.reset("b");
    await flush(10);
    b.feed.reset("c");
    await flush(10);
    expect({
      connects: sf.connections.length,
      aborted: sf.connections[1]?.request.aborted,
    }).toEqual({ connects: 3, aborted: true });
  });

  it("the previous account's request answering after the next account's reset reaches no tab", async () => {
    const a = tab();
    await openLatest();
    sf.expect({ holdHeaders: true });
    a.feed.reset("A");
    await flush(10);
    const delivered: string[] = [];
    a.feed.onDelivered((f) => delivered.push(f.data));
    a.feed.reset("B");
    await flush(10);
    const old = sf.connections[1];
    old?.respond();
    old?.push(helloFrame());
    old?.push(`event: listening\ndata: ${store({ runs: 1 }).data}\n\n`);
    await flush(10);
    expect({ aborted: old?.request.aborted, delivered }).toEqual({ aborted: true, delivered: [] });
  });

  it("two tabs hearing two changes in crossed order both clear their fence on one surviving connection", async () => {
    const a = tab();
    const b = tab();
    await openLatest();
    sf.expect({ holdHeaders: true });
    sf.expect({ holdHeaders: true });
    sf.expect({ holdHeaders: true });
    const seen = { a: [] as string[], b: [] as string[] };
    a.feed.onDelivered((f) => seen.a.push(f.data));
    b.feed.onDelivered((f) => seen.b.push(f.data));
    a.feed.reset("X");
    await flush(10);
    b.feed.reset("Y");
    await flush(10);
    a.feed.reset("Y");
    await flush(10);
    b.feed.reset("X");
    await flush(10);
    const last = sf.connections.at(-1);
    last?.respond();
    last?.push(helloFrame());
    const next = store({ runs: 1 });
    last?.push(`event: listening\ndata: ${next.data}\n\n`);
    await flush(10);
    expect({
      live: sf.connections.slice(1).filter((c) => !c.request.aborted).length,
      a: seen.a,
      b: seen.b,
    }).toEqual({ live: 1, a: [next.data], b: [next.data] });
  });

  it("a signed-out 401 answering after the next account's reset leaves the new connection running", async () => {
    const a = tab();
    await openLatest();
    sf.expect({ status: 401, noBody: true, holdHeaders: true });
    a.feed.reset("A");
    await flush(10);
    a.feed.reset("B");
    await flush(10);
    sf.connections[1]?.respond();
    await flush(10);
    expect({ state: host.stream().state().kind, connects: sf.connections.length }).toEqual({
      state: "connecting",
      connects: 3,
    });
  });

  it("an app-attached feed's reset reaches the stream through the app's reset, with no cursor", async () => {
    let link: TabAttachment | null = null;
    const feed = createFeed<Record<string, Row>>({
      feedVersion: FEED_VERSION,
      kinds: KINDS,
      logged: LOGGED_SOURCES,
      catchUp: () => new Promise(() => undefined),
      reconnect: () => link?.reconnect(),
      reset: (change) => link?.reset(change),
    });
    const Worker = (globalThis as unknown as { SharedWorker: new () => SharedWorkerLike })
      .SharedWorker;
    link = attachToWorker({
      supported: true,
      spawn: () => new Worker(),
      fallback: (): TabFallback => {
        throw new Error("no fallback in this test");
      },
      onFrame: (f) => {
        feed.onFrame(f);
      },
    });
    await flush(10);
    sf.connections[0]?.push(helloFrame({ head: "5" }));
    await flush(10);
    feed.reset("b");
    await flush(10);
    expect(sf.connections[1]?.request.headers).not.toHaveProperty("Last-Event-ID");
    link.detach();
  });

  it("a reset starts a stream a 401 stopped", async () => {
    sf.expect({ status: 401, noBody: true });
    const a = tab();
    await flush(10);
    expect(host.stream().state().kind).toBe("stopped");
    a.feed.reset("B");
    await openLatest();
    expect({ state: host.stream().state().kind, connects: sf.connections.length }).toEqual({
      state: "open",
      connects: 2,
    });
  });

  it("a second tab's reset for the change that started a stopped stream joins its connection", async () => {
    sf.expect({ status: 401, noBody: true, holdHeaders: true });
    const a = tab();
    const b = tab();
    await flush(10);
    sf.connections[0]?.respond();
    await flush(10);
    expect(host.stream().state().kind).toBe("stopped");
    a.feed.reset("B");
    await flush(10);
    b.feed.reset("B");
    await flush(10);
    expect(sf.connections).toHaveLength(2);
  });
});

describe("Feed.reset on an app-attached stream with its own revalidate", () => {
  let sf: ScriptedFetch;
  let host: WorkerHost;
  const runs: { readonly signal: AbortSignal; reject(e: unknown): void }[] = [];

  beforeEach(() => {
    vi.useFakeTimers(FAKE_CLOCK);
    sf = scriptedFetch();
    const h = createWorkerHost({
      ...feedHostOptions("https://app.test/w.js?stream=/api/events"),
      revalidate: (ctx) =>
        new Promise<void>((_resolve, reject) => {
          runs.push({ signal: ctx.signal, reject });
        }),
      fetch: sf.fetch,
      onlineSeed: true,
    });
    host = h;
    vi.stubGlobal(
      "SharedWorker",
      class {
        readonly port: MessagePort;
        readonly addEventListener = (): void => undefined;
        constructor() {
          const channel = new MessageChannel();
          h.attach(channel.port1);
          this.port = channel.port2;
        }
      },
    );
  });
  afterEach(async () => {
    runs.length = 0;
    host.close();
    await flush();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("the previous account's digest 401 released after the reset leaves the stream running", async () => {
    let link: TabAttachment | null = null;
    const feed = createFeed<Record<string, Row>>({
      feedVersion: FEED_VERSION,
      kinds: KINDS,
      logged: LOGGED_SOURCES,
      catchUp: () => new Promise(() => undefined),
      reconnect: () => link?.reconnect(),
      reset: (change) => link?.reset(change),
    });
    const Worker = (globalThis as unknown as { SharedWorker: new () => SharedWorkerLike })
      .SharedWorker;
    link = attachToWorker({
      supported: true,
      spawn: () => new Worker(),
      fallback: (): TabFallback => {
        throw new Error("no fallback in this test");
      },
      onFrame: (f) => {
        feed.onFrame(f);
      },
    });
    await flush(10);
    sf.connections[0]?.push(helloFrame());
    await flush(10);
    const old = runs[0];
    if (old === undefined) {
      throw new Error("no revalidate run started");
    }
    feed.reset("b");
    await flush(10);
    const aborted = old.signal.aborted;
    old.reject(Object.assign(new Error("signed out"), { status: 401 }));
    await flush(10);
    expect({
      aborted,
      state: host.stream().state().kind,
      connects: sf.connections.length,
    }).toEqual({ aborted: true, state: "connecting", connects: 2 });
    link.detach();
  });

  it("in fallback mode, the previous account's digest 401 released after the reset leaves the stream running", async () => {
    const versions = createVersionMap();
    const stream = createStream({
      url: "/api/events",
      fetch: sf.fetch,
      versions,
      visibility: createVisibilityManager(fakeVisibility().source),
      online: createOnlineManager(fakeOnline().source),
      onFrame: () => undefined,
      revalidate: (ctx) =>
        new Promise<void>((_resolve, reject) => {
          runs.push({ signal: ctx.signal, reject });
        }),
    });
    const link = attachToWorker({
      supported: false,
      spawn: () => {
        throw new Error("no worker in this test");
      },
      fallback: (): TabFallback => ({ stream, versions, headers: {} }),
      onFrame: () => undefined,
    });
    await flush(10);
    sf.connections.at(-1)?.push(helloFrame());
    await flush(10);
    const old = runs[0];
    if (old === undefined) {
      throw new Error("no revalidate run started");
    }
    link.reset("b");
    await flush(10);
    const aborted = old.signal.aborted;
    old.reject(Object.assign(new Error("signed out"), { status: 401 }));
    await flush(10);
    expect({ aborted, state: stream.state().kind }).toEqual({ aborted: true, state: "connecting" });
    link.detach();
  });
});
