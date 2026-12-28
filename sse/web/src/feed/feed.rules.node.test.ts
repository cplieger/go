import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  E1,
  E2,
  advance,
  changed,
  harness,
  listening,
  position,
  sink,
  watchAt,
  type RecordingSink,
} from "./test-helpers/feed-harness.js";
import type { Subscription } from "./types.js";

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const COALESCE = 50;
const store = (floors: Readonly<Record<string, number>>, epoch = E1) =>
  listening([{ source: "store", epoch, floors }]);

describe("rule 1: seed", () => {
  it("a seed before the first listening frame waits and the frame checks it", async () => {
    const h = harness();
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    await advance(1_000);
    expect(h.calls).toHaveLength(0);
    expect(s.log).toEqual(["read"]);

    h.feed.onFrame(store({ runs: 150 }));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 100, kinds: ["runs"] },
    ]);
  });

  it("a seed before the first listening frame at or above its floor sends nothing", async () => {
    const h = harness();
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(store({ runs: 100 }));
    await advance(1_000);
    expect(h.calls).toHaveLength(0);
    expect(s.log).toEqual(["read"]);
  });

  it("a seed on the current epoch below its floor is caught up from the seed", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 150 }));
    await watchAt(h.feed, "runs", sink(), position(["store", E1, 120]));
    await watchAt(h.feed, "runs", sink(), position(["store", E1, 150]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 120, kinds: ["runs"] },
    ]);
  });

  it("a read on another epoch is read again at once, then on the curve, until a frame names that epoch", async () => {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E2, 7]));
    expect(s.log).toEqual(["read", "read"]);

    await s.reads[1]?.answer(position(["store", E2, 7]));
    await advance(499);
    expect(s.log).toEqual(["read", "read"]);
    await advance(1);
    expect(s.log).toEqual(["read", "read", "read"]);
    expect(h.calls).toHaveLength(0);

    // The next frame names the epoch the read found, so the read is checked and not made again.
    await s.reads[2]?.answer(position(["store", E2, 8]));
    h.feed.onFrame(store({ runs: 9 }, E2));
    await advance(100_000);
    expect(s.log).toEqual(["read", "read", "read"]);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E2, since: 8, kinds: ["runs"] },
    ]);
  });

  it("a waiting other-epoch read is read again by a next frame that names another epoch", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E2, 7]));
    await s.reads[1]?.answer(position(["store", E2, 8]));

    h.feed.onFrame(store({ runs: 100 }));
    expect(s.log).toEqual(["read", "read", "read"]);
  });

  it("each listening frame gives an other-epoch read one more read", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    const sub = await watchAt(h.feed, "runs", s, position(["store", E2, 7]));
    await s.reads[1]?.answer(position(["store", E1, 100]));
    h.feed.onFrame(store({ runs: 100 }));
    expect(s.log).toEqual(["read", "read"]);

    sub.reread();
    await s.reads[2]?.answer(position(["store", E2, 8]));
    expect(s.log).toEqual(["read", "read", "read", "read"]);
  });

  it("a read with no Feed-Position gives no watermark", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const none = sink();
    const garbled = sink();
    await watchAt(h.feed, "runs", none, new Headers());
    await watchAt(h.feed, "runs", garbled, new Headers({ "Feed-Position": "store=1" }));
    await advance(1_000);
    expect(none.log).toEqual(["read"]);
    expect(h.calls).toHaveLength(0);

    h.feed.onFrame(changed("store", E1, 101, ["runs"]));
    await advance(COALESCE);
    expect(none.log).toEqual(["read", "read"]);
    expect(garbled.log).toEqual(["read", "read"]);
    expect(h.calls).toHaveLength(0);
  });

  it("a seed for another source's position gives no watermark", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["settings", E1, 100]));
    h.feed.onFrame(changed("store", E1, 101, ["runs"]));
    await advance(COALESCE);
    expect(s.log).toEqual(["read", "read"]);
    expect(h.calls).toHaveLength(0);
  });
});

