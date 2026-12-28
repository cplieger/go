import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  E1,
  E2,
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
import type { Harness } from "./test-helpers/feed-harness.js";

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

function bumps(h: Harness, from: number, to: number, epoch = E1): void {
  for (let rev = from; rev <= to; rev++) {
    h.feed.onFrame(changed("live", epoch, rev, ["queue"]));
  }
}

describe("rule 6: unlogged churn", () => {
  it("unlogged churn: 20 Bumps in one window give one read", async () => {
    const h = harness();
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E1, 10]));
    bumps(h, 11, 30);
    await advance(COALESCE - 1);
    expect(s.log).toEqual(["read"]);
    await advance(1);
    expect(s.log).toEqual(["read", "read"]);
    await advance(1_000);
    expect(s.log).toEqual(["read", "read"]);
  });

  it("20 more during that re-read give none", async () => {
    const h = harness();
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E1, 10]));
    bumps(h, 11, 30);
    await advance(COALESCE);
    bumps(h, 31, 50);
    await advance(10_000);
    expect(s.log).toEqual(["read", "read"]);
  });

  it("its seed below the post-burst floor gives exactly one more after coalesceMs and one at or above it gives none", async () => {
    for (const [seed, more] of [
      [40, 1],
      [50, 0],
    ] as const) {
      const h = harness();
      h.feed.onFrame(live({ queue: 10 }));
      const s = sink();
      await watchAt(h.feed, "queue", s, position(["live", E1, 10]));
      bumps(h, 11, 30);
      await advance(COALESCE);
      bumps(h, 31, 50);
      await s.reads[1]?.answer(position(["live", E1, seed]));
      await advance(COALESCE - 1);
      expect(s.log).toEqual(["read", "read"]);
      await advance(1_000);
      expect(s.log).toHaveLength(2 + more);
    }
  });

  it("a re-read that rejects with a mark set gives one more round after the first backoff wait", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E1, 10]));
    bumps(h, 11, 30);
    await advance(COALESCE);
    bumps(h, 31, 50);
    s.reads[1]?.reject(new Error("read failed"));
    await settle();
    await advance(499);
    expect(s.log).toEqual(["read", "read"]);
    await advance(1);
    expect(s.log).toEqual(["read", "read", "read"]);
    await advance(10_000);
    expect(s.log).toEqual(["read", "read", "read"]);
  });
});

describe("a re-read in flight", () => {
  it("an epoch change on an unlogged source then 20 Bumps during the re-read give one read", async () => {
    const h = harness();
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E1, 10]));
    h.feed.onFrame(live({ queue: 5 }, E2));
    expect(s.log).toEqual(["read", "read"]);
    bumps(h, 6, 25, E2);
    await advance(10_000);
    expect(s.log).toEqual(["read", "read"]);

    await s.reads[1]?.answer(position(["live", E2, 25]));
    await advance(10_000);
    expect(s.log).toEqual(["read", "read"]);
  });

  it("a full answer then 20 changed frames during the re-read give one read and a seed below the raised floor gives one catch-up", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 150 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 150, full: true });
    expect(s.log).toEqual(["read", "read"]);
    for (let rev = 151; rev <= 170; rev++) {
      h.feed.onFrame(changed("store", E1, rev, ["runs"]));
    }
    await advance(10_000);
    expect(s.log).toEqual(["read", "read"]);
    expect(h.calls).toHaveLength(1);

    await s.reads[1]?.answer(position(["store", E1, 160]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 100, kinds: ["runs"] },
      { source: "store", epoch: E1, since: 160, kinds: ["runs"] },
    ]);
    expect(s.log).toEqual(["read", "read"]);
  });

  it("a rejected re-read with frames retries once when its wait ends (random 1: 500 ms)", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E2, 10]));
    expect(s.log).toEqual(["read", "read"]);
    s.reads[1]?.reject(new Error("read failed"));
    await settle();
    bumps(h, 11, 30);
    await advance(499);
    expect(s.log).toEqual(["read", "read"]);
    await advance(1);
    expect(s.log).toEqual(["read", "read", "read"]);
  });

  it("a rejected re-read with no frames is tried again when its wait ends, or at once by a listening frame", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E2, 10]));
    s.reads[1]?.reject(new Error("read failed"));
    await settle();
    await advance(499);
    expect(s.log).toEqual(["read", "read"]);
    await advance(1);
    expect(s.log).toEqual(["read", "read", "read"]);

    s.reads[2]?.reject(new Error("read failed"));
    await settle();
    h.feed.onFrame(live({ queue: 10 }));
    expect(s.log).toEqual(["read", "read", "read", "read"]);
  });

  it("after a rejected re-read the subscription is not covered", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(store({ runs: 5 }, E2));
    s.reads[1]?.reject(new Error("read failed"));
    await settle();
    // A frame below every revision the subscription ever held still finds it uncovered.
    h.feed.onFrame(changed("store", E2, 6, ["runs"]));
    await advance(500);
    expect(s.log).toEqual(["read", "read", "read"]);
    expect(h.calls).toHaveLength(0);
  });
});

