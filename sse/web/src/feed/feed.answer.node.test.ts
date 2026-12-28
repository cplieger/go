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
  sink,
  watchAt,
  type Harness,
  type RecordingSink,
} from "./test-helpers/feed-harness.js";
import type { ChangesAnswer } from "./types.js";
import { MAX_REV } from "./wire.js";

let reported: string[] = [];
beforeEach(() => {
  vi.useFakeTimers();
  reported = [];
  vi.stubGlobal("reportError", (e: unknown) => reported.push(e instanceof Error ? e.message : ""));
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const COALESCE = 50;
const store = (floors: Readonly<Record<string, number>>, epoch = E1) =>
  listening([{ source: "store", epoch, floors }]);

/** Two lists read at 100, and one catch-up in flight for the change at 110. */
async function behind(): Promise<{ h: Harness; runs: RecordingSink; budgets: RecordingSink }> {
  const h = harness();
  h.feed.onFrame(store({ runs: 100, budgets: 100 }));
  const runs = sink();
  const budgets = sink();
  await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
  await watchAt(h.feed, "budgets", budgets, position(["store", E1, 100]));
  h.feed.onFrame(changed("store", E1, 110, ["budgets", "runs"]));
  await advance(COALESCE);
  return { h, runs, budgets };
}

/** An answer as the wire may bring it, whatever its type says. */
async function answer(h: Harness, members: Readonly<Record<string, unknown>>): Promise<void> {
  await h.calls.at(-1)?.answer({ rev: 110, ...members } as unknown as Partial<
    ChangesAnswer<never>
  > & {
    readonly rev: number;
  });
}

const row = { id: "r1" };

describe("a catch-up answer is checked before a sink sees it", () => {
  it.each<[string, Readonly<Record<string, unknown>>, string]>([
    ["another source", { source: "live" }, "source is not the one asked for"],
    ["no source", { source: undefined }, "source is not the one asked for"],
    ["an epoch outside its form", { epoch: "E1" }, "epoch is not an epoch"],
    ["an epoch that is a number", { epoch: 1 }, "epoch is not an epoch"],
    ["a revision that is text", { rev: "110" }, "rev is not a revision"],
    ["a broken revision", { rev: 110.5 }, "rev is not a revision"],
    ["a revision below zero", { rev: -1, epoch: E2 }, "rev is not a revision"],
    ["a revision past the largest", { rev: MAX_REV + 1 }, "rev is not a revision"],
    ["a revision before the one asked from", { rev: 99 }, "rev is before the one asked from"],
    ["full that is text", { full: "false" }, "full is not true or false"],
    ["signals that are no list", { signals: "runs" }, "signals is not a list of kinds"],
    ["a signal that is no text", { signals: [1] }, "signals is not a list of kinds"],
    ["no upserts", { upserts: undefined }, "upserts is not a list of rows for each kind"],
    ["upserts that are a list", { upserts: [row] }, "upserts is not a list of rows for each kind"],
    ["rows that are no list", { upserts: { runs: row } }, "upserts is not a list of rows"],
    ["no removals", { removed: null }, "removed is not a list of keys for each kind"],
    ["a removed key that is no text", { removed: { runs: [7] } }, "removed is not a list of keys"],
  ])(
    "%s: no row reaches a sink, no position moves, and each list is read in full",
    async (_, members, fault) => {
      const { h, runs, budgets } = await behind();
      await answer(h, { upserts: { runs: [row], budgets: [row] }, ...members });
      expect(reported).toEqual([
        expect.stringContaining(`the catch-up answer is refused: ${fault}`),
      ]);
      expect([runs.log, budgets.log]).toEqual([
        ["read", "read"],
        ["read", "read"],
      ]);

      // The read decides the position, so a seed below the floor is caught up from there.
      await lastRead(runs).answer(position(["store", E1, 105]));
      await advance(COALESCE);
      expect(h.calls.at(-1)?.q).toEqual({
        source: "store",
        epoch: E1,
        since: 105,
        kinds: ["runs"],
      });
    },
  );

  it("a fault names the member, never what it held", async () => {
    const { h } = await behind();
    await answer(h, { source: "https://user:secret@example.test" });
    expect(reported).toHaveLength(1);
    expect(reported[0]).not.toContain("secret");
  });

  it("the largest revision, no signals and the revision asked from are sound", async () => {
    const { h, runs } = await behind();
    await answer(h, { rev: MAX_REV, upserts: { runs: [row] } });
    expect(reported).toEqual([]);
    expect(runs.log).toEqual(["read", "upsert r1"]);

    const again = await behind();
    await answer(again.h, { rev: 100 });
    expect(reported).toEqual([]);
    expect(again.runs.log).toEqual(["read"]);
  });

  it("another epoch may number below the revision asked from, and is read in full", async () => {
    const { h, runs, budgets } = await behind();
    await answer(h, { epoch: E2, rev: 3, upserts: { runs: [row] } });
    expect(reported).toEqual([]);
    expect([runs.log, budgets.log]).toEqual([
      ["read", "read"],
      ["read", "read"],
    ]);
  });
});

describe("a list that is newer than the answer", () => {
  /** `runs` read at 100 and `budgets` at 120, both behind, with one catch-up from 100. */
  async function uneven(): Promise<{ h: Harness; runs: RecordingSink; budgets: RecordingSink }> {
    const h = harness({ random: () => 1 });
    h.feed.onFrame(store({ runs: 100, budgets: 100 }));
    const runs = sink();
    const budgets = sink();
    await watchAt(h.feed, "runs", runs, position(["store", E1, 100]));
    await watchAt(h.feed, "budgets", budgets, position(["store", E1, 120]));
    h.feed.onFrame(changed("store", E1, 121, ["budgets", "runs"]));
    await advance(COALESCE);
    expect(h.calls.map((c) => c.q.since)).toEqual([100]);
    return { h, runs, budgets };
  }

  it.each<[string, Readonly<Record<string, unknown>>]>([
    ["is full", { full: true }],
    ["names its kind as a signal", { signals: ["runs", "budgets"] }],
  ])(
    "reads nothing when the answer %s, and is asked for again from its own position",
    async (_, members) => {
      const { h, runs, budgets } = await uneven();
      await answer(h, members);
      expect(runs.log).toEqual(["read", "read"]);
      expect(budgets.log).toEqual(["read"]);
      // The answer is from before the change at 121, so the next request waits its step.
      await advance(499);
      expect(h.calls).toHaveLength(1);
      await advance(1);
      expect(h.calls.at(-1)?.q).toEqual({
        source: "store",
        epoch: E1,
        since: 120,
        kinds: ["budgets"],
      });
    },
  );
});

describe("a round that brings no list nearer waits longer each time", () => {
  /** The clock at each entry of `made`, sampled every 10 ms for `ms`, answering each new call. */
  async function times(
    ms: number,
    made: () => number,
    answerNext: () => Promise<void>,
  ): Promise<number[]> {
    const start = Date.now();
    const at: number[] = [];
    while (Date.now() - start < ms) {
      if (made() > at.length) {
        at.push(Date.now() - start);
        await answerNext();
      }
      await advance(10);
    }
    return at;
  }

  async function one(source: "store" | "live"): Promise<{ h: Harness; s: RecordingSink }> {
    const kind = source === "store" ? "runs" : "queue";
    const h = harness({ random: () => 1 });
    h.feed.onFrame(listening([{ source, epoch: E1, floors: { [kind]: 100 } }]));
    const s = sink();
    await watchAt(h.feed, kind, s, position([source, E1, 100]));
    h.feed.onFrame(changed(source, E1, 110, [kind]));
    return { h, s };
  }

  it("a server that answers catch-ups from before the change is asked on the curve, and its rows apply", async () => {
    const { h, s } = await one("store");
    const at = await times(
      8_000,
      () => h.calls.length,
      () => answer(h, { rev: 105, upserts: { runs: [row] } }),
    );
    expect(at).toEqual([50, 550, 1_550, 3_550, 7_550]);
    expect(h.calls.map((c) => c.q.since)).toEqual([100, 105, 105, 105, 105]);
    expect(s.log.slice(0, 2)).toEqual(["read", "upsert r1"]);

    // One that is up to date ends it, and the next change is asked for at once.
    await advance(8_000);
    await answer(h, { rev: 110 });
    const calls = h.calls.length;
    h.feed.onFrame(changed("store", E1, 111, ["runs"]));
    await advance(COALESCE);
    expect(h.calls).toHaveLength(calls + 1);
  });

  it.each([
    ["is refused", (h: Harness) => h.calls.at(-1)?.fail("refused")],
    ["names another epoch", (h: Harness) => h.calls.at(-1)?.answer({ epoch: E2, rev: 5 })],
  ])(
    "a catch-up that %s, with a full read that stays below the floor, is made on the curve",
    async (_, settleCall) => {
      const { h, s } = await one("store");
      const reads: number[] = [];
      let calls = 0;
      const start = Date.now();
      while (Date.now() - start < 8_000) {
        if (h.calls.length > calls) {
          calls = h.calls.length;
          await settleCall(h);
        }
        if (s.reads.length - 1 > reads.length) {
          reads.push(Date.now() - start);
          await lastRead(s).answer(position(["store", E1, 100]));
        }
        await advance(10);
      }
      // The first at once, then 500, 1,000, 2,000 and 4,000 ms after the catch-up before each.
      expect(reads).toEqual([50, 600, 1_650, 3_700, 7_750]);
      expect(calls).toBe(6);

      // A read that reaches the floor ends it: the next refusal is answered by a read at once.
      await advance(10_000);
      expect(s.reads).toHaveLength(7);
      await lastRead(s).answer(position(["store", E1, 110]));
      const before = s.reads.length;
      h.feed.onFrame(changed("store", E1, 111, ["runs"]));
      await advance(COALESCE);
      await settleCall(h);
      expect(s.reads).toHaveLength(before + 1);
    },
  );

  it.each<[string, Readonly<Record<string, unknown>>]>([
    ["is full", { full: true }],
    ["names the kind as a signal", { signals: ["runs"] }],
  ])(
    "a catch-up that %s, whose full read answers from before the change, is made on the curve",
    async (_, members) => {
      const { h, s } = await one("store");
      const reads: number[] = [];
      let calls = 0;
      const start = Date.now();
      while (Date.now() - start < 8_000) {
        if (h.calls.length > calls) {
          calls = h.calls.length;
          await answer(h, members);
        }
        if (s.reads.length - 1 > reads.length) {
          reads.push(Date.now() - start);
          await lastRead(s).answer(position(["store", E1, 100]));
        }
        await advance(10);
      }
      expect(reads).toEqual([50, 600, 1_650, 3_700, 7_750]);
    },
  );

  it("a list that changes during every read keeps reading at once while its catch-ups are refused", async () => {
    const { h, s } = await one("store");
    let rev = 110;
    let reads = 0;
    for (let round = 0; round < 10; round++) {
      await advance(COALESCE);
      await h.calls.at(-1)?.fail("refused");
      expect(s.reads).toHaveLength(++reads + 1);
      const at = rev;
      h.feed.onFrame(changed("store", E1, ++rev, ["runs"]));
      await lastRead(s).answer(position(["store", E1, at]));
    }
  });

  it("the first refusal after catch-ups that failed as retry is read at once", async () => {
    const { h, s } = await one("store");
    await advance(COALESCE);
    for (const wait of [500, 1_000, 2_000]) {
      await h.calls.at(-1)?.fail("retry");
      await advance(wait);
    }
    await h.calls.at(-1)?.fail("refused");
    expect(s.log).toEqual(["read", "read"]);
  });

  it("a source with no log whose reads answer from before the change is read on the curve", async () => {
    const { s } = await one("live");
    const at = await times(
      8_000,
      () => s.reads.length - 1,
      () => lastRead(s).answer(position(["live", E1, 100])),
    );
    expect(at).toEqual([50, 550, 1_550, 3_550, 7_550]);
  });
});
