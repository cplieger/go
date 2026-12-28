import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  E1,
  E2,
  changed,
  harness,
  lastRead,
  listening,
  position,
  sink,
  watchAt,
} from "./test-helpers/feed-harness.js";

describe("onListening", () => {
  it("onListening fires once per connection and per reopen frame and stops after its unsubscribe", () => {
    const h = harness();
    const heard: string[] = [];
    const off = h.feed.onListening("store", () => heard.push("store"));
    h.feed.onListening("settings", () => heard.push("settings"));

    h.feed.onFrame(
      listening([
        { source: "store", epoch: E1, floors: { runs: 1 } },
        { source: "settings", epoch: E1, floors: { settings: 1 } },
      ]),
    );
    expect(heard).toEqual(["store", "settings"]);

    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    h.feed.onFrame(listening([{ source: "store", epoch: E2, floors: {} }]));
    expect(heard).toEqual(["store", "settings", "store"]);

    off();
    h.feed.onFrame(listening([{ source: "store", epoch: E2, floors: { runs: 3 } }]));
    expect(heard).toEqual(["store", "settings", "store"]);
  });

  it("a listener runs after the frame applied, so a read it starts is checked against the new epoch", async () => {
    vi.useFakeTimers();
    try {
      const h = harness();
      h.feed.onFrame(listening([{ source: "store", epoch: E1, floors: { runs: 1 } }]));
      const s = sink();
      h.feed.onListening("store", () => {
        h.feed.watch("runs", s);
      });
      h.feed.onFrame(listening([{ source: "store", epoch: E2, floors: { runs: 5 } }]));
      await lastRead(s).answer(position(["store", E2, 1]));
      await vi.advanceTimersByTimeAsync(50);
      expect(s.log).toEqual(["read"]);
      expect(h.calls.map((c) => c.q)).toEqual([
        { source: "store", epoch: E2, since: 1, kinds: ["runs"] },
      ]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("a frame that does not parse, or names an undeclared source, calls no listener", () => {
    const h = harness();
    const heard: string[] = [];
    h.feed.onListening("store", () => heard.push("store"));
    h.feed.onListening("jobs", () => heard.push("jobs"));
    expect(() => h.feed.onFrame({ type: "listening", data: "{", id: null })).toThrow();
    h.feed.onFrame(listening([{ source: "jobs", epoch: E1, floors: {} }]));
    expect(heard).toEqual([]);
  });
});

describe("a connection's listening frame moving a known source's epoch", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });
  const W = "3.4";
  const conn = (epoch: string) => listening([{ source: "store", epoch, floors: { runs: 1 } }], W);

  it("aborts the read in flight under the old view, clears the sink and reads again at once", () => {
    const h = harness();
    h.feed.onFrame(conn(E1));
    const s = sink();
    h.feed.watch("runs", s);
    const before = lastRead(s);
    h.feed.onFrame(conn(E2));
    expect({ aborted: before.signal.aborted, log: s.log }).toEqual({
      aborted: true,
      log: ["read", "clear", "read"],
    });
  });

  it("clears a sink that read under the old view", async () => {
    const h = harness();
    h.feed.onFrame(conn(E1));
    const s = sink();
    h.feed.watch("runs", s);
    await lastRead(s).answer(position(["store", E1, 1]));
    h.feed.onFrame(conn(E2));
    expect(s.log).toEqual(["read", "clear", "read"]);
  });

  it("aborts a catch-up in flight under the old view", async () => {
    const h = harness();
    h.feed.onFrame(conn(E1));
    const s = sink();
    h.feed.watch("runs", s);
    await lastRead(s).answer(position(["store", E1, 1]));
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    await vi.advanceTimersByTimeAsync(50);
    h.feed.onFrame(conn(E2));
    expect(h.calls[0]?.signal.aborted).toBe(true);
  });

  it("a reopen frame without wire on a new epoch reads again without clearing", async () => {
    const h = harness();
    h.feed.onFrame(conn(E1));
    const s = sink();
    h.feed.watch("runs", s);
    await lastRead(s).answer(position(["store", E1, 1]));
    h.feed.onFrame(listening([{ source: "store", epoch: E2, floors: { runs: 1 } }]));
    expect(s.log).toEqual(["read", "read"]);
  });
});

describe("a view that changed while track was lost", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("clears the source's rows and aborts its read, as a change it saw does", async () => {
    const h = harness();
    h.feed.onFrame(listening([{ source: "store", epoch: E1, floors: { runs: 5 } }], "3.4"));
    const s = sink();
    const sub = await watchAt(h.feed, "runs", s, position(["store", E1, 5]));
    sub.reread();
    const old = lastRead(s);
    expect(() => h.feed.onFrame({ type: "changed", data: "{", id: null })).toThrow();
    expect(old.signal.aborted).toBe(false);

    h.feed.onFrame(listening([{ source: "store", epoch: E2, floors: { runs: 3 } }], "3.4"));
    expect(old.signal.aborted).toBe(true);
    expect(s.log).toEqual(["read", "read", "clear", "read"]);
  });

  it("keeps the rows of a source whose epoch is the same", async () => {
    const h = harness();
    h.feed.onFrame(listening([{ source: "store", epoch: E1, floors: { runs: 5 } }], "3.4"));
    const s = sink();
    await watchAt(h.feed, "runs", s, position(["store", E1, 5]));
    expect(() => h.feed.onFrame({ type: "changed", data: "{", id: null })).toThrow();
    h.feed.onFrame(listening([{ source: "store", epoch: E1, floors: { runs: 5 } }], "3.4"));
    expect(s.log).toEqual(["read"]);
  });
});
