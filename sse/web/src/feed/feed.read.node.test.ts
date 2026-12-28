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

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

const COALESCE = 50;
const WIRE = "3.4";
const store = (floors: Readonly<Record<string, number>>, epoch = E1) =>
  listening([{ source: "store", epoch, floors }]);
const live = (floors: Readonly<Record<string, number>>, epoch = E1) =>
  listening([{ source: "live", epoch, floors }]);
const at = (rev: number, epoch = E1): Headers => position(["store", epoch, rev]);

describe("a read's position is its lowest seed", () => {
  it.each([
    ["in page order", [100, 110, 120]],
    ["out of order", [120, 100, 110]],
  ])(
    "a logged paged read seeded %s while a frame raises the floor is caught up from its lowest seed",
    async (_, revs) => {
      const h = harness();
      h.feed.onFrame(store({ runs: 100 }));
      const s = sink();
      h.feed.watch("runs", s);
      const r = lastRead(s);
      const [first, ...rest] = revs;
      r.seed(at(first ?? 0));
      h.feed.onFrame(changed("store", E1, 105, ["runs"]));
      await r.answer(...rest.map((rev) => at(rev)));
      await advance(COALESCE);
      expect(h.calls.map((c) => c.q)).toEqual([
        { source: "store", epoch: E1, since: 100, kinds: ["runs"] },
      ]);
      await h.calls[0]?.answer({ rev: 105, upserts: { runs: [{ id: "page1" }] } });
      expect(s.log).toEqual(["read", "upsert page1"]);
    },
  );

  it.each([
    ["a frame", [changed("live", E1, 11, ["queue"])], 1],
    ["no frame", [], 0],
  ])(
    "an unlogged paged read with no position that heard %s is read again that many times",
    async (_, frames, more) => {
      const h = harness();
      h.feed.onFrame(live({ queue: 10 }));
      const s = sink();
      h.feed.watch("queue", s);
      const r = lastRead(s);
      r.seed(position());
      for (const f of frames) {
        h.feed.onFrame(f);
      }
      await r.answer(position(), position());
      await advance(COALESCE - 1);
      expect(s.log).toEqual(["read"]);
      await advance(1);
      expect(s.reads).toHaveLength(1 + more);
      await s.reads[1]?.answer(position(), position());
      await advance(10_000);
      expect(s.reads).toHaveLength(1 + more);
    },
  );

  it("an unlogged paged read with positions whose lowest is below the raised floor is read again once", async () => {
    const h = harness();
    h.feed.onFrame(live({ queue: 10 }));
    const s = sink();
    h.feed.watch("queue", s);
    const r = lastRead(s);
    r.seed(position(["live", E1, 10]));
    h.feed.onFrame(changed("live", E1, 11, ["queue"]));
    await r.answer(position(["live", E1, 12]), position(["live", E1, 14]));
    await advance(COALESCE);
    expect(s.reads).toHaveLength(2);

    await s.reads[1]?.answer(position(["live", E1, 13]), position(["live", E1, 11]));
    await advance(10_000);
    expect(s.reads).toHaveLength(2);
    expect(h.calls).toHaveLength(0);
  });

  it.each([
    ["E1 then E2", [at(100), at(5, E2)]],
    ["E2 then E1", [at(5, E2), at(100)]],
  ])(
    "a read seeded on two epochs (%s) is read again at once, then on the curve, and by the source's next listening frame",
    async (_, pages) => {
      const h = harness({ random: () => 1 });
      h.feed.onFrame(store({ runs: 100 }));
      const s = sink();
      await watchAt(h.feed, "runs", s, ...pages);
      expect(s.reads).toHaveLength(2);

      await lastRead(s).answer(...pages);
      await advance(499);
      expect(s.reads).toHaveLength(2);
      await advance(1);
      expect(s.reads).toHaveLength(3);
      expect(h.calls).toHaveLength(0);

      await lastRead(s).answer(...pages);
      h.feed.onFrame(store({ runs: 100 }));
      expect(s.reads).toHaveLength(4);
    },
  );

  it("a logged read with a page that carried no position, which heard a frame, is read again once and caught up never", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    h.feed.watch("runs", s);
    const r = lastRead(s);
    r.seed(at(100));
    r.seed(position());
    h.feed.onFrame(changed("store", E1, 120, ["runs"]));
    await r.answer(at(110));
    await advance(COALESCE - 1);
    expect(s.reads).toHaveLength(1);
    await advance(1);
    expect(s.reads).toHaveLength(2);
    expect(h.calls).toHaveLength(0);
  });

  it("a read seeded on two epochs with a positionless page between them is read again at once", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, at(100), position(), at(5, E2));
    expect(s.reads).toHaveLength(2);
  });

  it("a read that seeds a page and then rejects has failed and waits on the backoff curve", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    h.feed.watch("runs", s);
    const r = lastRead(s);
    r.seed(at(100));
    r.reject(new Error("page 2 failed"));
    await settle();
    h.feed.onFrame(changed("store", E1, 105, ["runs"]));
    await advance(499);
    expect(s.reads).toHaveLength(1);
    await advance(1);
    expect(s.reads).toHaveLength(2);
    expect(h.calls).toHaveLength(0);
  });

  it("a seed after its read resolved changes nothing", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, at(120));
    lastRead(s).seed(at(100));
    h.feed.onFrame(changed("store", E1, 110, ["runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(0);
    expect(s.reads).toHaveLength(1);
  });
});

