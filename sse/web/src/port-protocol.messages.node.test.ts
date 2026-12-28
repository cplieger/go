import { describe, expect, it } from "vitest";
import {
  type TabToWorker,
  type WorkerToTab,
  isTabMessage,
  isWorkerMessage,
} from "./port-protocol.js";

type Bag = Readonly<Record<string, unknown>>;

const cursor = { epoch: "aaaaaaaaaaaaaaaa", offset: "7" };
const subject = { kind: "chat", ref: "c1" };

/** One full message of each type, every optional member given. */
const FROM_TAB: { readonly [T in TabToWorker["type"]]: Extract<TabToWorker, { type: T }> } = {
  attach: {
    type: "attach",
    tabId: "t1",
    visible: true,
    online: true,
    hadWorker: false,
    tag: "",
    scope: ["a"],
    scopeSeq: 1,
  },
  visibility: { type: "visibility", ev: "pagehide" },
  network: { type: "network", online: false },
  ping: { type: "ping", seq: 1 },
  detach: { type: "detach", cause: "logout" },
  heartbeat_ack: { type: "heartbeat_ack", seq: 2 },
  observed: { type: "observed", subject, version: "41", epoch: cursor.epoch },
  reconnect: { type: "reconnect", resetCursor: true },
  reset: { type: "reset", change: "g2" },
  set_tag: { type: "set_tag", tag: "x" },
  revalidate_done: { type: "revalidate_done", runId: 3 },
  revalidate_failed: { type: "revalidate_failed", runId: 3, cause: "no", status: 401 },
  frame_failed: { type: "frame_failed", generation: 1, cursor },
  set_scope: { type: "set_scope", seq: 4, topics: ["a", "b"] },
};

const run: Extract<WorkerToTab, { type: "revalidate_run" }> = {
  type: "revalidate_run",
  runId: 5,
  ctx: {
    cause: "hello",
    epoch: cursor.epoch,
    generation: 1,
    full: true,
    build: "b1",
    changed: [{ ...subject, version: "42" }],
    removed: [{ ...subject, reason: "gone" }],
  },
};
const open: Extract<WorkerToTab, { type: "state" }> = {
  type: "state",
  state: {
    kind: "open",
    generation: 1,
    attempt: 0,
    keepaliveMs: 15_000,
    build: "b1",
    visible: true,
    online: true,
  },
  scope: true,
};

const FROM_WORKER: { readonly [T in WorkerToTab["type"]]: Extract<WorkerToTab, { type: T }> } = {
  frame: { type: "frame", frame: { type: "changed", data: "{}", id: cursor }, generation: 1 },
  lifecycle: { type: "lifecycle", event: { kind: "port_repaired" } },
  heartbeat: { type: "heartbeat", seq: 1 },
  pong: { type: "pong", seq: 1 },
  revalidate_run: run,
  revalidate_abort: { type: "revalidate_abort", runId: 5 },
  stale: { type: "stale" },
  state: open,
  scope_set: { type: "scope_set", seq: 1, epoch: cursor.epoch, offset: "7" },
  scope_failed: { type: "scope_failed", seq: 1, cause: "link" },
  reset_done: { type: "reset_done", change: "g2" },
};

const STATES: readonly Bag[] = [
  { kind: "stopped", generation: 1 },
  { kind: "connecting", generation: 1, attempt: 0, visible: true, online: true },
  { ...open.state },
  { kind: "backoff", generation: 1, attempt: 2, until: 1_700.5, visible: true, online: true },
  { kind: "offline", generation: 1, attempt: 2, visible: true },
  { kind: "hidden_closed", generation: 1, attempt: 0, online: true },
];

/** Members a side may leave out, by the path to them. */
const OPTIONAL = new Set([
  "attach.scope",
  "attach.scopeSeq",
  "revalidate_failed.status",
  "revalidate_run.ctx.build",
  "revalidate_run.ctx.changed",
  "revalidate_run.ctx.removed",
  "state.scope",
  "state.state.build",
]);

/** Every copy of `message` with one member, at any depth, replaced or left out. */
function* broken(message: Bag, path: string): Generator<readonly [string, unknown]> {
  for (const [name, value] of Object.entries(message)) {
    const at = `${path}.${name}`;
    if (name === "type" && !path.includes(".")) {
      continue;
    }
    // No member takes an object of another form, nor a symbol of the wrong kind of thing.
    yield [`${at} replaced`, { ...message, [name]: { other: 1 } }];
    if (!OPTIONAL.has(at)) {
      const rest = Object.fromEntries(Object.entries(message).filter(([n]) => n !== name));
      yield [`${at} left out`, rest];
    }
    if (Array.isArray(value)) {
      for (const [what, item] of brokenItems(value[0], at)) {
        yield [what, { ...message, [name]: [value[0], item] }];
      }
    } else if (typeof value === "object" && value !== null) {
      for (const [what, inner] of broken(value as Bag, at)) {
        yield [what, { ...message, [name]: inner }];
      }
    }
  }
}

function* brokenItems(item: unknown, at: string): Generator<readonly [string, unknown]> {
  yield [`${at}[1] replaced`, { other: 1 }];
  if (typeof item === "object" && item !== null) {
    yield* broken(item as Bag, `${at}[1]`);
  }
}

