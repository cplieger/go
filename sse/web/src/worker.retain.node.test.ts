import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { retainListening } from "./feed/retain.js";
import type { LifecycleEvent } from "./lifecycle.js";
import type { TabToWorker, WorkerToTab } from "./port-protocol.js";
import type { Frame } from "./stream.js";
import {
  FAKE_CLOCK,
  KEEPALIVE_FRAME,
  type ScriptedFetch,
  flush,
  frame,
  helloFrame,
  scriptedFetch,
} from "./test-helpers/scripted-fetch.js";
import { createVersionMap } from "./versions.js";
import { type WorkerHost, type WorkerHostOptions, createWorkerHost } from "./worker.js";

const A = "aaaaaaaaaaaaaaaa";
const E1 = "9f2c4e1a7b3d5f60819a2b3c4d5e6f70";
const W1 = "3.4";
const HB = 60_000;

const LISTENING = `{"feed":2,"wire":"${W1}","sources":[{"source":"store","epoch":"${E1}","floors":{"runs":5}}]}`;
const changedData = (rev: number): string =>
  `{"source":"store","epoch":"${E1}","rev":${String(rev)},"kinds":["runs"]}`;

const hosts: WorkerHost[] = [];

function hostWith(
  retain: WorkerHostOptions["retain"],
  deliver?: WorkerHostOptions["deliver"],
): { host: WorkerHost; sf: ScriptedFetch } {
  const sf = scriptedFetch();
  const host = createWorkerHost({
    url: "/events",
    fetch: sf.fetch,
    versions: createVersionMap(),
    heartbeatMs: HB,
    revalidate: () => Promise.resolve(),
    ...(retain === undefined ? {} : { retain }),
    ...(deliver === undefined ? {} : { deliver }),
  });
  hosts.push(host);
  return { host, sf };
}

type Attach = Extract<TabToWorker, { type: "attach" }>;

interface Tab {
  /** Every frame, state message and record the host posted, in order. */
  readonly got: WorkerToTab[];
  /** A page that sleeps answers no heartbeat until it wakes. */
  asleep: boolean;
}

/** A tab's port, which answers each heartbeat while it is awake. */
function tab(host: WorkerHost, tabId: string, over: Partial<Attach> = {}): Tab {
  const channel = new MessageChannel();
  const got: WorkerToTab[] = [];
  const self: Tab = { got, asleep: false };
  channel.port2.onmessage = (event: MessageEvent) => {
    const m = event.data as WorkerToTab;
    if (m.type === "frame" || m.type === "state" || m.type === "lifecycle") {
      got.push(m);
    } else if (m.type === "heartbeat" && !self.asleep) {
      const ack: TabToWorker = { type: "heartbeat_ack", seq: m.seq };
      channel.port2.postMessage(ack);
    }
  };
  host.attach(channel.port1);
  const attach: TabToWorker = {
    type: "attach",
    tabId,
    visible: true,
    online: true,
    hadWorker: false,
    tag: "",
    ...over,
  };
  channel.port2.postMessage(attach);
  return self;
}

const settle = (): Promise<void> => flush(10);

async function open(sf: ScriptedFetch): Promise<void> {
  await settle();
  sf.connections.at(-1)?.push(helloFrame({ epoch: A }));
  await settle();
}

async function push(sf: ScriptedFetch, type: string, data: string, id: string | null) {
  sf.connections.at(-1)?.push(frame(type, data, id));
  await settle();
}

const frames = (got: readonly WorkerToTab[]): Frame[] =>
  got.flatMap((m) => (m.type === "frame" ? [m.frame] : []));

const records = (got: readonly WorkerToTab[]): LifecycleEvent[] =>
  got.flatMap((m) => (m.type === "lifecycle" ? [m.event] : []));

async function beats(n: number, sf: ScriptedFetch): Promise<void> {
  for (let i = 0; i < n; i++) {
    vi.advanceTimersByTime(HB / 2);
    sf.connections.at(-1)?.push(KEEPALIVE_FRAME);
    await settle();
    vi.advanceTimersByTime(HB / 2);
    sf.connections.at(-1)?.push(KEEPALIVE_FRAME);
    await settle();
  }
}

