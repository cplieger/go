import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FAKE_CLOCK, flush, frame, helloFrame } from "./test-helpers/scripted-fetch.js";
import { type Harness, harness } from "./test-helpers/stream-harness.js";
import { DEFAULT_RETRY_MS, DEFAULT_TIMING } from "./timing.js";

const A = "aaaaaaaaaaaaaaaa";
const B = "bbbbbbbbbbbbbbbb";

beforeEach(() => {
  vi.useFakeTimers(FAKE_CLOCK);
});
afterEach(() => {
  vi.useRealTimers();
});

/** Lets the clock run, in steps short enough that a connection it opens is answered meanwhile. */
async function pass(ms: number): Promise<void> {
  for (let left = ms; left > 0; left -= 1_000) {
    vi.advanceTimersByTime(Math.min(left, 1_000));
    await flush();
  }
}

/** The cursor each connection presented, null for none. */
const presented = (h: Harness): (string | null)[] =>
  h.sf.connections.map((c) => c.request.headers["Last-Event-ID"] ?? null);

describe("an id that names no place on the connection", () => {
  it.each([
    ["a malformed id", frame("message", "lost", "42"), "42"],
    ["an id of another epoch", frame("message", "lost", `${B}:9`), `${B}:9`],
    ["a mark with a malformed id", "id: 42\n\n", "42"],
    ["a mark of another epoch", `id: ${B}:9\n\n`, `${B}:9`],
  ])("%s ends the connection, and the next one presents no cursor", async (_, bytes, id) => {
    const h = harness();
    const conn = await h.open({ resumed: true });
    conn.push(frame("message", "one", `${A}:1`));
    conn.push(bytes);
    conn.push(frame("message", "two", `${A}:3`));
    await flush();
    expect(h.ofKind("bad_cursor")).toEqual([{ kind: "bad_cursor", id }]);
    expect(h.frames.map((f) => f.data)).toEqual(["one"]);
    expect(conn.request.aborted).toBe(true);
    expect(h.stream.cursor()).toBeNull();
    expect(h.stream.state().kind).toBe("backoff");

    await pass(2_000);
    expect(presented(h)).toEqual([null, null]);
    h.last().push(helloFrame({ head: "3" }));
    await flush();
    expect(h.runs.at(-1)?.ctx).toMatchObject({ cause: "hello", full: true });
  });

  it("the full run stays owed when the next connection ends before its greeting", async () => {
    const h = harness();
    const conn = await h.open({ resumed: true });
    conn.push(frame("message", "lost", "42"));
    await flush();
    await pass(2_000);
    h.last().fail();
    await flush();
    await pass(2_000);
    expect(presented(h)).toEqual([null, null, null]);
    h.last().push(helloFrame({ head: "3" }));
    await flush();
    expect(h.runs.at(-1)?.ctx).toMatchObject({ cause: "hello", full: true });
  });

  it("frames held for a run are given up with it, and the next run is full", async () => {
    const h = harness();
    const conn = await h.open({ head: "1" });
    expect(h.runs).toHaveLength(1);
    conn.push(frame("message", "held", `${A}:2`));
    conn.push(frame("message", "lost", `${B}:9`));
    await flush();
    expect(h.frames).toEqual([]);
    h.runs[0]?.resolve();
    await pass(2_000);
    h.last().push(helloFrame({ head: "3" }));
    await flush();
    expect(h.runs.at(-1)?.ctx).toMatchObject({ cause: "hello", full: true });
  });

  it("stays full when a run from before the loss binds its epoch after the next greeting", async () => {
    const h = harness();
    const conn = await h.open({ head: "1" });
    conn.push(frame("message", "lost", "42"));
    await flush();
    await pass(2_000);
    h.last().push(helloFrame({ head: "3" }));
    await flush();
    expect(h.runs).toHaveLength(1);
    h.versions.bind(A);
    h.runs[0]?.resolve();
    await flush();
    expect(h.runs.map((r) => r.ctx.full)).toEqual([false, true]);
  });

  it("a listener that reconnects on the record presents no cursor either", async () => {
    const h: Harness = harness({
      onLifecycle(ev) {
        if (ev.kind === "bad_cursor") {
          h.stream.reconnect();
        }
      },
    });
    const conn = await h.open({ resumed: true });
    conn.push(frame("message", "one", `${A}:1`));
    conn.push(frame("message", "lost", "42"));
    await flush();
    expect(presented(h)).toEqual([null, null]);
    h.last().push(helloFrame({ head: "3" }));
    await flush();
    expect(h.stream.state().kind).toBe("open");
    expect(h.runs.at(-1)?.ctx).toMatchObject({ full: true });
  });

  it("a frame with no id, and an id of this connection, still work", async () => {
    const h = harness();
    const conn = await h.open({ resumed: true });
    conn.push(frame("message", "idless", null));
    conn.push(`id: ${A}:7\n\n`);
    await flush();
    expect(h.ofKind("bad_cursor")).toEqual([]);
    expect(h.stream.cursor()).toEqual({ epoch: A, offset: "7" });
    expect(h.stream.state().kind).toBe("open");
  });

  it("a server that numbers every frame wrong is asked again on the curve, not in a loop", async () => {
    vi.spyOn(Math, "random").mockReturnValue(1);
    const h = harness();
    const start = Date.now();
    const at: number[] = [];
    h.stream.start();
    await flush();
    while (Date.now() - start < 80_000) {
      if (h.sf.connections.length > at.length) {
        at.push(Date.now() - start);
        h.last().push(helloFrame({ resumed: true }) + frame("message", "x", "42"));
        await flush();
        expect(h.stream.state().kind).toBe("backoff");
      }
      await pass(500);
    }
    expect(at).toEqual([0, 2_000, 4_000, 6_000, 10_000, 18_000, 34_000, 64_000]);
    expect(presented(h).every((id) => id === null)).toBe(true);
  });
});

