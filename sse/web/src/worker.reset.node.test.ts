import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createOnlineManager } from "./online.js";
import { createStream } from "./stream.js";
import { type TabAttachment, type TabFallback, attachToWorker } from "./tab.js";
import {
  FAKE_CLOCK,
  type ScriptedFetch,
  flush,
  frame,
  helloFrame,
  scriptedFetch,
} from "./test-helpers/scripted-fetch.js";
import { fakeOnline, fakeVisibility } from "./test-helpers/stream-harness.js";
import { createVersionMap } from "./versions.js";
import { createVisibilityManager } from "./visibility.js";
import { type WorkerHost, type WorkerHostOptions, createWorkerHost } from "./worker.js";

let sf: ScriptedFetch;
let host: WorkerHost | null = null;
const links: TabAttachment[] = [];

beforeEach(() => {
  vi.useFakeTimers(FAKE_CLOCK);
  sf = scriptedFetch();
});

afterEach(async () => {
  for (const link of links.splice(0)) {
    link.detach();
  }
  host?.close();
  host = null;
  await flush();
  vi.useRealTimers();
});

const settle = (): Promise<void> => flush(10);

function hostWith(revalidate: WorkerHostOptions["revalidate"]): WorkerHost {
  host = createWorkerHost({
    url: "/api/events",
    fetch: sf.fetch,
    versions: createVersionMap(),
    revalidate,
    onlineSeed: true,
  });
  return host;
}

interface Tab {
  readonly link: TabAttachment;
  /** The data of each frame the tab was given. */
  readonly got: string[];
}

function tab(h: WorkerHost): Tab {
  const got: string[] = [];
  const link = attachToWorker({
    supported: true,
    spawn: () => {
      const channel = new MessageChannel();
      h.attach(channel.port1);
      return { port: channel.port2, addEventListener: () => undefined };
    },
    fallback: (): TabFallback => {
      throw new Error("no fallback in this test");
    },
    onFrame: (f) => {
      got.push(f.data);
    },
  });
  links.push(link);
  return { link, got };
}

async function openLatest(hello: Record<string, unknown> = {}): Promise<void> {
  await settle();
  sf.connections.at(-1)?.push(helloFrame(hello));
  await settle();
}

async function reset(t: Tab, change: string): Promise<void> {
  t.link.reset(change);
  await settle();
}