beforeEach(() => {
  vi.useFakeTimers(FAKE_CLOCK);
});

afterEach(async () => {
  for (const host of hosts.splice(0)) {
    host.close();
  }
  await flush(4);
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("createWorkerHost: retain", () => {
  it("an attaching tab receives the retained frame inside onAttach before any later frame", async () => {
    const { host, sf } = hostWith(retainListening);
    const first = tab(host, "t1");
    await open(sf);
    await push(sf, "listening", LISTENING, null);
    await push(sf, "changed", changedData(9), `${A}:1`);
    const second = tab(host, "t2");
    await settle();
    await push(sf, "changed", changedData(10), `${A}:2`);

    const retained = `{"feed":2,"wire":"${W1}","sources":[{"source":"store","epoch":"${E1}","floors":{"runs":9}}]}`;
    const generation = host.stream().state().generation;
    expect(second.got.map((m) => m.type)).toEqual(["frame", "state", "lifecycle", "frame"]);
    expect(second.got[0]).toEqual({
      type: "frame",
      frame: { type: "listening", data: retained, id: null },
      generation,
    });
    expect(frames(second.got)[1]?.data).toBe(changedData(10));
    expect(frames(first.got).map((f) => f.type)).toEqual(["listening", "changed", "changed"]);
  });

  it("a host without retain posts no frame at the attach", async () => {
    const { host, sf } = hostWith(undefined);
    tab(host, "t1");
    await open(sf);
    await push(sf, "listening", LISTENING, null);
    const second = tab(host, "t2");
    await settle();
    expect(frames(second.got)).toEqual([]);
  });

  it("the retained frame is cleared when the connection ends", async () => {
    const { host, sf } = hostWith(retainListening);
    tab(host, "t1");
    await open(sf);
    await push(sf, "listening", LISTENING, null);
    sf.connections.at(-1)?.end();
    await settle();
    expect(host.stream().state().kind).not.toBe("open");
    const second = tab(host, "t2");
    await settle();
    expect(frames(second.got)).toEqual([]);
  });

  it("a throw from retain drops it and reconnects the host's stream", async () => {
    const reported: unknown[] = [];
    vi.stubGlobal("reportError", (e: unknown) => reported.push(e));
    const boom = new Error("retain failed");
    const { host, sf } = hostWith((r, f) => {
      if (f.type === "boom") {
        throw boom;
      }
      return retainListening(r, f);
    });
    const first = tab(host, "t1");
    await open(sf);
    await push(sf, "listening", LISTENING, null);
    await push(sf, "boom", "{}", null);
    expect(reported).toEqual([boom]);
    expect(sf.connections).toHaveLength(2);
    expect(frames(first.got).map((f) => f.type)).toEqual(["listening", "boom"]);
    const second = tab(host, "t2");
    await settle();
    expect(frames(second.got)).toEqual([]);
  });
});

describe("createWorkerHost: a tab that slept", () => {
  /** Two tabs on an open stream, the second asleep until its port expired. */
  async function asleep(): Promise<{ host: WorkerHost; sf: ScriptedFetch; second: Tab }> {
    const { host, sf } = hostWith(retainListening);
    tab(host, "t1");
    const second = tab(host, "t2");
    await open(sf);
    await push(sf, "listening", LISTENING, null);
    second.asleep = true;
    await beats(5, sf);
    second.got.length = 0;
    return { host, sf, second };
  }

  it("gets what it missed as the retained frame, before any later one and before it counts as repaired", async () => {
    const { host, sf, second } = await asleep();
    await push(sf, "changed", changedData(9), `${A}:1`);
    expect(second.got).toEqual([]);

    second.asleep = false;
    await beats(1, sf);
    await push(sf, "changed", changedData(10), `${A}:2`);

    const retained = `{"feed":2,"wire":"${W1}","sources":[{"source":"store","epoch":"${E1}","floors":{"runs":9}}]}`;
    expect(frames(second.got).map((f) => f.data)).toEqual([retained, changedData(10)]);
    const repaired = second.got.findIndex(
      (m) => m.type === "lifecycle" && m.event.kind === "port_repaired",
    );
    expect(second.got.findIndex((m) => m.type === "frame")).toBe(0);
    expect(repaired).toBeGreaterThan(0);
    expect(host.stream().state().kind).toBe("open");
  });

  it("hears of a connection that broke meanwhile", async () => {
    const { host, sf, second } = await asleep();
    sf.connections.at(-1)?.end();
    await settle();
    const now = host.stream().state();
    expect(now.kind).not.toBe("open");
    expect(second.got).toEqual([]);

    second.asleep = false;
    vi.advanceTimersByTime(HB);
    await settle();
    const present = host.stream().state();
    expect(second.got.slice(0, 2)).toEqual([
      { type: "state", state: present, scope: true },
      {
        type: "lifecycle",
        event: { kind: "state", from: "open", to: present.kind, generation: present.generation },
      },
    ]);
  });

  it("hears once of a change that its own return causes", async () => {
    const { host, sf } = hostWith(retainListening);
    const only = tab(host, "t1");
    await open(sf);
    await push(sf, "listening", LISTENING, null);
    only.asleep = true;
    await beats(3, sf);
    only.got.length = 0;
    // The one tab is out of reach, so its last beat leaves the stream with nobody who looks at it.
    vi.advanceTimersByTime(HB * 2);
    await settle();
    expect(host.stream().state().kind).not.toBe("open");
    only.asleep = false;
    vi.advanceTimersByTime(HB);
    await settle();
    const moves = records(only.got).filter((e) => e.kind === "state");
    expect(moves[0]?.from).toBe("open");
    // Each begins where the one before ended, so none is told twice.
    expect(moves.slice(1).map((e) => e.from)).toEqual(moves.slice(0, -1).map((e) => e.to));
  });

  it("gets no retained frame outside its scope, neither when it attaches nor when it wakes", async () => {
    const last: WorkerHostOptions["retain"] = (_held, f) => f;
    const { host, sf } = hostWith(last, (f, scope) => scope.has(f.data));
    tab(host, "t1");
    await open(sf);
    await push(sf, "note", "b", null);
    const other = tab(host, "t2", { scope: ["a"] });
    const its = tab(host, "t3", { scope: ["b"] });
    await settle();
    expect([frames(other.got).length, frames(its.got).length]).toEqual([0, 1]);

    other.asleep = true;
    its.asleep = true;
    await beats(5, sf);
    other.got.length = 0;
    its.got.length = 0;
    other.asleep = false;
    its.asleep = false;
    await beats(1, sf);
    expect(records(other.got).some((e) => e.kind === "port_repaired")).toBe(true);
    expect([frames(other.got).length, frames(its.got).length]).toEqual([0, 1]);
  });

  it("hears of the sign-in that ended meanwhile, once", async () => {
    const { host, sf, second } = await asleep();
    sf.expect({ status: 401 });
    sf.connections.at(-1)?.end();
    await settle();
    vi.advanceTimersByTime(HB);
    await settle();
    expect(host.stream().state().kind).toBe("stopped");
    expect(second.got).toEqual([]);

    const lost = (): LifecycleEvent[] => records(second.got).filter((e) => e.kind === "auth_lost");
    second.asleep = false;
    vi.advanceTimersByTime(HB);
    await settle();
    expect(lost()).toEqual([{ kind: "auth_lost", route: "stream", status: 401 }]);
    expect(records(second.got).find((e) => e.kind === "state")).toMatchObject({ to: "stopped" });

    second.asleep = true;
    vi.advanceTimersByTime(HB * 5);
    await settle();
    second.asleep = false;
    vi.advanceTimersByTime(HB);
    await settle();
    expect(records(second.got).filter((e) => e.kind === "port_repaired")).toHaveLength(2);
    expect(lost()).toHaveLength(1);
  });
});