describe("one end condition", () => {
  it("a seed at or above the floor during the re-read gives none at the settling", async () => {
    for (const kind of ["runs", "queue"] as const) {
      const h = harness();
      const source = kind === "runs" ? "store" : "live";
      h.feed.onFrame(listening([{ source, epoch: E1, floors: { [kind]: 10 } }]));
      const s = sink();
      await watchAt(h.feed, kind, s, position([source, E2, 10]));
      expect(s.log).toEqual(["read", "read"]);
      h.feed.onFrame(changed(source, E1, 20, [kind]));
      await s.reads[1]?.answer(position([source, E1, 20]));
      await advance(10_000);
      expect(s.log).toEqual(["read", "read"]);
      expect(h.calls).toHaveLength(0);
    }
  });
});

describe("a reread leaving a catch-up", () => {
  it("one seeded exactly where that catch-up began takes none of its answer and is caught up from its seed", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 1 }));
    const first = sink();
    const sub = await watchAt(h.feed, "runs", first, position(["store", E1, 1]));
    await watchAt(h.feed, "runs", sink(), position(["store", E1, 1]));
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    await advance(COALESCE);
    sub.reread();
    await lastRead(first).answer(position(["store", E1, 1]));
    await h.calls[0]?.answer({ rev: 2, upserts: { runs: [{ id: "r2" }] } });
    expect(first.log).toEqual(["read", "read"]);
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.since)).toEqual([1, 1]);
    await h.calls[1]?.answer({ rev: 2, upserts: { runs: [{ id: "r2" }] } });
    expect(first.log).toEqual(["read", "read", "upsert r2"]);
  });

  it("one whose seed covers the floor after a catch-up failed as retry is asked for no more", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(store({ runs: 1 }));
    const s = sink();
    const sub = await watchAt(h.feed, "runs", s, position(["store", E1, 1]));
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.fail("retry");
    sub.reread();
    await lastRead(s).answer(position(["store", E1, 2]));
    await advance(100_000);
    expect(h.calls).toHaveLength(1);
    expect(s.log).toEqual(["read", "read"]);
  });

  it("a catch-up whose only subscription rereads is aborted, so the next change sends its own", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 1 }));
    const s = sink();
    const sub = await watchAt(h.feed, "runs", s, position(["store", E1, 1]));
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    await advance(COALESCE);
    sub.reread();
    await lastRead(s).answer(position(["store", E1, 2]));
    h.feed.onFrame(changed("store", E1, 3, ["runs"]));
    await advance(COALESCE);
    expect({ aborted: h.calls[0]?.signal.aborted, sent: h.calls.map((c) => c.q.since) }).toEqual({
      aborted: true,
      sent: [1, 2],
    });
  });

  it("a reread leaving a catch-up that another change joined sends no catch-up for itself", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 1 }));
    const s = sink();
    const sub = await watchAt(h.feed, "runs", s, position(["store", E1, 1]));
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    await advance(COALESCE);
    h.feed.onFrame(changed("store", E1, 3, ["runs"]));
    await advance(COALESCE);
    sub.reread();
    const atReread = h.calls.length;
    await lastRead(s).answer(position(["store", E1, 3]));
    h.feed.onFrame(changed("store", E1, 4, ["runs"]));
    await advance(COALESCE);
    expect({ atReread, sent: h.calls.map((c) => c.q.since) }).toEqual({
      atReread: 1,
      sent: [1, 3],
    });
  });
});

describe("passive reads", () => {
  it("watch's first read and reread() are the view's, so they are not passive", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 1 }));
    const s = sink();
    const sub = await watchAt(h.feed, "runs", s, position(["store", E1, 1]));
    sub.reread();
    expect(s.reads.map((r) => r.passive)).toEqual([false, false]);
  });

  it("a re-read a changed frame calls for is passive", async () => {
    const h = harness();
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    await watchAt(h.feed, "queue", s, position(["live", E1, 10]));
    bumps(h, 11, 11);
    await advance(COALESCE);
    expect(s.reads.map((r) => r.passive)).toEqual([false, true]);
  });

  it("a retry after a failed first read is passive", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(store({ runs: 1 }));
    const s = sink();
    h.feed.watch("runs", s);
    lastRead(s).reject(new Error("read failed"));
    await settle();
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    await advance(500);
    expect(s.reads.map((r) => r.passive)).toEqual([false, true]);
  });
});