describe("every read is the feed's", () => {
  it("watch reads once before it returns, and frames during that read send no catch-up before it settles", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    h.feed.watch("runs", s);
    expect(s.log).toEqual(["read"]);
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(0);
    expect(s.log).toEqual(["read"]);

    await lastRead(s).answer(at(100));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 100, kinds: ["runs"] },
    ]);
  });

  it("reread reads an idle subscription once, does nothing during a read, ends a failed read's wait and does nothing after stop", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    const sub = await watchAt(h.feed, "runs", s, at(100));
    sub.reread();
    expect(s.reads).toHaveLength(2);
    sub.reread();
    expect(s.reads).toHaveLength(2);

    lastRead(s).reject(new Error("read failed"));
    await settle();
    sub.reread();
    expect(s.reads).toHaveLength(3);
    await advance(10_000);
    expect(s.reads).toHaveLength(3);

    sub.stop();
    expect(lastRead(s).signal.aborted).toBe(true);
    sub.reread();
    expect(s.reads).toHaveLength(3);
  });

  it("a subscription read during its catch-up takes none of the answer, even one after its read completed", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const x = sink();
    const y = sink();
    const subX = await watchAt(h.feed, "runs", x, at(100));
    await watchAt(h.feed, "runs", y, at(100));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.since)).toEqual([100]);

    subX.reread();
    await lastRead(x).answer(at(140), at(170));
    await h.calls[0]?.answer({ rev: 150, upserts: { runs: [{ id: "c150" }] } });
    expect(x.log).toEqual(["read", "read"]);
    expect(y.log).toEqual(["read", "upsert c150"]);

    await advance(COALESCE);
    expect(h.calls[1]?.q).toEqual({ source: "store", epoch: E1, since: 140, kinds: ["runs"] });
  });
});

describe("a source the view loses", () => {
  const both = (wire: string | null) =>
    listening(
      [
        { source: "store", epoch: E1, floors: { runs: 100, budgets: 100 } },
        { source: "settings", epoch: E1, floors: { settings: 5 } },
      ],
      wire,
    );
  const settingsOnly = (wire: string | null) =>
    listening([{ source: "settings", epoch: E1, floors: { settings: 5 } }], wire);

  it("a connection's listening frame that omits a source aborts its reads, drops its catch-up and clears its sinks", async () => {
    const h = harness();
    h.feed.onFrame(both(WIRE));
    const caught = sink();
    const reading = sink();
    const other = sink();
    await watchAt(h.feed, "runs", caught, at(100));
    await watchAt(h.feed, "settings", other, position(["settings", E1, 5]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    expect(h.calls).toHaveLength(1);
    h.feed.watch("budgets", reading);
    const old = lastRead(reading);

    h.feed.onFrame(settingsOnly(WIRE));
    expect(old.signal.aborted).toBe(true);
    expect(caught.log).toEqual(["read", "clear"]);
    expect(reading.log).toEqual(["read", "clear"]);
    expect(other.log).toEqual(["read"]);

    await h.calls[0]?.answer({ rev: 150, upserts: { runs: [{ id: "c150" }] } });
    await old.answer(at(150));
    h.feed.onFrame(changed("store", E1, 160, ["budgets", "runs"]));
    await advance(10_000);
    expect(caught.log).toEqual(["read", "clear"]);
    expect(reading.log).toEqual(["read", "clear"]);
    expect(h.calls).toHaveLength(1);

    h.feed.onFrame(both(WIRE));
    await advance(COALESCE);
    expect(caught.log).toEqual(["read", "clear", "read"]);
    expect(reading.log).toEqual(["read", "clear", "read"]);
    expect(h.calls).toHaveLength(1);
  });

  it("a catch-up dropped with its source applies nothing once the source is back on the same epoch", async () => {
    const h = harness();
    h.feed.onFrame(both(WIRE));
    const s = sink();
    await watchAt(h.feed, "runs", s, at(100));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    const dropped = h.calls[0];

    h.feed.onFrame(settingsOnly(WIRE));
    h.feed.onFrame(both(WIRE));
    await advance(COALESCE);
    await lastRead(s).answer(at(100));
    await dropped?.answer({ rev: 150, upserts: { runs: [{ id: "old" }] } });
    expect(s.log).toEqual(["read", "clear", "read"]);
  });

  it("a source-only listening frame that omits a source leaves its read in flight and its sink alone", async () => {
    const h = harness();
    h.feed.onFrame(both(WIRE));
    const s = sink();
    h.feed.watch("runs", s);
    h.feed.onFrame(settingsOnly(null));
    expect(lastRead(s).signal.aborted).toBe(false);
    expect(s.log).toEqual(["read"]);
  });
});