describe("rule 2: epoch", () => {
  it("a listening frame's new epoch stales every subscription of that source on another epoch and leaves another source's watermarks", async () => {
    const h = harness();
    h.feed.onFrame(
      listening([
        { source: "store", epoch: E1, floors: { runs: 100 } },
        { source: "settings", epoch: E1, floors: { settings: 5 } },
      ]),
    );
    const runs = sink();
    const budgets = sink();
    const settings = sink();
    await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
    await watchAt(h.feed, "budgets", budgets, position(["store", E1, 100]));
    await watchAt(h.feed, "settings", settings, position(["settings", E1, 5]));

    h.feed.onFrame(store({ runs: 3 }, E2));
    expect(runs.log).toEqual(["read", "read"]);
    expect(budgets.log).toEqual(["read", "read"]);
    expect(settings.log).toEqual(["read"]);

    h.feed.onFrame(changed("settings", E1, 6, ["settings"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "settings", epoch: E1, since: 5, kinds: ["settings"] },
    ]);
  });

  it("a changed frame on an epoch the source does not have yet is ignored", async () => {
    const h = harness();
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(0);
    expect(s.log).toEqual(["read"]);

    h.feed.onFrame(store({ runs: 100 }));
    await advance(1_000);
    expect(h.calls).toHaveLength(0);
  });
});

describe("rule 3: frames", () => {
  it("a changed frame raises the floor and marks only subscriptions below it", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    const list = sink();
    const detail = sink();
    const budgets = sink();
    await watchAt(h.feed, "runs", list, position(["store", E1, 100]));
    await watchAt(h.feed, "runs", detail, position(["store", E1, 200]));
    await watchAt(h.feed, "budgets", budgets, position(["store", E1, 100]));

    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 100, kinds: ["runs"] },
    ]);
    await h.calls[0]?.answer({ rev: 150, upserts: { runs: [{ id: "a" }] } });
    expect(list.log).toEqual(["read", "upsert a"]);
    expect(detail.log).toEqual(["read"]);
    expect(budgets.log).toEqual(["read"]);

    // The raised floor checks a later read.
    await watchAt(h.feed, "runs", sink(), position(["store", E1, 120]));
    await advance(COALESCE);
    expect(h.calls[1]?.q).toEqual({ source: "store", epoch: E1, since: 120, kinds: ["runs"] });
  });

  it("a changed frame never lowers a floor", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 200 }));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await watchAt(h.feed, "runs", sink(), position(["store", E1, 180]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.since)).toEqual([180]);
  });

  it("a listening frame on the current epoch keeps the higher floor", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    h.feed.onFrame(store({ runs: 120 }));
    await watchAt(h.feed, "runs", sink(), position(["store", E1, 140]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.since)).toEqual([140]);
  });

  it("a subscription with no watermark is marked by the next frame and read once after coalesceMs", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, new Headers());
    h.feed.onFrame(changed("store", E1, 101, ["runs"]));
    await advance(COALESCE - 1);
    h.feed.onFrame(changed("store", E1, 102, ["runs"]));
    h.feed.onFrame(changed("store", E1, 103, ["runs"]));
    expect(s.log).toEqual(["read"]);
    await advance(1);
    expect(s.log).toEqual(["read", "read"]);
    await advance(1_000);
    expect(s.log).toEqual(["read", "read"]);
  });

  it("a frame naming only an undeclared kind or source changes nothing", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["jobs"]));
    h.feed.onFrame(changed("other", E1, 150, ["runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(0);
  });
});

