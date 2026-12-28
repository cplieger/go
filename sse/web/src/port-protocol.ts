import type { Changed, Removed } from "./digest.js";
import type { LifecycleEvent, RevalidateCause } from "./lifecycle.js";
import type { StreamState } from "./state.js";
import type { Frame, ScopeFailure } from "./stream.js";
import type { Subject } from "./versions.js";
import type { VisibilityInput } from "./visibility.js";
import type { Cursor } from "./wire.js";

/**
 * Why a tab is leaving the host. `unload` and `logout` are the application's, through
 * `TabAttachment.detach`; `respawn` and `fallback` are the tab's own ladder giving up on a worker that
 * stopped answering. Only `logout` stops the profile's stream — the other three leave it running for
 * whatever tabs remain.
 */
export type DetachCause = "unload" | "respawn" | "fallback" | "logout";

/** RevalidateContext without its signal, which cannot cross a port; the tab supplies its own. */
export interface PortRevalidateContext {
  readonly cause: RevalidateCause;
  readonly epoch: string | null;
  readonly generation: number;
  readonly full: boolean;
  /** RevalidateContext's build; absent from an older host. */
  readonly build?: string | null;
  /** The host's digest verdict for this run, when its `revalidate` body performed one. */
  readonly changed?: readonly Changed[];
  readonly removed?: readonly Removed[];
}

/**
 * Every message a tab sends the host. `attach` comes first and identifies the tab: until the host has
 * one, only `ping` is answered and everything else is discarded. Its `hadWorker` says this tab held a
 * worker link before this attach, which is what earns it a full revalidation where a first attach to a
 * live stream is given none — the state it holds was built against a stream it can no longer account
 * for.
 */
export type TabToWorker =
  | {
      readonly type: "attach";
      readonly tabId: string;
      readonly visible: boolean;
      readonly online: boolean;
      readonly hadWorker: boolean;
      readonly tag: string;
      /** The tab's scope; absent from an older tab, which draws everything. */
      readonly scope?: readonly string[] | null;
      /** The tab's pending scope call this attach carries, answered like a `set_scope`. */
      readonly scopeSeq?: number;
    }
  | { readonly type: "visibility"; readonly ev: VisibilityInput }
  | { readonly type: "network"; readonly online: boolean }
  | { readonly type: "ping"; readonly seq: number }
  | { readonly type: "detach"; readonly cause: DetachCause }
  | { readonly type: "heartbeat_ack"; readonly seq: number }
  | {
      readonly type: "observed";
      readonly subject: Subject;
      readonly version: string;
      readonly epoch: string;
    }
  | { readonly type: "reconnect"; readonly resetCursor: boolean }
  /** `TabAttachment.reset`: answered with `reset_done` carrying the same `change`. */
  | { readonly type: "reset"; readonly change: string }
  | { readonly type: "set_tag"; readonly tag: string }
  | { readonly type: "revalidate_done"; readonly runId: number }
  | {
      readonly type: "revalidate_failed";
      readonly runId: number;
      readonly cause: string;
      /** The rejection's numeric `status`, absent when it carried none. */
      readonly status?: number;
    }
  | { readonly type: "frame_failed"; readonly generation: number; readonly cursor: Cursor | null }
  | { readonly type: "set_scope"; readonly seq: number; readonly topics: readonly string[] | null };

/** A StreamState as a host posts it: an older host's `open` record carries no `build`. */
type PortStreamState =
  | Exclude<StreamState, { kind: "open" }>
  | (Omit<Extract<StreamState, { kind: "open" }>, "build"> & { readonly build?: string | null });

/**
 * Every message the host sends a tab. A `heartbeat` must be answered with `heartbeat_ack`, or the
 * host expires the port and stops folding this tab's readings; a `revalidate_run` must be answered
 * with `revalidate_done` or `revalidate_failed` carrying its `runId`, or the run stays pending until
 * the port expires or leaves, or the run's signal aborts (at `revalidateTimeoutMs`, on `stop()` and
 * on a reset).
 * A `state` message precedes the `lifecycle` record of the same transition, so a handler of that
 * record reads the new state.
 */