describe("TabAttachment.reset over the shared worker", () => {
  const quiet = (): WorkerHost => hostWith(() => Promise.resolve());

  it("two tabs resetting for one change while its connection opens reconnect the stream once", async () => {
    const h = quiet();
    const a = tab(h);
    const b = tab(h);
    await openLatest();
    a.link.reset("b");
    b.link.reset("b");
    await settle();
    expect(sf.connections).toHaveLength(2);
  });

  it("a reset after the reset's connection opened reconnects once more", async () => {
    const a = tab(quiet());
    await openLatest();
    a.link.reset("b");
    await openLatest();
    await reset(a, "b");
    expect(sf.connections).toHaveLength(3);
  });

  it("the new connection presents no cursor", async () => {
    const a = tab(quiet());
    await openLatest({ head: "5" });
    a.link.reconnect();
    await openLatest({ head: "5" });
    await reset(a, "b");
    expect(sf.connections.map((c) => "Last-Event-ID" in c.request.headers)).toEqual([
      false,
      true,
      false,
    ]);
  });

  it("a newer change supersedes a reset whose connection is still opening", async () => {
    const h = quiet();
    const a = tab(h);
    const b = tab(h);
    await openLatest();
    sf.expect({ holdHeaders: true });
    await reset(a, "b");
    await reset(b, "c");
    expect({
      connects: sf.connections.length,
      aborted: sf.connections[1]?.request.aborted,
    }).toEqual({ connects: 3, aborted: true });
  });

  it("the previous account's request answering after the next account's reset reaches no tab, and the new connection does", async () => {
    const a = tab(quiet());
    await openLatest();
    sf.expect({ holdHeaders: true, outrunsAbort: true });
    await reset(a, "A");
    await reset(a, "B");
    const old = sf.connections[1];
    old?.respond();
    old?.push(helloFrame());
    old?.push(frame("note", "of the previous account", null));
    await openLatest();
    sf.connections[2]?.push(frame("note", "of the next account", null));
    await settle();
    expect({ aborted: old?.request.aborted, got: a.got }).toEqual({
      aborted: true,
      got: ["of the next account"],
    });
    expect(sf.connections).toHaveLength(3);
  });

  it("two tabs hearing two changes in crossed order both take frames again, from one surviving connection", async () => {
    const h = quiet();
    const a = tab(h);
    const b = tab(h);
    await openLatest();
    for (let i = 0; i < 3; i++) {
      sf.expect({ holdHeaders: true });
    }
    await reset(a, "X");
    await reset(b, "Y");
    await reset(a, "Y");
    await reset(b, "X");
    const last = sf.connections.at(-1);
    last?.respond();
    last?.push(helloFrame());
    last?.push(frame("note", "next", null));
    await settle();
    expect({
      live: sf.connections.slice(1).filter((c) => !c.request.aborted).length,
      a: a.got,
      b: b.got,
    }).toEqual({ live: 1, a: ["next"], b: ["next"] });
  });

  it("a signed-out 401 answering after the next account's reset leaves the new connection running", async () => {
    const h = quiet();
    const a = tab(h);
    await openLatest();
    sf.expect({ status: 401, noBody: true, holdHeaders: true, outrunsAbort: true });
    await reset(a, "A");
    await reset(a, "B");
    sf.connections[1]?.respond();
    await settle();
    expect({ state: h.stream().state().kind, connects: sf.connections.length }).toEqual({
      state: "connecting",
      connects: 3,
    });
    await openLatest();
    sf.connections[2]?.push(frame("note", "of the next account", null));
    await settle();
    expect(a.got).toEqual(["of the next account"]);
  });

  it("a reset starts a stream a 401 stopped", async () => {
    sf.expect({ status: 401, noBody: true });
    const h = quiet();
    const a = tab(h);
    await settle();
    expect(h.stream().state().kind).toBe("stopped");
    a.link.reset("B");
    await openLatest();
    expect({ state: h.stream().state().kind, connects: sf.connections.length }).toEqual({
      state: "open",
      connects: 2,
    });
  });

  it("a second tab's reset for the change that started a stopped stream joins its connection", async () => {
    sf.expect({ status: 401, noBody: true, holdHeaders: true });
    const h = quiet();
    const a = tab(h);
    const b = tab(h);
    await settle();
    sf.connections[0]?.respond();
    await settle();
    expect(h.stream().state().kind).toBe("stopped");
    await reset(a, "B");
    await reset(b, "B");
    expect(sf.connections).toHaveLength(2);
  });
});

describe("a revalidation of the previous account that answers 401 after the reset", () => {
  interface Run {
    readonly signal: AbortSignal;
    reject(e: unknown): void;
  }

  /** A `revalidate` whose runs stay open until the test ends them. */
  function openRuns(): {
    readonly runs: Run[];
    revalidate(ctx: { readonly signal: AbortSignal }): Promise<void>;
  } {
    const runs: Run[] = [];
    return {
      runs,
      revalidate: (ctx) =>
        new Promise<void>((_resolve, reject) => {
          runs.push({ signal: ctx.signal, reject });
        }),
    };
  }

  const signedOut = (): Error => Object.assign(new Error("signed out"), { status: 401 });

  it("leaves the worker's stream running", async () => {
    const { runs, revalidate } = openRuns();
    const h = hostWith(revalidate);
    const a = tab(h);
    await openLatest();
    expect(runs).toHaveLength(1);
    await reset(a, "b");
    const aborted = runs[0]?.signal.aborted;
    runs[0]?.reject(signedOut());
    await settle();
    expect({
      aborted,
      state: h.stream().state().kind,
      connects: sf.connections.length,
    }).toEqual({ aborted: true, state: "connecting", connects: 2 });
  });

  it("leaves the tab's own stream running in fallback mode", async () => {
    const { runs, revalidate } = openRuns();
    const versions = createVersionMap();
    const stream = createStream({
      url: "/api/events",
      fetch: sf.fetch,
      versions,
      visibility: createVisibilityManager(fakeVisibility().source),
      online: createOnlineManager(fakeOnline().source),
      onFrame: () => undefined,
      revalidate,
    });
    const link = attachToWorker({
      supported: false,
      spawn: () => {
        throw new Error("no worker in this test");
      },
      fallback: (): TabFallback => ({ stream, versions, headers: {} }),
      onFrame: () => undefined,
    });
    links.push(link);
    await openLatest();
    expect(runs).toHaveLength(1);
    link.reset("b");
    await settle();
    const aborted = runs[0]?.signal.aborted;
    runs[0]?.reject(signedOut());
    await settle();
    expect({ aborted, state: stream.state().kind }).toEqual({ aborted: true, state: "connecting" });
  });
});
