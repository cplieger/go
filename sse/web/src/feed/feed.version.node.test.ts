import { describe, expect, it } from "vitest";
import { createFeed } from "./feed.js";
import { feedHostOptions } from "./host-options.js";
import * as gen from "./test-helpers/generated-client.js";
import type { FeedOptions } from "./types.js";
import { FEED_VERSION, FeedVersionMismatch } from "./version.js";

const base: FeedOptions<Record<string, unknown>> = {
  feedVersion: FEED_VERSION,
  kinds: gen.KINDS,
  logged: gen.LOGGED_SOURCES,
  catchUp: () => new Promise(() => undefined),
  reconnect: () => undefined,
  reset: () => undefined,
};

describe("createFeed", () => {
  it("createFeed throws FeedVersionMismatch naming both numbers", () => {
    expect(gen.FEED_VERSION).toBe(FEED_VERSION + 1);
    let thrown: unknown;
    try {
      createFeed({ ...base, feedVersion: gen.FEED_VERSION });
    } catch (e) {
      thrown = e;
    }
    expect(thrown).toBeInstanceOf(FeedVersionMismatch);
    const err = thrown as FeedVersionMismatch;
    expect(err.generated).toBe(gen.FEED_VERSION);
    expect(err.library).toBe(FEED_VERSION);
    expect(err.message).toContain(`FEED_VERSION is ${String(gen.FEED_VERSION)}`);
    expect(err.message).toContain(`reads ${String(FEED_VERSION)}`);
  });

  it("checks the version before any other option", () => {
    expect(() => createFeed({ ...base, feedVersion: gen.FEED_VERSION, coalesceMs: -1 })).toThrow(
      FeedVersionMismatch,
    );
  });

  it("refuses coalesceMs outside 0 to 1,000, naming no value", () => {
    for (const ms of [-1, 1_001, Number.NaN, Number.POSITIVE_INFINITY]) {
      expect(() => createFeed({ ...base, coalesceMs: ms })).toThrow(
        new RangeError("createFeed: coalesceMs is not a number from 0 to 1,000"),
      );
    }
    for (const ms of [0, 1_000]) {
      expect(() => createFeed({ ...base, coalesceMs: ms })).not.toThrow();
    }
  });

  // A refusal names the option, never its value.
  it("refuses a kind, source or logged name outside its grammar, naming the entry", () => {
    expect(() => createFeed({ ...base, kinds: { runs: "store", Zq9canary: "store" } })).toThrow(
      new RangeError("createFeed: kinds entry 1 is not a kind name"),
    );
    expect(() => createFeed({ ...base, kinds: { runs: "_zq9canary" } })).toThrow(
      new RangeError("createFeed: kinds entry 0 names no source name"),
    );
    expect(() => createFeed({ ...base, logged: ["store", "2zq9canary"] })).toThrow(
      new RangeError("createFeed: logged[1] is not a source name"),
    );
    expect(() => createFeed({ ...base, kinds: { ["a".repeat(33)]: "store" } })).toThrow(RangeError);
  });

  it("refuses to watch an undeclared kind, naming no kind", () => {
    const feed = createFeed(base);
    const sink = {
      read: () => Promise.resolve(),
      clear: () => undefined,
    };
    expect(() => feed.watch("zq9canary", sink)).toThrow(
      new RangeError("createFeed: watch names a kind the feed does not declare"),
    );
  });
});

describe("feedHostOptions", () => {
  it("refuses a stream parameter that is not root-relative, naming no value", () => {
    expect(() => feedHostOptions("https://app.test/w.js?stream=zq9canary")).toThrow(
      new RangeError('feed worker: the "stream" query parameter is not a root-relative path'),
    );
  });
});
