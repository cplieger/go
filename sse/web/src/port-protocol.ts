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

const TAB_TYPES: ReadonlySet<string> = new Set<TabToWorker["type"]>([
  "attach",
  "visibility",
  "network",
  "ping",
  "detach",
  "heartbeat_ack",
  "observed",
  "reconnect",
  "reset",
  "set_tag",
  "revalidate_done",
  "revalidate_failed",
  "frame_failed",
  "set_scope",
]);

const WORKER_TYPES: ReadonlySet<string> = new Set<WorkerToTab["type"]>([
  "frame",
  "lifecycle",
  "heartbeat",
  "pong",
  "revalidate_run",
  "revalidate_abort",
  "stale",
  "state",
  "scope_set",
  "scope_failed",
  "reset_done",
]);

function typeOf(value: unknown): string | null {
  if (typeof value !== "object" || value === null) {
    return null;
  }
  const type = (value as { type?: unknown }).type;
  return typeof type === "string" ? type : null;
}

/** Narrows a port message to the tab-to-worker vocabulary. */
export function isTabMessage(value: unknown): value is TabToWorker {
  const type = typeOf(value);
  return type !== null && TAB_TYPES.has(type);
}

/** Narrows a port message to the worker-to-tab vocabulary. */
export function isWorkerMessage(value: unknown): value is WorkerToTab {
  const type = typeOf(value);
  return type !== null && WORKER_TYPES.has(type);
}
