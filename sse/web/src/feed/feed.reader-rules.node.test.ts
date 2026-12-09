import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  E1,
  E2,
  advance,
  changed,
  harness,
  listening,
  position,
  settle,
  sink,
  watchAt,
} from "./test-helpers/feed-harness.js";

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

const COALESCE = 50;
const live = (floors: Readonly<Record<string, number>>, epoch = E1) =>
  listening([{ source: "live", epoch, floors }]);
const store = (floors: Readonly<Record<string, number>>, epoch = E1) =>
  listening([{ source: "store", epoch, floors }]);

// A screen's reads under the feed, one rule each: the per-view read sequencing the feed took over.
describe("a screen's reads under the feed", () => {
  it("changes during a re-read coalesce into one more check at its settling", async () => {
    const h = harness();
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E1, 10]));
    h.feed.onFrame(changed("live", E1, 11, ["queue"]));
    await advance(COALESCE);
    expect(s.log).toEqual(["read", "read"]);

    for (const rev of [12, 13, 14]) {
      h.feed.onFrame(changed("live", E1, rev, ["queue"]));
    }
    await advance(1_000);
    expect(s.log).toEqual(["read", "read"]);

    await s.reads[1]?.answer(position(["live", E1, 12]));
    await advance(COALESCE);
    expect(s.log).toEqual(["read", "read", "read"]);
    await s.reads[2]?.answer(position(["live", E1, 14]));
    await advance(10_000);
    expect(s.log).toEqual(["read", "read", "read"]);
  });

  it("a failed re-read keeps the sink's rows and leaves it uncovered", async () => {
    const h = harness({ random: () => 0 });
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 101, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 101, full: true });
    expect(s.log).toEqual(["read", "read"]);
    s.reads[1]?.reject(new Error("read failed"));
    await settle();
    await advance(1_000);
    expect(s.log).toEqual(["read", "read"]);

    // A frame at the old floor leaves a covered subscription alone; this one has no watermark.
    h.feed.onFrame(store({ runs: 100 }));
    await advance(COALESCE);
    expect(s.log).toEqual(["read", "read", "read"]);
    expect(s.upserted).toEqual([]);
    expect(s.removed).toEqual([]);
  });

  it("a change after a failed first re-read reads again after the wait", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E2, 3]));
    expect(s.log).toEqual(["read", "read"]);
    s.reads[1]?.reject(new Error("read failed"));
    await settle();
    await advance(10_000);
    expect(s.log).toEqual(["read", "read"]);

    h.feed.onFrame(changed("live", E1, 11, ["queue"]));
    await advance(COALESCE - 1);
    expect(s.log).toEqual(["read", "read"]);
    await advance(1);
    expect(s.log).toEqual(["read", "read", "read"]);
  });

  it("stop aborts the catch-up in flight and its answer changes nothing", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    const sub = await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 101, ["runs"]));
    await advance(COALESCE);
    sub.stop();
    expect(h.calls[0]?.signal.aborted).toBe(true);
    await h.calls[0]?.answer({ rev: 101, upserts: { runs: [{ id: "r1" }] } });
    h.feed.onFrame(changed("store", E1, 102, ["runs"]));
    await advance(10_000);
    expect(s.log).toEqual(["read"]);
    expect(h.calls).toHaveLength(1);
  });

  it("stop during a re-read leaves its settling with nothing to send", async () => {
    const h = harness();
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    const sub = await watchAt(h.feed, "queue", s, position(["live", E1, 10]));
    h.feed.onFrame(changed("live", E1, 11, ["queue"]));
    await advance(COALESCE);
    h.feed.onFrame(changed("live", E1, 12, ["queue"]));
    sub.stop();
    await s.reads[1]?.answer(position(["live", E1, 11]));
    await advance(10_000);
    expect(s.log).toEqual(["read", "read"]);
  });

  it("a check at the settling that no longer fits reads again", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 101, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 101, full: true });
    expect(s.log).toEqual(["read", "read"]);

    // A restore lands while the re-read is in flight, and the read was answered by the old file.
    h.feed.onFrame(store({ runs: 5 }, E2));
    await s.reads[1]?.answer(position(["store", E1, 101]));
    expect(s.log).toEqual(["read", "read", "read"]);

    await s.reads[2]?.answer(position(["store", E2, 5]));
    await advance(10_000);
    expect(s.log).toEqual(["read", "read", "read"]);
    expect(h.calls).toHaveLength(1);
  });
});
