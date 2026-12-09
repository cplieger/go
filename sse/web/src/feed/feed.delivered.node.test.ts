import { describe, expect, it, vi } from "vitest";
import type { Frame } from "../stream.js";
import { E1, E2, changed, harness, listening } from "./test-helpers/feed-harness.js";

describe("onDelivered in reconnect mode", () => {
  it("receives each frame the feed took, the same object, once, after the source's onListening", () => {
    const h = harness();
    const order: string[] = [];
    const seen: Frame[] = [];
    h.feed.onListening("store", () => order.push("onListening"));
    h.feed.onDelivered((f) => {
      seen.push(f);
      order.push(`delivered ${f.type}`);
    });
    const l = listening([{ source: "store", epoch: E1, floors: { runs: 1 } }]);
    const c = changed("store", E1, 2, ["runs"]);
    expect(h.feed.onFrame(l)).toBe(true);
    expect(h.feed.onFrame(c)).toBe(true);
    expect(seen).toHaveLength(2);
    expect(seen[0]).toBe(l);
    expect(seen[1]).toBe(c);
    expect(order).toEqual(["onListening", "delivered listening", "delivered changed"]);
  });

  it("is not called for an app frame onFrame returns false for", () => {
    const h = harness();
    const seen: Frame[] = [];
    h.feed.onDelivered((f) => seen.push(f));
    expect(h.feed.onFrame({ type: "chat", data: "{}", id: null })).toBe(false);
    expect(seen).toEqual([]);
  });

  it("is not called for a changed frame that fails the parse", () => {
    const h = harness();
    const seen: Frame[] = [];
    h.feed.onFrame(listening([{ source: "store", epoch: E1, floors: {} }]));
    h.feed.onDelivered((f) => seen.push(f));
    expect(() => h.feed.onFrame({ type: "changed", data: "{", id: null })).toThrow();
    expect(seen).toEqual([]);
  });

  it("is not called for a changed frame on another epoch than its source's", () => {
    const h = harness();
    const seen: Frame[] = [];
    h.feed.onFrame(listening([{ source: "store", epoch: E1, floors: {} }]));
    h.feed.onDelivered((f) => seen.push(f));
    expect(() => h.feed.onFrame(changed("store", E2, 3, ["runs"]))).toThrow();
    expect(seen).toEqual([]);
  });

  it("stops after its unsubscribe; one function registered twice is called twice and one unsubscribe removes one", () => {
    const h = harness();
    const calls: string[] = [];
    const a = (): void => void calls.push("a");
    const offFirst = h.feed.onDelivered(a);
    h.feed.onDelivered(a);
    const offB = h.feed.onDelivered(() => calls.push("b"));
    h.feed.onFrame(listening([{ source: "store", epoch: E1, floors: {} }]));
    expect(calls).toEqual(["a", "a", "b"]);
    offFirst();
    offB();
    h.feed.onFrame(changed("store", E1, 2, ["runs"]));
    expect(calls).toEqual(["a", "a", "b", "a"]);
  });

  it("a listener that throws is reported, the next listener still runs and the frame stays taken", () => {
    const reported: unknown[] = [];
    vi.stubGlobal("reportError", (e: unknown) => reported.push(e));
    const h = harness();
    const boom = new Error("listener");
    const seen: Frame[] = [];
    h.feed.onDelivered(() => {
      throw boom;
    });
    h.feed.onDelivered((f) => seen.push(f));
    const l = listening([{ source: "store", epoch: E1, floors: {} }]);
    expect(h.feed.onFrame(l)).toBe(true);
    expect(reported).toEqual([boom]);
    expect(seen).toEqual([l]);
  });
});