describe("rule 4: one read in flight per source", () => {
  it("one catch-up in flight per source with one queued", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    await watchAt(h.feed, "runs", sink(), position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    expect(h.calls).toHaveLength(1);

    h.feed.onFrame(changed("store", E1, 160, ["runs"]));
    await advance(COALESCE);
    h.feed.onFrame(changed("store", E1, 170, ["runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(1);

    await h.calls[0]?.answer({ rev: 150 });
    expect(h.calls.map((c) => c.q.since)).toEqual([100, 150]);
    await h.calls[1]?.answer({ rev: 170 });
    await advance(1_000);
    expect(h.calls).toHaveLength(2);
  });

  it("catch-ups of two sources run side by side", async () => {
    const h = harness();
    h.feed.onFrame(
      listening([
        { source: "store", epoch: E1, floors: { runs: 150 } },
        { source: "settings", epoch: E2, floors: { settings: 9 } },
      ]),
    );
    await watchAt(h.feed, "runs", sink(), position(["store", E1, 100]));
    await watchAt(h.feed, "settings", sink(), position(["settings", E2, 5]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.source).sort()).toEqual(["settings", "store"]);
  });

  it("since is the lowest marked watermark and no request pairs one epoch with another's revision", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    const other = sink();
    await watchAt(h.feed, "runs", other, position(["store", E2, 5]));
    await other.reads[1]?.answer(position(["store", E2, 5]));

    await watchAt(h.feed, "runs", sink(), position(["store", E1, 120]));
    await watchAt(h.feed, "budgets", sink(), position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 200, ["budgets", "runs"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 100, kinds: ["budgets", "runs"] },
    ]);
  });
});

describe("rule 5: apply", () => {
  it("an answer upserts then removes and moves the watermark", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({
      rev: 150,
      upserts: { runs: [{ id: "a" }, { id: "b" }] },
      removed: { runs: ["x"] },
    });
    expect(s.log).toEqual(["read", "upsert a,b", "remove x"]);

    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(1);
    h.feed.onFrame(changed("store", E1, 151, ["runs"]));
    await advance(COALESCE);
    expect(h.calls[1]?.q.since).toBe(150);
  });

  it("a later subscription a sink's upsert re-reads takes none of the answer and is caught up from its read", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    let later: Subscription | null = null;
    const base = sink();
    const runs: RecordingSink = {
      ...base,
      upsert(rows) {
        base.upsert?.(rows);
        later?.reread();
      },
    };
    const budgets = sink();
    await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
    later = await watchAt(h.feed, "budgets", budgets, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["budgets", "runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({
      rev: 150,
      upserts: { runs: [{ id: "r" }] },
      removed: { budgets: ["b"] },
    });
    expect(runs.log).toEqual(["read", "upsert r"]);
    expect(budgets.log).toEqual(["read", "read"]);

    await budgets.reads[1]?.answer(position(["store", E1, 90]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 100, kinds: ["budgets", "runs"] },
      { source: "store", epoch: E1, since: 90, kinds: ["budgets"] },
    ]);
  });

  it("a later subscription a sink's upsert stops takes none of the answer", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    let later: Subscription | null = null;
    const base = sink();
    const runs: RecordingSink = {
      ...base,
      upsert(rows) {
        base.upsert?.(rows);
        later?.stop();
      },
    };
    const budgets = sink();
    await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
    later = await watchAt(h.feed, "budgets", budgets, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["budgets", "runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({
      rev: 150,
      upserts: { runs: [{ id: "r" }], budgets: [{ id: "x" }] },
    });
    expect(runs.log).toEqual(["read", "upsert r"]);
    expect(budgets.log).toEqual(["read"]);
  });

  it("a sink's upsert that re-reads its own subscription takes none of the answer's removals and its read decides it", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    let self: Subscription | null = null;
    const base = sink();
    const runs: RecordingSink = {
      ...base,
      upsert(rows) {
        base.upsert?.(rows);
        self?.reread();
      },
    };
    self = await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({
      rev: 150,
      upserts: { runs: [{ id: "r" }] },
      removed: { runs: ["x"] },
    });
    expect(runs.log).toEqual(["read", "upsert r", "read"]);

    await runs.reads[1]?.answer(position(["store", E1, 90]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.since)).toEqual([100, 90]);
  });

  it("an answer gives each kind only its own rows", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    const runs = sink();
    const budgets = sink();
    await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
    await watchAt(h.feed, "budgets", budgets, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["budgets", "runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({
      rev: 150,
      upserts: { runs: [{ id: "r" }] },
      removed: { budgets: ["b"] },
    });
    expect(runs.log).toEqual(["read", "upsert r"]);
    expect(budgets.log).toEqual(["read", "remove b"]);
  });

  it("a signal kind or a sink with no upsert is staled instead", async () => {
    const h = harness();
    h.feed.onFrame(
      listening([
        { source: "store", epoch: E1, floors: { runs: 100 } },
        { source: "settings", epoch: E1, floors: { settings: 5 } },
      ]),
    );
    const settings = sink();
    const bare = sink({ upsert: false });
    await watchAt(h.feed, "settings", settings, position(["settings", E1, 5]));
    await watchAt(h.feed, "runs", bare, position(["store", E1, 100]));
    h.feed.onFrame(changed("settings", E1, 6, ["settings"]));
    h.feed.onFrame(changed("store", E1, 101, ["runs"]));
    await advance(COALESCE);
    const bySource = (s: string) => h.calls.find((c) => c.q.source === s);
    await bySource("settings")?.answer({ rev: 6, signals: ["settings"] });
    await bySource("store")?.answer({ rev: 101, upserts: { runs: [{ id: "a" }] } });
    expect(settings.log).toEqual(["read", "read"]);
    expect(bare.log).toEqual(["read", "read"]);
  });

  it("a sink with no remove is staled by an answer that removes keys of its kind, before any upsert", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink({ remove: false });
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({
      rev: 150,
      upserts: { runs: [{ id: "a" }] },
      removed: { runs: ["x"] },
    });
    expect(s.log).toEqual(["read", "read"]);

    // The re-read's seed below the answer's rev is the watermark: the answer's rev is not.
    await s.reads[1]?.answer(position(["store", E1, 140]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.since)).toEqual([100, 140]);
  });

  it("a sink with no remove takes an answer that removes no key of its kind", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    const s = sink({ remove: false });
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({
      rev: 150,
      upserts: { runs: [{ id: "a" }] },
      removed: { budgets: ["b"] },
    });
    expect(s.log).toEqual(["read", "upsert a"]);
  });

  it("a sink's throw is reported and staled, and the answer's other subscriptions still apply", async () => {
    const reported: unknown[] = [];
    vi.stubGlobal("reportError", (e: unknown) => reported.push(e));
    const boom = new Error("sink");
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const bad = {
      ...sink(),
      upsert: (): void => {
        throw boom;
      },
    };
    const good = sink();
    await watchAt(h.feed, "runs", bad, position(["store", E1, 100]));
    await watchAt(h.feed, "runs", good, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 150, upserts: { runs: [{ id: "a" }] } });
    expect(reported).toEqual([boom]);
    expect(bad.log).toEqual(["read", "read"]);
    expect(good.log).toEqual(["read", "upsert a"]);

    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(1);
  });

  it("a sink that stops its own subscription and then throws is reported and not read again", async () => {
    const reported: unknown[] = [];
    vi.stubGlobal("reportError", (e: unknown) => reported.push(e));
    const boom = new Error("sink");
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    let self: Subscription | null = null;
    const bad = {
      ...sink(),
      upsert: (): void => {
        self?.stop();
        throw boom;
      },
    };
    self = await watchAt(h.feed, "runs", bad, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 150, upserts: { runs: [{ id: "a" }] } });
    expect(reported).toEqual([boom]);
    expect(bad.log).toEqual(["read"]);
  });

  it("a sink that re-reads its own subscription and then throws is read once", async () => {
    const reported: unknown[] = [];
    vi.stubGlobal("reportError", (e: unknown) => reported.push(e));
    const boom = new Error("sink");
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    let self: Subscription | null = null;
    const bad: RecordingSink = {
      ...sink(),
      upsert: (): void => {
        self?.reread();
        throw boom;
      },
    };
    self = await watchAt(h.feed, "runs", bad, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 150, upserts: { runs: [{ id: "a" }] } });
    expect(reported).toEqual([boom]);
    expect(bad.log).toEqual(["read", "read"]);

    await bad.reads[1]?.answer(position(["store", E1, 150]));
    h.feed.onFrame(changed("store", E1, 160, ["runs"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.since)).toEqual([100, 150]);
  });

  it("an answer on another epoch than its request's stales the subscription as a full answer does", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 3, epoch: E2, upserts: { runs: [{ id: "a" }] } });
    expect(s.log).toEqual(["read", "read"]);
  });

  it("two subscriptions of one kind seeded at 100 and 200 both show a commit at 150 after one catch-up from 100", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const list = sink();
    const detail = sink();
    await watchAt(h.feed, "runs", list, position(["store", E1, 100]));
    await watchAt(h.feed, "runs", detail, position(["store", E1, 200]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 100, kinds: ["runs"] },
    ]);
    await h.calls[0]?.answer({ rev: 150, upserts: { runs: [{ id: "c150" }] } });
    // The detail's own read at 200 holds the commit at 150, so only the list needed the rows.
    expect(list.log).toEqual(["read", "upsert c150"]);
    expect(detail.log).toEqual(["read"]);
    await advance(1_000);
    expect(h.calls).toHaveLength(1);
  });

  it("a commit above both seeds is one catch-up from the lower and moves both watermarks", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const list = sink();
    const detail = sink();
    await watchAt(h.feed, "runs", list, position(["store", E1, 100]));
    await watchAt(h.feed, "runs", detail, position(["store", E1, 200]));
    h.feed.onFrame(changed("store", E1, 250, ["runs"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q)).toEqual([
      { source: "store", epoch: E1, since: 100, kinds: ["runs"] },
    ]);
    await h.calls[0]?.answer({ rev: 250, upserts: { runs: [{ id: "c150" }, { id: "c250" }] } });
    expect(list.log).toEqual(["read", "upsert c150,c250"]);
    expect(detail.log).toEqual(["read", "upsert c150,c250"]);

    h.feed.onFrame(changed("store", E1, 250, ["runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(1);
  });

  it("a full answer reads again every subscription in the request", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    const runs = sink();
    const budgets = sink();
    await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
    await watchAt(h.feed, "budgets", budgets, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["budgets", "runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 150, full: true, upserts: { runs: [{ id: "a" }] } });
    expect(runs.log).toEqual(["read", "read"]);
    expect(budgets.log).toEqual(["read", "read"]);

    // Re-reading: frames only mark, no catch-up is sent.
    h.feed.onFrame(changed("store", E1, 160, ["budgets", "runs"]));
    await advance(1_000);
    expect(h.calls).toHaveLength(1);
  });

  it("a full answer on another epoch spends the rule 1 allowance", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    await h.calls[0]?.answer({ rev: 3, epoch: E2, full: true });
    expect(s.log).toEqual(["read", "read"]);

    await s.reads[1]?.answer(position(["store", E2, 3]));
    expect(s.log).toEqual(["read", "read"]);

    h.feed.onFrame(store({ runs: 3 }, E2));
    await advance(1_000);
    expect(s.log).toEqual(["read", "read"]);
    expect(h.calls).toHaveLength(1);
  });

  it("a catch-up for stopped subscriptions only is aborted and its settling changes nothing", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100 }));
    const a = sink();
    const b = sink();
    const subA = await watchAt(h.feed, "runs", a, position(["store", E1, 100]));
    const subB = await watchAt(h.feed, "runs", b, position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    const first = h.calls[0];

    const c = sink();
    await watchAt(h.feed, "runs", c, position(["store", E1, 120]));
    await advance(COALESCE);
    expect(h.calls).toHaveLength(1);

    subA.stop();
    expect(first?.signal.aborted).toBe(false);
    subB.stop();
    expect(first?.signal.aborted).toBe(true);
    expect(h.calls.map((x) => x.q.since)).toEqual([100, 120]);

    await first?.answer({ rev: 150, upserts: { runs: [{ id: "a" }] } });
    expect(a.log).toEqual(["read"]);
    expect(b.log).toEqual(["read"]);
    expect(c.log).toEqual(["read"]);

    // The queued request is still the one in flight: a frame now waits for it.
    h.feed.onFrame(changed("store", E1, 170, ["runs"]));
    await advance(COALESCE);
    expect(h.calls).toHaveLength(2);
  });

  it("a sink that stops the last subscription of its catch-up during the apply leaves the queued catch-up the one in flight", async () => {
    const h = harness();
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    let self: Subscription | null = null;
    const base = sink();
    const runs: RecordingSink = {
      ...base,
      upsert(rows) {
        base.upsert?.(rows);
        self?.stop();
      },
    };
    self = await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
    await watchAt(h.feed, "budgets", sink(), position(["store", E1, 100]));
    h.feed.onFrame(changed("store", E1, 150, ["runs"]));
    await advance(COALESCE);
    h.feed.onFrame(changed("store", E1, 160, ["budgets"]));
    await advance(COALESCE);
    expect(h.calls).toHaveLength(1);

    await h.calls[0]?.answer({ rev: 150, upserts: { runs: [{ id: "r" }] } });
    expect(h.calls.map((c) => c.q.kinds)).toEqual([["runs"], ["budgets"]]);

    h.feed.onFrame(changed("store", E1, 170, ["budgets"]));
    await advance(COALESCE);
    expect(h.calls).toHaveLength(2);
  });
});

describe("frames that are not the feed's", () => {
  it("onFrame returns false for an app event", () => {
    const h = harness();
    expect(h.feed.onFrame({ type: "frame", data: "{}", id: null })).toBe(false);
    expect(h.feed.onFrame({ type: "frame_admin", data: "x", id: null })).toBe(false);
    expect(h.feed.onFrame(store({ runs: 1 }))).toBe(true);
    expect(h.feed.onFrame(changed("store", E1, 2, ["runs"]))).toBe(true);
  });
});