const both = [
  ["isTabMessage", isTabMessage, FROM_TAB, FROM_WORKER],
  ["isWorkerMessage", isWorkerMessage, FROM_WORKER, FROM_TAB],
] as const;

describe.each(both)("%s", (_, guard, mine, others) => {
  it.each(Object.keys(mine))("takes a whole %s", (type) => {
    expect(guard(mine[type as keyof typeof mine])).toBe(true);
  });

  it.each(Object.keys(mine))("refuses a %s with any member broken or missing", (type) => {
    const message = mine[type as keyof typeof mine] as unknown as Bag;
    // `null` stands for "none" in some members, so it is not tried here.
    const passed = [...broken(message, type)].filter(([, m]) => guard(m)).map(([what]) => what);
    expect(passed).toEqual([]);
  });

  it.each(Object.keys(others).filter((type) => !Object.hasOwn(mine, type)))(
    "refuses the other side's %s",
    (type) => {
      expect(guard(others[type as keyof typeof others])).toBe(false);
    },
  );

  it.each([
    ["nothing", null],
    ["text", "ping"],
    ["a list", [{ type: "ping", seq: 1 }]],
    ["no type", { seq: 1 }],
    ["a type that is no text", { type: 1, seq: 1 }],
    ["an inherited name", { type: "constructor" }],
  ])("refuses %s", (_what, value) => {
    expect(guard(value)).toBe(false);
  });
});

describe("what an older or newer side sends", () => {
  it("an older tab's attach has no scope and passes", () => {
    expect(
      isTabMessage({
        type: "attach",
        tabId: "t1",
        visible: true,
        online: true,
        hadWorker: true,
        tag: "",
      }),
    ).toBe(true);
  });

  it("an older host's state has no build and no scope and passes, and its run no build", () => {
    const state = Object.fromEntries(Object.entries(open.state).filter(([n]) => n !== "build"));
    expect(isWorkerMessage({ type: "state", state })).toBe(true);
    const ctx = { cause: "visible", epoch: null, generation: 1, full: false };
    expect(isWorkerMessage({ type: "revalidate_run", runId: 1, ctx })).toBe(true);
  });

  it("a member this build does not know passes", () => {
    expect(isTabMessage({ ...FROM_TAB.ping, later: { a: 1 } })).toBe(true);
    expect(isWorkerMessage({ ...FROM_WORKER.frame, later: [1] })).toBe(true);
  });

  it("a newer tab's detach cause still ends its port, and a newer host's record is handed on", () => {
    expect(isTabMessage({ type: "detach", cause: "sleep" })).toBe(true);
    expect(isWorkerMessage({ type: "lifecycle", event: { kind: "later" } })).toBe(true);
  });

  it.each([
    ["state", { kind: "state", from: "open", to: "backoff", generation: 1 }],
    ["auth_lost", { kind: "auth_lost", route: "stream", status: 401 }],
  ])("a %s record, which a page acts on, passes only whole", (_kind, event) => {
    expect(isWorkerMessage({ type: "lifecycle", event })).toBe(true);
    for (const name of Object.keys(event)) {
      const rest = Object.fromEntries(Object.entries(event).filter(([n]) => n !== name));
      const other = { ...event, [name]: { other: 1 } };
      expect([
        name,
        isWorkerMessage({ type: "lifecycle", event: rest }),
        isWorkerMessage({ type: "lifecycle", event: other }),
      ]).toEqual([name, false, false]);
    }
  });

  it("a failed run is answered whatever number its error held as its status", () => {
    const failed = { type: "revalidate_failed", runId: 1, cause: "no", status: Number.NaN };
    expect(isTabMessage(failed)).toBe(true);
  });

  it("the members that may be none take null", () => {
    expect(isTabMessage({ ...FROM_TAB.attach, scope: null })).toBe(true);
    expect(isTabMessage({ ...FROM_TAB.set_scope, topics: null })).toBe(true);
    expect(isTabMessage({ ...FROM_TAB.frame_failed, cursor: null })).toBe(true);
    const frame = { type: "changed", data: "{}", id: null };
    expect(isWorkerMessage({ type: "frame", frame, generation: 1 })).toBe(true);
    expect(isWorkerMessage({ ...FROM_WORKER.frame, generation: null })).toBe(false);
    expect(isTabMessage({ ...FROM_TAB.network, online: null })).toBe(false);
  });

  it("a count is a whole number and a time is a finite one", () => {
    expect(isTabMessage({ type: "heartbeat_ack", seq: 1.5 })).toBe(false);
    expect(isTabMessage({ type: "ping", seq: Number.NaN })).toBe(false);
    const until = { ...STATES[3], until: Number.POSITIVE_INFINITY };
    expect(isWorkerMessage({ type: "state", state: until })).toBe(false);
  });

  it.each(STATES.map((s) => [s["kind"], s] as const))("a whole %s state passes", (_kind, state) => {
    expect(isWorkerMessage({ type: "state", state })).toBe(true);
    for (const name of Object.keys(state).filter((n) => n !== "build")) {
      const rest = Object.fromEntries(Object.entries(state).filter(([n]) => n !== name));
      expect([name, isWorkerMessage({ type: "state", state: rest })]).toEqual([name, false]);
    }
  });
});
