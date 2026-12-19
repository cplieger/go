import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { LifecycleEvent } from "../lifecycle.js";
import type { Frame } from "../stream.js";
import { helloFrame, scriptedFetch } from "../test-helpers/scripted-fetch.js";
import { createFeed } from "./feed.js";
import { E1, listening } from "./test-helpers/feed-harness.js";
import type { Feed, FeedStream } from "./types.js";
import { FEED_VERSION } from "./version.js";

interface Spawn {
  readonly url: URL;
  readonly options: unknown;
  /** The host's end of the worker's port. */
  readonly host: MessagePort;
}

let spawns: Spawn[] = [];
let feed: Feed<Record<string, never>> | null = null;
let base: HTMLBaseElement | null = null;

class RecordingSharedWorker {
  readonly port: MessagePort;
  readonly addEventListener = (): void => undefined;

  constructor(url: string, options: unknown) {
    const channel = new MessageChannel();
    this.port = channel.port1;
    spawns.push({ url: new URL(url, document.baseURI), options, host: channel.port2 });
  }
}

beforeEach(() => {
  spawns = [];
  vi.stubGlobal("SharedWorker", RecordingSharedWorker);
});

afterEach(() => {
  feed?.attachment?.detach("logout");
  feed = null;
  base?.remove();
  base = null;
});

function open(stream: FeedStream): Feed<Record<string, never>> {
  feed = createFeed({
    feedVersion: FEED_VERSION,
    kinds: {},
    logged: [],
    catchUp: () => Promise.resolve({ ok: false, failure: "refused" }),
    stream,
  });
  return feed;
}

async function waitFor(what: string, pred: () => boolean): Promise<void> {
  const deadline = performance.now() + 2000;
  while (!pred()) {
    if (performance.now() > deadline) {
      throw new Error(`timed out waiting for ${what}`);
    }
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
}

function spawnOf(stream: FeedStream): Spawn {
  open(stream);
  expect(spawns).toHaveLength(1);
  return spawns[0] as Spawn;
}

describe("createFeed's stream option opens the shared worker", () => {
  it("as a classic worker at the entry URL, the stream path its only query parameter", () => {
    const { url, options } = spawnOf({ path: "/api/a b&c", worker: "/assets/feed_worker-abc.js" });
    expect(url.origin).toBe(location.origin);
    expect(url.pathname).toBe("/assets/feed_worker-abc.js");
    expect([...url.searchParams]).toEqual([["stream", "/api/a b&c"]]);
    expect(url.hash).toBe("");
    expect(options).toEqual({ name: "@cplieger/sse/feed", type: "classic" });
  });

  it("keeps the entry URL's own query parameters beside the stream path", () => {
    const { url } = spawnOf({ path: "/events", worker: "/w.js?v=1" });
    expect(url.pathname).toBe("/w.js");
    expect([...url.searchParams]).toEqual([
      ["v", "1"],
      ["stream", "/events"],
    ]);
  });

  it("resolves a relative entry URL against the document's base URL", () => {
    base = document.createElement("base");
    base.href = "/sub/";
    document.head.append(base);
    const { url } = spawnOf({ path: "/events", worker: "w.js" });
    expect(url.pathname).toBe("/sub/w.js");
  });

  it("as a module worker when the stream says so", () => {
    const { options } = spawnOf({ path: "/events", worker: "/w.js", type: "module" });
    expect(options).toEqual({ name: "@cplieger/sse/feed", type: "module" });
  });

  it.each([
    ["a stream query parameter", "/w.js?zq9canary&stream=/old", 'has its own "stream" parameter'],
    [
      "a stream query parameter after another",
      "/w.js?v=zq9canary&stream=/old",
      'has its own "stream" parameter',
    ],
    ["a fragment", "/w.js#zq9canary", "has a fragment"],
    ["an empty fragment", "/w.js?zq9canary#", "has a fragment"],
    ["no URL the parser accepts", "http://zq9canary@[", "is not a URL"],
  ])("refuses an entry URL with %s, spawning nothing and naming no value", (_, worker, rule) => {
    expect(() => {
      open({ path: "/events", worker });
    }).toThrow(new RangeError(`createFeed: stream.worker ${rule}`));
    expect(spawns).toEqual([]);
  });

  it("refuses a stream path that is not root-relative, naming no value", () => {
    expect(() => {
      open({ path: "zq9canary", worker: "/w.js" });
    }).toThrow(new RangeError("createFeed: stream.path is not a root-relative path"));
    expect(spawns).toEqual([]);
  });
});

describe("onDelivered in stream mode", () => {
  const frame = listening([{ source: "store", epoch: E1, floors: {} }]);

  it("a frame the shared worker posts reaches the listener", async () => {
    const f = open({ path: "/events", worker: "/w.js" });
    const seen: Frame[] = [];
    f.onDelivered((delivered) => seen.push(delivered));
    (spawns[0] as Spawn).host.postMessage({ type: "frame", frame, generation: 1 });
    await waitFor("the delivered frame", () => seen.length === 1);
    expect(seen.map((s) => [s.type, s.data])).toEqual([["listening", frame.data]]);
  });

  describe("with no SharedWorker", () => {
    /** Opens the per-tab fallback, lets `listen` register on the feed, then delivers `frame`. */
    async function deliverByFallback(
      events: LifecycleEvent[],
      listen: (f: Feed<Record<string, never>>) => void,
    ): Promise<void> {
      vi.stubGlobal("SharedWorker", undefined);
      const sf = scriptedFetch();
      vi.stubGlobal("fetch", sf.fetch);
      const f = open({ path: "/events", worker: "/w.js", onLifecycle: (ev) => events.push(ev) });
      expect(f.attachment?.mode()).toBe("fallback");
      listen(f);
      await waitFor("the fallback's connection", () => sf.connections.length === 1);
      sf.connections[0]?.push(`${helloFrame()}event: listening\ndata: ${frame.data}\n\n`);
    }

    it("a frame the fallback stream delivers reaches the listener", async () => {
      const seen: Frame[] = [];
      await deliverByFallback([], (f) => {
        f.onDelivered((delivered) => seen.push(delivered));
      });
      await waitFor("the delivered frame", () => seen.length === 1);
      expect(seen.map((s) => [s.type, s.data])).toEqual([["listening", frame.data]]);
    });

    it("a listener that throws leaves the frame taken: no frame_rejected record", async () => {
      const reported: unknown[] = [];
      vi.stubGlobal("reportError", (e: unknown) => reported.push(e));
      const events: LifecycleEvent[] = [];
      const seen: Frame[] = [];
      await deliverByFallback(events, (f) => {
        f.onDelivered(() => {
          throw new Error("listener");
        });
        f.onDelivered((delivered) => seen.push(delivered));
      });
      await waitFor("the delivered frame", () => seen.length === 1);
      expect(reported).toHaveLength(1);
      expect(events.filter((e) => e.kind === "frame_rejected")).toEqual([]);
    });
  });
});
