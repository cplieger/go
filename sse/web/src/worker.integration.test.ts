import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import type { LifecycleEvent } from "./lifecycle.js";
import type { Frame } from "./stream.js";
import { createStream } from "./stream.js";
import {
  type TabAttachment,
  type TabFallback,
  type TabRevalidateContext,
  attachToWorker,
} from "./tab.js";
import {
  FIXTURE_PROXY_PREFIX,
  type FixtureClient,
  fixtureClient,
} from "./test-helpers/fixture-client.js";
import workerUrl from "./test-helpers/worker-entry.ts?sharedworker&url";
import { type VersionMap, createVersionMap } from "./versions.js";

const SKIP_REASON =
  "sse fixture not started: set SSE_FIXTURE to the binary built from internal/ssefixture";
const fixture = import.meta.env["SSE_FIXTURE"];
if (!fixture) {
  console.warn(`[vitest] ${SKIP_REASON}`);
}
const HB = 300;
const HIDDEN = 1500;

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => {
    setTimeout(resolve, ms);
  });
}

async function waitFor(
  what: string,
  pred: () => boolean | Promise<boolean>,
  timeoutMs = 8000,
): Promise<void> {
  const deadline = performance.now() + timeoutMs;
  while (!(await pred())) {
    if (performance.now() > deadline) {
      throw new Error(`timed out waiting for ${what}`);
    }
    await sleep(20);
  }
}

interface Page {
  readonly attachment: TabAttachment;
  readonly events: LifecycleEvent[];
  readonly frames: Frame[];
  readonly runs: TabRevalidateContext[];
  readonly workers: SharedWorker[];
  /** The fallback stream's version map, when this page fell back. */
  readonly fallbackVersions: VersionMap | null;
  ofKind<K extends LifecycleEvent["kind"]>(kind: K): Extract<LifecycleEvent, { kind: K }>[];
  /** Sends a test-only message to the worker over this page's current port. */
  send(message: Record<string, unknown>): void;
  /** While `on`, the page answers no heartbeat, as one the browser froze. */
  sleep(on: boolean): void;
}

interface PageOptions {
  readonly bundle?: string;
  readonly tag?: string;
  readonly url?: string;
  readonly supported?: boolean;
  readonly heartbeatMs?: number;
  /** The event type whose last frame the worker retains. */
  readonly retain?: string;
  /**
   * Query options of every respawned worker, each under a name of its own: a silent worker is
   * alive, so a spawn under its name would reach it again.
   */
  readonly respawn?: Readonly<Record<string, string>>;
  readonly fixtureUrl: string;
}