export type WorkerToTab =
  | { readonly type: "frame"; readonly frame: Frame; readonly generation: number }
  | { readonly type: "lifecycle"; readonly event: LifecycleEvent }
  | { readonly type: "heartbeat"; readonly seq: number }
  | { readonly type: "pong"; readonly seq: number }
  | { readonly type: "revalidate_run"; readonly runId: number; readonly ctx: PortRevalidateContext }
  /** The host gave the run up: its read must not be applied, and is not answered. */
  | { readonly type: "revalidate_abort"; readonly runId: number }
  | { readonly type: "stale" }
  /** `scope` is true from a host that takes `set_scope`; an older host omits it. */
  | { readonly type: "state"; readonly state: PortStreamState; readonly scope?: true }
  /** Answers `set_scope` seq `seq`, and every earlier pending seq the same answer covers. */
  | {
      readonly type: "scope_set";
      readonly seq: number;
      readonly epoch: string;
      readonly offset: string;
    }
  | { readonly type: "scope_failed"; readonly seq: number; readonly cause: ScopeFailure }
  /** Every frame after it comes from a connection the tab's `reset` of `change` started or joined. */
  | { readonly type: "reset_done"; readonly change: string };

type Check = (value: unknown) => boolean;

/** A check for each member of a message or record, so a member added to the type needs one here. */
type Checks<M> = { readonly [K in keyof M]-?: Check };

const text: Check = (v) => typeof v === "string";
const flag: Check = (v) => typeof v === "boolean";
const whole: Check = (v) => Number.isSafeInteger(v);
const amount: Check = (v) => Number.isFinite(v);
const orNull =
  (check: Check): Check =>
  (v) =>
    v === null || check(v);
const optional =
  (check: Check): Check =>
  (v) =>
    v === undefined || check(v);
const listOf =
  (check: Check): Check =>
  (v) =>
    Array.isArray(v) && v.every(check);
const oneOf =
  <T extends string>(names: Readonly<Record<T, true>>): Check =>
  (v) =>
    typeof v === "string" && Object.hasOwn(names, v);

/** Members this side does not know pass: the other side may be a newer build. */
function record<M>(checks: Checks<M>): Check {
  const entries = Object.entries<Check>(checks);
  return (v) => {
    if (typeof v !== "object" || v === null) {
      return false;
    }
    const members = v as Readonly<Record<string, unknown>>;
    return entries.every(([name, check]) => check(members[name]));
  };
}

/** Picks the checks by the member `by`; a name without checks is refused. */
function variant(by: string, checks: Readonly<Record<string, Check>>): Check {
  return (v) => {
    if (typeof v !== "object" || v === null) {
      return false;
    }
    const name = (v as Readonly<Record<string, unknown>>)[by];
    return typeof name === "string" && Object.hasOwn(checks, name) && checks[name]?.(v) === true;
  };
}

type Variants<U, By extends keyof U> = Readonly<Record<U[By] & string, Check>>;
type Members<U, By extends PropertyKey, T> = Omit<Extract<U, Readonly<Record<By, T>>>, By>;

const cursor = record<Cursor>({ epoch: text, offset: text });
const subject: Checks<Subject> = { kind: text, ref: text };
const scope = orNull(listOf(text));

const runContext = record<PortRevalidateContext>({
  cause: oneOf<RevalidateCause>({ visible: true, pageshow: true, online: true, hello: true }),
  epoch: orNull(text),
  generation: whole,
  full: flag,
  build: optional(orNull(text)),
  changed: optional(listOf(record<Changed>({ ...subject, version: text }))),
  removed: optional(
    listOf(
      record<Removed>({
        ...subject,
        reason: oneOf<Removed["reason"]>({ gone: true, forbidden: true }),
      }),
    ),
  ),
});

type StateMembers<K> = Members<PortStreamState, "kind", K>;
const attempt = { generation: whole, attempt: whole };
const streamState = variant("kind", {
  stopped: record<StateMembers<"stopped">>({ generation: whole }),
  connecting: record<StateMembers<"connecting">>({ ...attempt, visible: flag, online: flag }),
  open: record<StateMembers<"open">>({
    ...attempt,
    keepaliveMs: amount,
    build: optional(orNull(text)),
    visible: flag,
    online: flag,
  }),
  backoff: record<StateMembers<"backoff">>({
    ...attempt,
    until: amount,
    visible: flag,
    online: flag,
  }),
  offline: record<StateMembers<"offline">>({ ...attempt, visible: flag }),
  hidden_closed: record<StateMembers<"hidden_closed">>({ ...attempt, online: flag }),
} satisfies Variants<PortStreamState, "kind">);