describe("a stream that a restart cut off", () => {
  it("comes back after the server's retry time and a random part above it", async () => {
    const waits: number[] = [];
    for (const draw of [0, 0.25, 0.5, 0.999]) {
      vi.spyOn(Math, "random").mockReturnValue(draw);
      const h = harness();
      const conn = await h.open({ resumed: true });
      conn.push('event: sse:reset\ndata: {"reason":"shutdown"}\n\n');
      await flush();
      const state = h.stream.state();
      waits.push(state.kind === "backoff" ? state.until - Date.now() : -1);
      h.stream.stop();
    }
    expect(waits.map(Math.round)).toEqual([
      DEFAULT_RETRY_MS,
      DEFAULT_RETRY_MS + 125,
      DEFAULT_RETRY_MS + 250,
      DEFAULT_RETRY_MS + 500,
    ]);
  });
});

describe("a reconnect that runs out of time during the greeting", () => {
  it("keeps its place: the next connection presents the same cursor and nothing is lost", async () => {
    vi.spyOn(Math, "random").mockReturnValue(1);
    const h = harness();
    const first = await h.open({ resumed: true });
    first.push(frame("message", "one", `${A}:1`));
    await flush();
    first.end();
    await flush();
    await pass(2_000);
    expect(h.sf.connections).toHaveLength(2);

    const second = h.last();
    await pass(DEFAULT_TIMING.helloTimeoutMs - 1);
    expect(h.stream.state().kind).toBe("connecting");
    await pass(1);
    expect(h.ofKind("connect_failed")).toEqual([
      { kind: "connect_failed", reason: { kind: "timeout_hello" } },
    ]);
    // Its greeting and a frame arrive too late, and move nothing.
    second.push(helloFrame({ resumed: true, head: "2" }) + frame("message", "late", `${A}:2`));
    await flush();
    expect(h.stream.cursor()).toEqual({ epoch: A, offset: "1" });

    await pass(1_000);
    expect(presented(h)).toEqual([null, `${A}:1`, `${A}:1`]);
    h.last().push(helloFrame({ resumed: true, head: "2" }) + frame("message", "two", `${A}:2`));
    await flush();
    expect(h.frames.map((f) => f.data)).toEqual(["one", "two"]);
    expect(h.stream.state().kind).toBe("open");
  });
});

describe("a redirected stream", () => {
  it("is refused before it is followed, tried again, and is no lost sign-in", async () => {
    const h = harness();
    h.sf.expect({ redirects: true });
    h.stream.start();
    await flush();
    expect(h.ofKind("connect_failed")).toEqual([
      { kind: "connect_failed", reason: { kind: "network" } },
    ]);
    expect(h.ofKind("auth_lost")).toEqual([]);
    expect(h.stream.state().kind).toBe("backoff");
    await pass(1_000);
    h.last().push(helloFrame());
    await flush();
    expect(h.stream.state().kind).toBe("open");
  });
});