function page(opts: PageOptions): Page {
  const events: LifecycleEvent[] = [];
  const frames: Frame[] = [];
  const runs: TabRevalidateContext[] = [];
  const workers: SharedWorker[] = [];
  let fallbackVersions: VersionMap | null = null;
  let asleep = false;
  const heartbeatMs = opts.heartbeatMs ?? HB;
  const query = new URLSearchParams({
    fixture: opts.fixtureUrl,
    heartbeat: String(heartbeatMs),
    hidden: String(HIDDEN),
    bundle: opts.bundle ?? "1",
    ...(opts.retain === undefined ? {} : { retain: opts.retain }),
  });
  // Vite serves the entry as a module worker in dev; the classic form is the production bundle's.
  const url = opts.url ?? `${workerUrl}${workerUrl.includes("?") ? "&" : "?"}${query.toString()}`;
  const name = `sse-${opts.bundle ?? "1"}`;
  const attachment = attachToWorker({
    heartbeatMs,
    tag: opts.tag ?? "",
    ...(opts.supported === undefined ? {} : { supported: opts.supported }),
    spawn() {
      const worker =
        opts.respawn === undefined || workers.length === 0
          ? new SharedWorker(url, { name, type: "module" })
          : new SharedWorker(`${url}&${new URLSearchParams(opts.respawn).toString()}`, {
              name: `${name}-respawn-${String(workers.length)}`,
              type: "module",
            });
      const post = worker.port.postMessage.bind(worker.port);
      worker.port.postMessage = ((message: { readonly type?: string }) => {
        if (!asleep || message.type !== "heartbeat_ack") {
          post(message);
        }
      }) as typeof worker.port.postMessage;
      workers.push(worker);
      return worker;
    },
    fallback(): TabFallback {
      const versions = createVersionMap();
      const headers: Record<string, string> = {};
      fallbackVersions = versions;
      const stream = createStream({
        url: `${opts.fixtureUrl}/events`,
        versions,
        headers,
        onFrame(frame) {
          frames.push(frame);
        },
        onLifecycle(ev) {
          events.push(ev);
        },
        revalidate(ctx) {
          runs.push(ctx);
          return Promise.resolve();
        },
      });
      return { stream, versions, headers };
    },
    onFrame(frame) {
      frames.push(frame);
    },
    onLifecycle(ev) {
      events.push(ev);
    },
    revalidate(ctx) {
      runs.push(ctx);
      return Promise.resolve();
    },
  });
  return {
    attachment,
    events,
    frames,
    runs,
    workers,
    get fallbackVersions() {
      return fallbackVersions;
    },
    ofKind(kind) {
      return events.filter((e) => e.kind === kind) as Extract<
        LifecycleEvent,
        { kind: typeof kind }
      >[];
    },
    send(message) {
      workers[workers.length - 1]?.port.postMessage(message);
    },
    sleep(on) {
      asleep = on;
    },
  };
}

/** The frame the fixture's connect hook writes on every connection. */
const GREETING = '{"type":"connected"}';

/** Each published frame the page was given, as its event type and data. */
function given(p: Page): [string, string][] {
  return p.frames.filter((f) => f.data !== GREETING).map((f) => [f.type, f.data]);
}

/** Until the test ends, the page is one served over plain HTTP: no secure context, no randomUUID. */
function plainHttp(): void {
  const uuid = Object.getOwnPropertyDescriptor(Crypto.prototype, "randomUUID");
  if (uuid === undefined) {
    throw new Error("this engine has no crypto.randomUUID to take away");
  }
  onTestFinished(() => {
    Object.defineProperty(Crypto.prototype, "randomUUID", uuid);
  });
  Reflect.deleteProperty(Crypto.prototype, "randomUUID");
  vi.stubGlobal("isSecureContext", false);
  expect([typeof crypto.randomUUID, globalThis.isSecureContext]).toEqual(["undefined", false]);
}