type RecordMembers<K> = Members<LifecycleEvent, "kind", K>;
const stateRecord = record<RecordMembers<"state">>({ from: text, to: text, generation: whole });
const authLostRecord = record<RecordMembers<"auth_lost">>({ route: text, status: whole });

/**
 * The two kinds a page acts on are checked whole. The tab hands every other on unread, a kind of a
 * newer host included.
 */
const lifecycleRecord: Check = (v) => {
  if (!record<Pick<LifecycleEvent, "kind">>({ kind: text })(v)) {
    return false;
  }
  switch ((v as { readonly kind: string }).kind) {
    case "state":
      return stateRecord(v);
    case "auth_lost":
      return authLostRecord(v);
    default:
      return true;
  }
};

type TabMembers<T> = Members<TabToWorker, "type", T>;
const tabMessage = variant("type", {
  attach: record<TabMembers<"attach">>({
    tabId: text,
    visible: flag,
    online: flag,
    hadWorker: flag,
    tag: text,
    scope: optional(scope),
    scopeSeq: optional(whole),
  }),
  visibility: record<TabMembers<"visibility">>({
    ev: oneOf<VisibilityInput>({ visible: true, hidden: true, pagehide: true, pageshow: true }),
  }),
  network: record<TabMembers<"network">>({ online: flag }),
  ping: record<TabMembers<"ping">>({ seq: whole }),
  // A cause of a newer tab still ends its port.
  detach: record<TabMembers<"detach">>({ cause: text }),
  heartbeat_ack: record<TabMembers<"heartbeat_ack">>({ seq: whole }),
  observed: record<TabMembers<"observed">>({
    subject: record<Subject>(subject),
    version: text,
    epoch: text,
  }),
  reconnect: record<TabMembers<"reconnect">>({ resetCursor: flag }),
  reset: record<TabMembers<"reset">>({ change: text }),
  set_tag: record<TabMembers<"set_tag">>({ tag: text }),
  revalidate_done: record<TabMembers<"revalidate_done">>({ runId: whole }),
  revalidate_failed: record<TabMembers<"revalidate_failed">>({
    runId: whole,
    cause: text,
    // Whatever number the app's error held: refusing it would leave the run waiting for its answer.
    status: optional((v) => typeof v === "number"),
  }),
  frame_failed: record<TabMembers<"frame_failed">>({ generation: whole, cursor: orNull(cursor) }),
  set_scope: record<TabMembers<"set_scope">>({ seq: whole, topics: scope }),
} satisfies Variants<TabToWorker, "type">);

type WorkerMembers<T> = Members<WorkerToTab, "type", T>;
const workerMessage = variant("type", {
  frame: record<WorkerMembers<"frame">>({
    frame: record<Frame>({ type: text, data: text, id: orNull(cursor) }),
    generation: whole,
  }),
  lifecycle: record<WorkerMembers<"lifecycle">>({ event: lifecycleRecord }),
  heartbeat: record<WorkerMembers<"heartbeat">>({ seq: whole }),
  pong: record<WorkerMembers<"pong">>({ seq: whole }),
  revalidate_run: record<WorkerMembers<"revalidate_run">>({ runId: whole, ctx: runContext }),
  revalidate_abort: record<WorkerMembers<"revalidate_abort">>({ runId: whole }),
  stale: () => true,
  state: record<WorkerMembers<"state">>({ state: streamState, scope: optional((v) => v === true) }),
  scope_set: record<WorkerMembers<"scope_set">>({ seq: whole, epoch: text, offset: text }),
  scope_failed: record<WorkerMembers<"scope_failed">>({
    seq: whole,
    cause: oneOf<ScopeFailure>({ stopped: true, superseded: true, link: true }),
  }),
  reset_done: record<WorkerMembers<"reset_done">>({ change: text }),
} satisfies Variants<WorkerToTab, "type">);

/**
 * Narrows a port message to the tab-to-worker vocabulary, every member checked. An optional member
 * an older tab leaves out passes, and so does one this build does not know.
 */
export function isTabMessage(value: unknown): value is TabToWorker {
  return tabMessage(value);
}

/** Narrows a port message to the worker-to-tab vocabulary, as `isTabMessage` does for the other way. */
export function isWorkerMessage(value: unknown): value is WorkerToTab {
  return workerMessage(value);
}
