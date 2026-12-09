import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  FAKE_CLOCK,
  type ScriptedFetch,
  flush,
  helloFrame,
  scriptedFetch,
} from "../test-helpers/scripted-fetch.js";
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
    h.feed.reset();
    await s.reads[1]?.release(["b1"], at(1, E2));
    await s.reads[0]?.release(["a1"], at(1));
    expect(s.shown).toEqual(["b1"]);
  });

  it("a catch-up in flight across the reset is refused", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 1 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, at(1));
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    await advance(COALESCE);
    h.feed.reset();
    await h.calls[0]?.answer({ rev: 2, upserts: { runs: [{ id: "old" }] } });
    expect(s.upserted).toEqual([]);
  });

  it("a seed of a read from before the reset is ignored", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 5 }));
    const s = sink();
    h.feed.watch("runs", s);
    const before = lastRead(s);
    h.feed.reset();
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

  it("calls the app's reconnect once when the app attaches the stream", () => {
    const h = harness();
    h.feed.reset();
    expect(h.reconnect).toHaveBeenCalledTimes(1);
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

  it("two tabs resetting within one pending reconnect reconnect the worker once, and each tab's sinks clear", async () => {
    const a = tab();
    const b = tab();
    await openLatest();
    a.feed.reset();
    b.feed.reset();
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
    a.feed.reset();
    await openLatest();
    a.feed.reset();
    await flush(10);
    expect(sf.connections).toHaveLength(3);
  });
});