function setHidden(hidden: boolean): void {
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => (hidden ? "hidden" : "visible"),
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

const sharedWorkerAvailable = Boolean(fixture) && typeof SharedWorker !== "undefined";

describe.skipIf(!sharedWorkerAvailable)("worker host and tabs against the sse fixture", () => {
  let client: FixtureClient;
  let fixtureUrl: string;
  let pages: Page[] = [];
  let bundle = 0;

  function open(opts: Omit<PageOptions, "fixtureUrl"> = {}): Page {
    const p = page({ ...opts, fixtureUrl, bundle: opts.bundle ?? String(bundle) });
    pages.push(p);
    return p;
  }

  beforeEach(async () => {
    fixtureUrl = `${location.origin}${FIXTURE_PROXY_PREFIX}`;
    client = fixtureClient(fixtureUrl);
    await client.reset();
    bundle++;
    setHidden(false);
  });

  afterEach(async () => {
    for (const p of pages) {
      p.attachment.detach();
    }
    pages = [];
    Reflect.deleteProperty(document, "visibilityState");
    await client.reset();
    await sleep(HIDDEN + 500);
  });

  it("two pages hold one connection and a third attaches to the same worker", async () => {
    const a = open();
    const b = open();
    await waitFor("open", () => a.ofKind("state").some((e) => e.to === "open"));
    await waitFor(
      "hello on both",
      () => b.ofKind("hello").length > 0 || a.ofKind("hello").length > 0,
    );
    expect((await client.state()).clients).toBe(1);
    const c = open();
    await waitFor("third attached", () => c.attachment.state()?.kind === "open");
    expect(c.ofKind("tab_attached")).toEqual([
      { kind: "tab_attached", replaced: false, state: "open" },
    ]);
    expect((await client.state()).clients).toBe(1);
    const before = (await client.state()).v3_connects;
    await client.publish({ data: "shared" });
    await waitFor("frame everywhere", () =>
      [a, b, c].every((p) => p.frames.some((f) => f.data === "shared")),
    );
    expect((await client.state()).v3_connects).toBe(before);
  });

  it("hiding one of two pages does not start the hidden timer; hiding both does and showing either reconnects and revalidates once", async () => {
    const a = open();
    const b = open();
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    b.attachment.detach();
    pages = [a];
    await sleep(HIDDEN + 300);
    expect(a.attachment.state()?.kind).toBe("open");
    setHidden(true);
    // The state message reaches the tab before the hidden_closed record.
    await waitFor("hidden_closed", () => a.ofKind("hidden_closed").length > 0, HIDDEN + 3000);
    expect(a.ofKind("hidden_closed")).toHaveLength(1);
    expect(a.attachment.state()?.kind).toBe("hidden_closed");
    await waitFor("server saw close", async () => (await client.state()).clients === 0);
    const revalidates = a.ofKind("revalidate").length;
    setHidden(false);
    await waitFor("reopened", () => a.ofKind("reopened").length === 1);
    expect(a.ofKind("revalidate").length).toBe(revalidates + 1);
    expect(a.ofKind("revalidate").at(-1)?.cause).toBe("visible");
  });

  it("a worker told to close stops heartbeating; the visible page reports worker_dead at 3 x heartbeatMs, re-spawns with hadWorker and the fresh host's first revalidate is full", async () => {
    const a = open();
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    await client.mutate("chat", "closed-1");
    a.send({ type: "test:close" });
    await waitFor("worker_dead", () => a.ofKind("worker_dead").length === 1, 3 * HB + 4000);
    // Firefox rounds its clocks to 1 ms, so its reading can be 1 ms short.
    expect(a.ofKind("worker_dead")[0]?.sinceLastPortMessageMs).toBeGreaterThanOrEqual(3 * HB - 1);
    await waitFor(
      "recovered",
      () => a.workers.length === 2 && a.attachment.state()?.kind === "open",
    );
    await waitFor("full run", () => a.runs.some((r) => r.full));
    expect(a.attachment.mode()).toBe("worker");
  });

  it("the same close with the page hidden produces no worker_dead until shown; on show the ping goes unanswered for the window and then re-spawns", async () => {
    const a = open();
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    setHidden(true);
    await sleep(HB);
    a.send({ type: "test:close" });
    await sleep(4 * HB);
    expect(a.ofKind("worker_dead")).toEqual([]);
    setHidden(false);
    await sleep(2 * HB);
    expect(a.ofKind("worker_dead")).toEqual([]);
    await waitFor("worker_dead", () => a.ofKind("worker_dead").length === 1, 3 * HB + 2000);
    expect(a.workers).toHaveLength(2);
  });

  it("a throttled worker is not dead: a stalled heartbeat timer released before the ping window ends yields a pong and no second worker", async () => {
    const a = open();
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    setHidden(true);
    a.send({ type: "test:pause", ms: 8 * HB });
    await sleep(8 * HB);
    setHidden(false);
    await sleep(3 * HB + 200);
    expect(a.ofKind("worker_dead")).toEqual([]);
    expect(a.workers).toHaveLength(1);
    expect(a.attachment.state()?.kind).toBe("open");
  });

  it("bfcache: pagehide closes the port, the host posts nothing to it, and pageshow re-attaches the same tabId earning one per-port full", async () => {
    const a = open();
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    const detachedBefore = a.ofKind("tab_detached").length;
    window.dispatchEvent(new Event("pagehide"));
    await sleep(2 * HB);
    const framesBefore = a.frames.length;
    await client.publish({ data: "while-cached" });
    await sleep(2 * HB);
    expect(a.frames.length).toBe(framesBefore);
    expect(a.ofKind("tab_detached").length).toBeGreaterThanOrEqual(detachedBefore);
    window.dispatchEvent(new Event("pageshow"));
    await waitFor("per-port full", () => a.runs.some((r) => r.full));
    expect(a.workers).toHaveLength(2);
  });

  it("the wedged-worker ladder: a blocked message pump yields two silent re-spawns and then worker_unavailable{silent} with the per-tab stream", async () => {
    const a = open();
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    await sleep(2 * HB);
    a.send({ type: "test:block", ms: 12 * HB });
    await waitFor("fallback", () => a.attachment.mode() === "fallback", 12 * HB + 4000);
    expect(a.ofKind("worker_unavailable")).toEqual([
      { kind: "worker_unavailable", cause: "silent" },
    ]);
    expect(a.workers).toHaveLength(3);
    await waitFor("per-tab open", () => a.attachment.state()?.kind === "open");
  });

  it("a live worker that goes silent is replaced, and the page gets the next event from the new one", async () => {
    const a = open({ respawn: {} });
    await waitFor("hello", () => a.ofKind("hello").length === 1);
    a.send({ type: "test:silence" });
    // The second hello can only come from the new worker, since the silent one posts nothing.
    await waitFor("the new worker's hello", () => a.ofKind("hello").length === 2);
    await client.publish({ name: "note", data: "next" });
    await waitFor("the next event", () => given(a).length > 0);
    expect(given(a)).toEqual([["note", "next"]]);
    expect(a.ofKind("worker_dead")).toHaveLength(1);
    expect(a.workers).toHaveLength(2);
    expect(a.attachment.mode()).toBe("worker");
    expect(a.ofKind("worker_unavailable")).toEqual([]);
  }, 20_000);

  it("a page whose every new worker is silent too goes on without one, and gets the next event", async () => {
    const a = open({ respawn: { silent: "1" } });
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    // The first worker's heartbeats reach the page before it goes silent, so only the respawns
    // count as spawns that never sent one.
    await sleep(2 * HB);
    a.send({ type: "test:silence" });
    await waitFor("fallback", () => a.attachment.mode() === "fallback");
    await waitFor("per-tab open", () => a.attachment.state()?.kind === "open");
    await client.publish({ name: "note", data: "next" });
    await waitFor("the next event", () => given(a).length > 0);
    expect(given(a)).toEqual([["note", "next"]]);
    expect(a.workers).toHaveLength(3);
    expect(a.ofKind("worker_unavailable")).toEqual([
      { kind: "worker_unavailable", cause: "silent" },
    ]);
  }, 20_000);

  it("a page that joins later gets the retained frame before the next live one, on the same connection", async () => {
    // No page may expire here: a repaired one is given the retained frame again.
    const a = open({ retain: "status", heartbeatMs: 5000 });
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    const { v3_connects: connects } = await client.state();
    await client.publish({ name: "status", data: "one" });
    await client.publish({ name: "status", data: "two" });
    await client.publish({ name: "note", data: "three" });
    await waitFor("the first page's frames", () => given(a).length === 3);

    const b = open({ retain: "status", heartbeatMs: 5000 });
    await waitFor("the second page attached", () => b.ofKind("tab_attached").length === 1);
    await client.publish({ name: "note", data: "four" });
    await waitFor("the live frame", () => b.frames.some((f) => f.data === "four"));
    expect(given(b)).toEqual([
      ["status", "two"],
      ["note", "four"],
    ]);
    expect((await client.state()).v3_connects).toBe(connects);
  }, 20_000);

  it("a page that slept until its port expired gets the retained frame it missed before the next live one, on the same connection", async () => {
    const awake = open({ retain: "status" });
    const slept = open({ retain: "status" });
    await waitFor("both attached", () =>
      [awake, slept].every((p) => p.attachment.state()?.kind === "open"),
    );
    await client.publish({ name: "status", data: "one" });
    await waitFor("the first frame on both", () =>
      [awake, slept].every((p) => given(p).length === 1),
    );
    const { v3_connects: connects } = await client.state();

    slept.sleep(true);
    await waitFor("the port's expiry", () => awake.ofKind("port_expired").length >= 1);
    await client.publish({ name: "status", data: "two" });
    await client.publish({ name: "note", data: "three" });
    await waitFor("the frames on the other page", () => given(awake).length === 3);
    expect(given(slept)).toEqual([["status", "one"]]);

    slept.sleep(false);
    await waitFor("the repair", () => slept.ofKind("port_repaired").length === 1);
    await client.publish({ name: "note", data: "four" });
    await waitFor("the live frame", () => slept.frames.some((f) => f.data === "four"));
    expect(given(slept)).toEqual([
      ["status", "one"],
      ["status", "two"],
      ["note", "four"],
    ]);
    expect((await client.state()).v3_connects).toBe(connects);
  }, 20_000);

  it("the post-deploy branch, server-served: a worker URL answering no script fires error and the page takes the per-tab path at once", async () => {
    const a = open({ url: `${location.origin}/no-such-worker-${String(Date.now())}.js` });
    await waitFor("fallback", () => a.attachment.mode() === "fallback");
    expect(a.ofKind("worker_unavailable")).toEqual([
      { kind: "worker_unavailable", cause: "error" },
    ]);
    await waitFor("per-tab open", () => a.attachment.state()?.kind === "open");
  });

  it.skipIf(!navigator.userAgent.includes("Chrome"))(
    "two hidden ports, one frozen: the profile revalidate resolves without the frozen page and it is repaired with a per-page full",
    async () => {
      const a = open();
      await waitFor("open", () => a.attachment.state()?.kind === "open");
      const raw = new SharedWorker(
        `${workerUrl}${workerUrl.includes("?") ? "&" : "?"}${new URLSearchParams({
          fixture: fixtureUrl,
          heartbeat: String(HB),
          hidden: String(HIDDEN),
          bundle: String(bundle),
        }).toString()}`,
        { name: `sse-${String(bundle)}`, type: "module" },
      );
      const received: { type: string }[] = [];
      raw.port.onmessage = (e: MessageEvent) => {
        received.push(e.data as { type: string });
      };
      raw.port.postMessage({
        type: "attach",
        tabId: "frozen",
        visible: false,
        online: true,
        hadWorker: false,
        tag: "",
      });
      await waitFor("expiry", () => a.ofKind("port_expired").length >= 1, 8 * HB);
      const lastHeartbeat = received.filter((m) => m.type === "heartbeat").at(-1) as
        { type: string; seq: number } | undefined;
      raw.port.postMessage({ type: "heartbeat_ack", seq: lastHeartbeat?.seq ?? 0 });
      await waitFor("repaired", () => received.some((m) => m.type === "stale"));
      await waitFor("its own run", () => received.some((m) => m.type === "revalidate_run"));
      expect(received.find((m) => m.type === "revalidate_run")).toMatchObject({
        ctx: { full: true },
      });
      raw.port.close();
    },
  );

  it("a different content-hashed worker URL gets a second worker and a second connection", async () => {
    const a = open({ bundle: `${String(bundle)}-a` });
    const b = open({ bundle: `${String(bundle)}-b` });
    await waitFor(
      "both open",
      () => a.attachment.state()?.kind === "open" && b.attachment.state()?.kind === "open",
    );
    expect((await client.state()).clients).toBe(2);
    b.attachment.detach();
    pages = [a];
    await waitFor(
      "old worker released its connection",
      async () => (await client.state()).clients === 1,
      HIDDEN + 5000,
    );
  });

  it("where the browser has no SharedWorker, two pages hold two connections and both get the event", async () => {
    vi.stubGlobal("SharedWorker", undefined);
    const a = open();
    const b = open();
    await waitFor(
      "both open",
      () => a.attachment.state()?.kind === "open" && b.attachment.state()?.kind === "open",
    );
    expect(a.attachment.mode()).toBe("fallback");
    expect((await client.state()).clients).toBe(2);
    await client.publish({ data: "each" });
    await waitFor(
      "both received",
      () => a.frames.some((f) => f.data === "each") && b.frames.some((f) => f.data === "each"),
    );
    // No attempt at a worker was made, so none is reported as failed.
    expect([a, b].map((p) => p.ofKind("worker_unavailable"))).toEqual([[], []]);
  });

  it.each([
    { way: "the shared worker", mode: "worker", taken: {} },
    {
      way: "a stream of its own where SharedWorker is gone too",
      mode: "fallback",
      taken: { SharedWorker: undefined },
    },
  ])("a page over plain HTTP gets its events by $way", async ({ mode, taken }) => {
    plainHttp();
    for (const [name, value] of Object.entries(taken)) {
      vi.stubGlobal(name, value);
    }
    const a = open();
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    await client.publish({ name: "note", data: "plain" });
    await waitFor("the event", () => given(a).length > 0);
    expect(given(a)).toEqual([["note", "plain"]]);
    expect(a.attachment.mode()).toBe(mode);
    expect(a.ofKind("worker_unavailable")).toEqual([]);
  });

  it("in fallback mode the tab presents its tag from the first connect, setTag() moves the presence row with one reconnect, and observe() records into the fallback's version map", async () => {
    const tag = `tag_${String(Date.now())}`;
    const next = `${tag}_b`;
    const a = open({ supported: false, tag });
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    expect(a.attachment.mode()).toBe("fallback");
    const row = async (t: string): Promise<{ connected: number } | undefined> =>
      (await client.state()).presence.find((p) => p.tag === t);
    // The tab opens on the hello, which the hub flushes before it records the arrival.
    await waitFor("row present", async () => (await row(tag))?.connected === 1);
    const held = await client.rest("chat", "fallen");
    a.attachment.observe({ kind: "chat", ref: "fallen" }, held.version, held.epoch);
    expect(a.fallbackVersions?.snapshot().held).toEqual([
      { kind: "chat", ref: "fallen", version: held.version },
    ]);
    const before = (await client.state()).v3_connects;
    a.attachment.setTag(next);
    await waitFor(
      "row moved",
      async () => (await row(next))?.connected === 1 && (await row(tag))?.connected === 0,
    );
    expect((await client.state()).v3_connects).toBe(before + 1);
    a.attachment.setTag(next);
    await sleep(2 * HB);
    expect((await client.state()).v3_connects).toBe(before + 1);
    expect(a.attachment.state()?.kind).toBe("open");
  });

  it("reconnect() keeps the cursor and earns a resumed hello; reconnect({resetCursor: true}) earns a fresh one; each is one connect", async () => {
    const a = open();
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    const before = (await client.state()).v3_connects;
    const hellos = a.ofKind("hello").length;
    a.attachment.reconnect();
    await waitFor("resumed hello", () => a.ofKind("hello").length === hellos + 1);
    expect(a.ofKind("hello").at(-1)?.resumed).toBe(true);
    expect((await client.state()).v3_connects).toBe(before + 1);
    a.attachment.reconnect({ resetCursor: true });
    await waitFor("fresh hello", () => a.ofKind("hello").length === hellos + 2);
    expect(a.ofKind("hello").at(-1)?.resumed).toBe(false);
    expect((await client.state()).v3_connects).toBe(before + 2);
    expect(a.attachment.mode()).toBe("worker");
  });

  it("setTag() moves the profile's presence row to the new tag with one reconnect; the same tag again reconnects nothing", async () => {
    const tag = `tag_${String(Date.now())}`;
    const next = `${tag}_b`;
    const a = open({ tag });
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    const row = async (t: string): Promise<{ connected: number } | undefined> =>
      (await client.state()).presence.find((p) => p.tag === t);
    // The tab opens on the hello, which the hub flushes before it records the arrival.
    await waitFor("row present", async () => (await row(tag))?.connected === 1);
    const before = (await client.state()).v3_connects;
    a.attachment.setTag(next);
    await waitFor(
      "row moved",
      async () => (await row(next))?.connected === 1 && (await row(tag))?.connected === 0,
    );
    expect((await client.state()).v3_connects).toBe(before + 1);
    a.attachment.setTag(next);
    await sleep(2 * HB);
    expect((await client.state()).v3_connects).toBe(before + 1);
    expect(a.attachment.state()?.kind).toBe("open");
  });

  it("observe() feeds the host's version map, and one digest's verdict reaches every page's revalidate context", async () => {
    const a = open();
    const b = open();
    await waitFor(
      "both open",
      () => a.attachment.state()?.kind === "open" && b.attachment.state()?.kind === "open",
    );
    const held = await client.rest("chat", "observed");
    a.attachment.observe({ kind: "chat", ref: "observed" }, held.version, held.epoch);
    await sleep(HB);
    const moved = await client.mutate("chat", "observed");
    expect(moved.version).not.toBe(held.version);
    const runsA = a.runs.length;
    const runsB = b.runs.length;
    a.attachment.reconnect({ resetCursor: true });
    await waitFor("verdict in both", () => a.runs.length > runsA && b.runs.length > runsB);
    for (const p of [a, b]) {
      const last = p.runs.at(-1);
      expect(last).toMatchObject({ cause: "hello", full: false });
      expect(last?.changed).toEqual([{ kind: "chat", ref: "observed", version: moved.version }]);
      expect(last?.removed).toEqual([]);
    }
  });

  it("presence through the fixture: connected with the tag, acknowledgements per keepalive, gone at the hidden close and at aliveWindow while the socket stays, alive again on the next ack", async () => {
    const tag = `tag_${String(Date.now())}`;
    // An acknowledgement needs one connection to live for 15 s. At HB a page that stalls for a few
    // seconds is expired, and its stream closed as hidden.
    const a = open({ tag, heartbeatMs: 5000 });
    await waitFor("open", () => a.attachment.state()?.kind === "open");
    const row = async (): Promise<{ connected: number; gone: boolean } | undefined> =>
      (await client.state()).presence.find((p) => p.tag === tag);
    // The tab opens on the hello, which the hub flushes before it records the arrival.
    await waitFor("row present", async () => {
      const present = await row();
      return present?.connected === 1 && !present.gone;
    });
    await waitFor("acknowledgement", () => a.ofKind("alive_ack").length >= 1, 20_000);
    setHidden(true);
    await waitFor("gone at close", async () => (await row())?.gone === true, HIDDEN + 5000);
    setHidden(false);
    await waitFor("reopened", () => a.ofKind("reopened").length === 1);
    a.send({ type: "test:suppress-alive", on: true });
    await client.aliveWindow(1500);
    await sleep(1800);
    const state = await client.state();
    expect(state.clients).toBe(1);
    expect(await row()).toMatchObject({ connected: 1, gone: true });
    a.send({ type: "test:suppress-alive", on: false });
    await waitFor("alive again", async () => (await row())?.gone === false, 20_000);
  }, 60_000);
});
