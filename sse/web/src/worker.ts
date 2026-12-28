import type { Changed, Removed } from "./digest.js";
import { createProfileOnlineSource, createProfileVisibilitySource } from "./fold.js";
import type { LifecycleEvent } from "./lifecycle.js";
import { createOnlineManager } from "./online.js";
import {
  type PortRevalidateContext,
  type TabToWorker,
  type WorkerToTab,
  isTabMessage,
} from "./port-protocol.js";
import type { StreamStateKind } from "./state.js";
import {
  type Frame,
  type RevalidateContext,
  type Stream,
  type StreamOptions,
  coversScope,
  createStream,
  normalizeScope,
  streamInternals,
} from "./stream.js";
import { DEFAULT_TIMING, MAX_SCOPE_TOPICS, resolveTiming } from "./timing.js";
import { createVisibilityManager } from "./visibility.js";

/** The changed and removed sets of one host-side digest, fanned to the tabs with the run. */
export interface DigestVerdict {
  readonly changed: readonly Changed[];
  readonly removed: readonly Removed[];
}

/** The attached tabs a profile revalidation may be routed to. */
export interface TabSet {
  /**
   * Fans the run to every acknowledging tab; settles when each answered, expired or left.
   * With `verdict`, each tab's context carries `changed` and `removed`, so one digest serves them all.
   * A failed run rejects with a tab's cause and its `status`, a 401 first, so a revalidate that
   * rethrows it reaches `auth_lost` route `digest`.
   */
  run(ctx: RevalidateContext, verdict?: DigestVerdict): Promise<void>;
  size(): number;
}

/**
 * The host's options: a stream's, minus the three it supplies itself — the visibility and network
 * readings, which it folds from its tabs, and `onFrame`, which it spends fanning frames to the ports.
 * `revalidate` is widened to receive the attached TabSet beside the context, so the application, not
 * this package, decides whether the reconciliation body runs in the worker or in the tabs. Everything
 * else is a stream's, `versions` included: the profile has one map, and it lives here.
 */
export interface WorkerHostOptions extends Omit<
  StreamOptions,
  "visibility" | "online" | "onFrame" | "onLifecycle" | "revalidate" | "initialScope"
> {
  /** The application decides whether the body runs here or in the tabs it names. */
  readonly revalidate: (ctx: RevalidateContext, tabs: TabSet) => Promise<void>;
  readonly onLifecycle?: (ev: LifecycleEvent) => void;
  /** Seed for the profile's network reading; defaults to the worker's navigator.onLine. */
  readonly onlineSeed?: boolean;
  readonly heartbeatMs?: number;
  /**
   * Whether a port whose scope is `scope` draws `frame`; absent delivers every frame, and a port
   * whose scope is everything is never asked. Frames carry no topic, so this reads the app's data,
   * and it must pass a frame the app published as a broadcast. A throw delivers the frame.
   */
  readonly deliver?: (frame: Frame, scope: ReadonlySet<string>) => boolean;
  /**
   * Folded over every frame the stream delivers, in order, into the host's retained frame, which
   * a tab that attaches, or answers again after its port expired, receives before any later frame
   * (the change feed passes `retainListening`).
   * The retained frame is cleared when the connection ends; a throw drops it, is reported with
   * `reportError`, and reconnects the stream.
   */
  readonly retain?: (retained: Frame | null, frame: Frame) => Frame | null;
}

/** The host's stream: the host owns its scope, the union of its tabs' scopes, so no setScope. */
export type HostStream = Omit<Stream, "setScope">;

/**
 * The profile's stream owner: one stream, one cursor and one version map behind however many tabs.
 * The stream starts when the first tab attaches or a tab resets it, and it is stopped by `close()`,
 * by a `logout` detach or by a 401 (createStream's `auth_lost`, which every tab receives), not by
 * the last port going away, since the browser keeps a SharedWorker alive for its owner documents
 * and a tab that navigates is expected back.
 */
export interface WorkerHost {
  /** Called from the SharedWorker's onconnect with each new port. */
  attach(port: MessagePort): void;
  stream(): HostStream;
  /** Stops the stream and closes every port. */
  close(): void;
}

interface Heard {
  readonly state: StreamStateKind;
  readonly authLost: LifecycleEvent | null;
}

interface PortEntry {
  readonly port: MessagePort;
  tabId: string | null;
  visible: boolean;
  online: boolean;
  lastAckAt: number;
  unacked: number;
  expired: boolean;
  /** What the tab knew of the stream when its port expired. */
  heard: Heard;
  /** The tab's scope; null, the default, is everything. */
  scope: readonly string[] | null;
  /** The set `deliver` checks, rebuilt with the scope. */
  scopeSet: ReadonlySet<string> | null;
  /** The tab's scope calls awaiting coverage, oldest first. */
  pendingScopes: { readonly seq: number; readonly scope: readonly string[] | null }[];
  /** A full run this port is owed once the stream's assured scope covers it. */
  owedRun: boolean;
  /**
   * Which of the host's misses is this port's latest: a frame its tab threw on, or a run of its own
   * that failed. Zero once a full run has read past it.
   */
  missed: number;
}

interface Quorum {
  readonly pending: Set<PortEntry>;
  /** For a full run, the latest miss when it was posted, which it reads past; else -1. */
  readonly readsPast: number;
  readonly failures: { readonly cause: string; readonly status: number | null }[];
  readonly resolve: () => void;
  readonly reject: (error: Error) => void;
}

const EXPIRY_BEATS = 3;

function cloneSafe(event: LifecycleEvent): LifecycleEvent {
  if (event.kind === "frame_rejected") {
    return {
      ...event,
      error: event.error instanceof Error ? event.error.message : String(event.error),
    };
  }
  return event;
}

function defaultOnline(): boolean {
  const onLine = (globalThis as { readonly navigator?: { readonly onLine?: boolean } }).navigator
    ?.onLine;
  return onLine !== false;
}

/** Creates the profile's stream owner: one stream, one cursor, one version map, many tabs. */
export function createWorkerHost(opts: WorkerHostOptions): WorkerHost {
  const cfg = resolveTiming(opts.timing);
  const heartbeatMs = opts.heartbeatMs ?? DEFAULT_TIMING.heartbeatMs;
  const headers: Record<string, string> = { ...opts.headers };
  const visibility = createProfileVisibilitySource();
  const online = createProfileOnlineSource(opts.onlineSeed ?? defaultOnline());
  const entries = new Map<MessagePort, PortEntry>();
  const byTab = new Map<string, PortEntry>();
  const quorums = new Map<number, Quorum>();
  let runSeq = 0;
  let missSeq = 0;
  let heartbeatSeq = 0;
  let heartbeat: ReturnType<typeof setInterval> | null = null;
  let tag: string | null = null;
  let lastFrameFailed = -1;
  let lastDeliverFailed = -1;
  let union: readonly string[] | null = null;
  let retained: Frame | null = null;
  /** The account change whose reset's connection has not opened yet. */
  let pendingChange: string | null = null;
  /** The record of the 401 that stopped the stream, until the stream starts again. */
  let authLost: LifecycleEvent | null = null;

  const now = (): number => Date.now();

  function active(): PortEntry[] {
    const out: PortEntry[] = [];
    for (const entry of entries.values()) {
      if (entry.tabId !== null && !entry.expired) {
        out.push(entry);
      }
    }
    return out;
  }

  function post(entry: PortEntry, message: WorkerToTab): void {
    entry.port.postMessage(message);
  }

  function broadcast(message: WorkerToTab): void {
    for (const entry of active()) {
      post(entry, message);
    }
  }

  /** Every record, the host's own included, reaches the application and every attached tab. */
  function emit(event: LifecycleEvent): void {
    opts.onLifecycle?.(event);
    broadcast({ type: "lifecycle", event: cloneSafe(event) });
  }

  function portContext(ctx: RevalidateContext, verdict?: DigestVerdict): PortRevalidateContext {
    const base = {
      cause: ctx.cause,
      epoch: ctx.epoch,
      generation: ctx.generation,
      full: ctx.full,
      build: ctx.build,
    };
    return verdict === undefined
      ? base
      : { ...base, changed: [...verdict.changed], removed: [...verdict.removed] };
  }

  const tabSet = (among: () => PortEntry[]): TabSet => ({
    run(ctx, verdict) {
      if (ctx.signal.aborted) {
        return Promise.reject(new Error("revalidate run aborted"));
      }
      // A port the stream does not yet cover sits the run out and is owed its own, released at
      // coverage, so it never reads state the server is still filtering from it.
      const members: PortEntry[] = [];
      for (const entry of among()) {
        if (covered(entry)) {
          members.push(entry);
        } else if (entry.missed === 0) {
          entry.owedRun = true;
        }
      }
      if (members.length === 0) {
        return Promise.resolve();
      }
      const runId = ++runSeq;
      return new Promise<void>((resolve, reject) => {
        const quorum: Quorum = {
          pending: new Set(members),
          readsPast: ctx.full ? missSeq : -1,
          failures: [],
          resolve,
          reject,
        };
        quorums.set(runId, quorum);
        ctx.signal.addEventListener(
          "abort",
          () => {
            if (quorums.delete(runId)) {
              for (const entry of quorum.pending) {
                post(entry, { type: "revalidate_abort", runId });
                miss(entry);
              }
              reject(new Error("revalidate run aborted"));
            }
          },
          { once: true },
        );
        const message: WorkerToTab = {
          type: "revalidate_run",
          runId,
          ctx: portContext(ctx, verdict),
        };
        for (const member of members) {
          post(member, message);
        }
      });
    },
    size: () => among().length,
  });
  const tabs = tabSet(active);

  /**
   * Runs the application's body, for every tab or, on a recovery, for the tabs that missed
   * something: the profile has one version map, and another tab may have recorded the version one
   * of them missed, so only a full run may settle it.
   */
  async function revalidate(ctx: RevalidateContext): Promise<void> {
    if (!ctx.full) {
      return opts.revalidate(ctx, tabs);
    }
    const missed = new Map(owing().map((entry) => [entry, entry.missed]));
    if (controls.recovering()) {
      await opts.revalidate(
        ctx,
        tabSet(() => active().filter((e) => missed.has(e))),
      );
    } else {
      await opts.revalidate(ctx, tabs);
    }
    if (ctx.signal.aborted) {
      return;
    }
    for (const [entry, miss] of missed) {
      if (entry.missed === miss) {
        entry.missed = 0;
      }
    }
  }

  /** The ports that missed something and may read now. */
  function owing(): PortEntry[] {
    return active().filter((entry) => entry.missed > 0 && covered(entry));
  }

  /**
   * Owes the port a full run through the stream, which holds its frames until the run settles: its
   * tab threw on a frame or did not finish a run, and the profile's version map may be past it.
   */
  function miss(entry: PortEntry): void {
    if (entry.expired) {
      return;
    }
    entry.missed = ++missSeq;
    recoverCovered(entry);
  }

  /** An uncovered port waits for the scope change that covers it. */
  function recoverCovered(entry: PortEntry): void {
    if (entry.missed > 0 && covered(entry)) {
      controls.recover();
    }
  }

  function settleQuorum(runId: number, quorum: Quorum): void {
    if (quorum.pending.size > 0) {
      return;
    }
    quorums.delete(runId);
    const failure = quorum.failures.find((f) => f.status === 401) ?? quorum.failures[0];
    if (failure === undefined) {
      quorum.resolve();
    } else if (failure.status === null) {
      quorum.reject(new Error(failure.cause));
    } else {
      quorum.reject(Object.assign(new Error(failure.cause), { status: failure.status }));
    }
  }

  function leaveQuorums(entry: PortEntry): void {
    for (const [runId, quorum] of quorums) {
      if (quorum.pending.delete(entry)) {
        post(entry, { type: "revalidate_abort", runId });
        settleQuorum(runId, quorum);
      }
    }
  }

  const stream = createStream({
    ...opts,
    headers,
    visibility: createVisibilityManager(visibility),
    online: createOnlineManager(online),
    onFrame(frame) {
      const message: WorkerToTab = { type: "frame", frame, generation: stream.state().generation };
      for (const entry of active()) {
        if (!draws(entry, frame)) {
          continue;
        }
        if (entry.unacked >= cfg.heldMaxFrames) {
          expire(entry);
          continue;
        }
        post(entry, message);
        entry.unacked++;
      }
      retainFrame(frame);
    },
    onLifecycle(event) {
      if (event.kind === "state") {
        if (event.to === "open" || event.to === "stopped") {
          pendingChange = null;
        }
        if (event.from === "open") {
          retained = null;
        }
        if (event.from === "stopped") {
          authLost = null;
        }
        broadcast({ type: "state", state: stream.state(), scope: true });
        if (event.to === "stopped") {
          failPendingScopes("stopped");
        }
      } else if (event.kind === "auth_lost") {
        authLost = event;
      }
      emit(event);
    },
    revalidate,
  });
  const controls = streamInternals(stream);
  controls.onScope(() => {
    for (const entry of entries.values()) {
      settlePort(entry);
      recoverCovered(entry);
    }
  });
  controls.recoverWhile(() => owing().length > 0);

  function retainFrame(frame: Frame): void {
    if (opts.retain === undefined) {
      return;
    }
    try {
      retained = opts.retain(retained, frame);
    } catch (e: unknown) {
      reportError(e);
      // Leaving open clears the retained frame.
      stream.reconnect();
    }
  }

  /** Whether the port's scope draws the frame; a throwing predicate fails open, recorded once. */
  function draws(entry: PortEntry, frame: Frame): boolean {
    if (entry.scopeSet === null || opts.deliver === undefined) {
      return true;
    }
    try {
      return opts.deliver(frame, entry.scopeSet);
    } catch (e: unknown) {
      const generation = stream.state().generation;
      if (lastDeliverFailed !== generation) {
        lastDeliverFailed = generation;
        emit({
          kind: "deliver_failed",
          type: frame.type,
          error: e instanceof Error ? e.message : String(e),
        });
      }
      return true;
    }
  }

  /** Whether a run may read this port's state now: always without a scope endpoint, else only once the stream is assured of its scope. */
  function covered(entry: PortEntry): boolean {
    return opts.scopeUrl === undefined || coversScope(controls.assured(), entry.scope);
  }

  /** The union of the attached tabs' scopes, expired ones included; past the bound, everything. */
  function computeUnion(): readonly string[] | null {
    const topics = new Set<string>();
    for (const entry of entries.values()) {
      if (entry.tabId === null) {
        continue;
      }
      if (entry.scope === null) {
        return null;
      }
      for (const topic of entry.scope) {
        topics.add(topic);
      }
    }
    return topics.size > MAX_SCOPE_TOPICS ? null : [...topics].sort();
  }

  function updateUnion(): void {
    const next = computeUnion();
    if (next === union || (next !== null && next.join("\n") === union?.join("\n"))) {
      return;
    }
    union = next;
    // The host owns the stream's scope; a superseded call is expected and needs no handling.
    stream.setScope(next).catch(() => undefined);
  }

  /** Answers the port's pending scope calls the stream now covers, and releases its owed run. */
  function settlePort(entry: PortEntry): void {
    if (entry.owedRun) {
      entry.owedRun = false;
      perPortFull(entry);
    }
    // Only an open connection delivers from an offset, so a call waits for the next hello while
    // the stream is between connections, and for the cursor when it is null.
    if (stream.state().kind !== "open") {
      return;
    }
    const at = entry.pendingScopes.length > 0 ? controls.coveredSince(entry.scope) : null;
    if (at === null) {
      return;
    }
    const settled = entry.pendingScopes;
    entry.pendingScopes = [];
    const latest = settled[settled.length - 1];
    for (const call of settled) {
      if (call === latest || coversScope(controls.assured(), call.scope)) {
        post(entry, { type: "scope_set", seq: call.seq, epoch: at.epoch, offset: at.offset });
      } else {
        post(entry, { type: "scope_failed", seq: call.seq, cause: "superseded" });
      }
    }
  }

  /** Sets a port's scope from its tab, recomputes the union and answers what is already covered. */
  function setPortScope(
    entry: PortEntry,
    raw: readonly string[] | null,
    seq: number | undefined,
  ): void {
    let scope: readonly string[] | null;
    try {
      scope = normalizeScope(raw);
    } catch {
      // A tab whose grammar differs from this host's draws everything, which is always correct.
      scope = null;
    }
    entry.scope = scope;
    entry.scopeSet = scope === null ? null : new Set(scope);
    if (seq !== undefined) {
      entry.pendingScopes.push({ seq, scope });
    }
    updateUnion();
    settlePort(entry);
  }

  /** At stop: fails every pending scope call. */
  function failPendingScopes(cause: "stopped"): void {
    for (const entry of entries.values()) {
      for (const call of entry.pendingScopes) {
        post(entry, { type: "scope_failed", seq: call.seq, cause });
      }
      entry.pendingScopes = [];
    }
  }

  function expire(entry: PortEntry): void {
    if (entry.expired || entry.tabId === null) {
      return;
    }
    entry.expired = true;
    entry.heard = { state: stream.state().kind, authLost };
    // Its repair reads in full.
    entry.owedRun = false;
    entry.missed = 0;
    visibility.detach(entry.tabId);
    online.detach(entry.tabId);
    leaveQuorums(entry);
    emit({ kind: "port_expired", sinceLastAckMs: now() - entry.lastAckAt });
  }

  function repair(entry: PortEntry): void {
    if (entry.tabId === null) {
      return;
    }
    // Still expired while its readings are folded, so a change they cause reaches it once, below.
    visibility.attach(entry.tabId, entry.visible);
    online.attach(entry.tabId, entry.online);
    entry.expired = false;
    entry.unacked = 0;
    post(entry, { type: "stale" });
    postPresent(entry);
    postMissed(entry);
    perPortFull(entry);
    emit({ kind: "port_repaired" });
  }

  /**
   * Posts a port what holds now: the host is one thread and the stream fans only to live ports, so
   * the retained frame reaches the tab before any later one.
   */
  function postPresent(entry: PortEntry): void {
    const state = stream.state();
    if (retained !== null && draws(entry, retained)) {
      post(entry, { type: "frame", frame: retained, generation: state.generation });
      entry.unacked++;
    }
    post(entry, { type: "state", state, scope: true });
  }

  /** The records a page acts on that passed the port while it was expired. */
  function postMissed(entry: PortEntry): void {
    const { kind, generation } = stream.state();
    const { heard } = entry;
    if (kind !== heard.state) {
      const event: LifecycleEvent = { kind: "state", from: heard.state, to: kind, generation };
      post(entry, { type: "lifecycle", event });
    }
    if (authLost !== null && authLost !== heard.authLost) {
      post(entry, { type: "lifecycle", event: authLost });
    }
  }

  /**
   * Posts the port a full run of its own, a quorum of one, once the stream covers its scope; until
   * then the run is owed. A failure is a miss: a non-full run on the shared map could certify a
   * version this port never read.
   */
  function perPortFull(entry: PortEntry): void {
    // A stopped stream holds the run until the next start covers the port.
    if (stream.state().kind === "stopped" || !covered(entry)) {
      entry.owedRun = true;
      return;
    }
    const runId = ++runSeq;
    entry.missed = 0;
    quorums.set(runId, {
      pending: new Set([entry]),
      readsPast: missSeq,
      failures: [],
      resolve: () => undefined,
      reject: () => undefined,
    });
    const state = stream.state();
    post(entry, {
      type: "revalidate_run",
      runId,
      ctx: {
        cause: "hello",
        epoch: opts.versions.epoch(),
        generation: state.generation,
        full: true,
        build: state.kind === "open" ? state.build : null,
      },
    });
  }

  // A replaced member keeps its fold entry: the new port takes it over without a hidden flip.
  function remove(entry: PortEntry, cause: string, replaced = false): void {
    entries.delete(entry.port);
    if (entry.tabId !== null) {
      if (byTab.get(entry.tabId) === entry) {
        byTab.delete(entry.tabId);
      }
      if (!replaced) {
        visibility.detach(entry.tabId);
        online.detach(entry.tabId);
      }
      leaveQuorums(entry);
    }
    entry.port.onmessage = null;
    entry.port.close();
    updateUnion();
    emit({ kind: "tab_detached", cause });
    if (entries.size === 0) {
      stopHeartbeat();
    }
  }

  // The empty tag means "none", so it never displaces one a tab already presented.
  function adoptTag(next: string): void {
    if (next === "" || next === tag) {
      return;
    }
    tag = next;
    headers["SSE-Client"] = next;
    stream.reconnect();
  }

  function onAttach(entry: PortEntry, message: Extract<TabToWorker, { type: "attach" }>): void {
    const previous = byTab.get(message.tabId);
    const replaced = previous !== undefined && previous !== entry;
    if (replaced) {
      remove(previous, "replaced", true);
    }
    adoptTag(message.tag);
    entry.tabId = message.tabId;
    entry.visible = message.visible;
    entry.online = message.online;
    entry.lastAckAt = now();
    entry.unacked = 0;
    entry.expired = false;
    byTab.set(message.tabId, entry);
    // The union holds this tab's scope before the stream starts or a run is posted.
    setPortScope(entry, message.scope ?? null, message.scopeSeq);
    const stopped = stream.state().kind === "stopped";
    if (stopped && message.hadWorker) {
      controls.queueFull();
    }
    visibility.attach(message.tabId, message.visible);
    online.attach(message.tabId, message.online);
    if (stopped) {
      stream.start();
    } else if (message.hadWorker) {
      perPortFull(entry);
    }
    postPresent(entry);
    emit({ kind: "tab_attached", replaced, state: stream.state().kind });
  }

  function onMessage(entry: PortEntry, message: TabToWorker): void {
    if (message.type === "attach") {
      onAttach(entry, message);
      return;
    }
    if (message.type === "ping") {
      post(entry, { type: "pong", seq: message.seq });
      return;
    }
    if (entry.tabId === null) {
      return;
    }
    switch (message.type) {
      case "visibility":
        if (message.ev === "pagehide") {
          remove(entry, "pagehide");
          return;
        }
        if (message.ev === "visible") {
          entry.visible = true;
        } else if (message.ev === "hidden") {
          entry.visible = false;
        }
        if (!entry.expired) {
          visibility.report(entry.tabId, message.ev);
        }
        return;
      case "network":
        entry.online = message.online;
        if (!entry.expired) {
          online.report(entry.tabId, message.online);
        }
        return;
      case "detach":
        remove(entry, message.cause);
        if (message.cause === "logout") {
          stream.stop();
        }
        return;
      case "heartbeat_ack":
        entry.lastAckAt = now();
        entry.unacked = 0;
        if (entry.expired) {
          repair(entry);
        }
        return;
      case "observed":
        opts.versions.observe(message.subject, message.version, message.epoch);
        return;
      case "reconnect":
        if (message.resetCursor) {
          stream.resetCursor();
        }
        stream.reconnect();
        return;
      case "reset":
        reset(entry, message.change);
        return;
      case "set_tag":
        adoptTag(message.tag);
        return;
      case "set_scope":
        // A stopped stream answers at once: only a new attach starts it, and that attach's
        // own scopeSeq settles at its hello.
        if (stream.state().kind === "stopped") {
          setPortScope(entry, message.topics, undefined);
          post(entry, { type: "scope_failed", seq: message.seq, cause: "stopped" });
        } else {
          setPortScope(entry, message.topics, message.seq);
        }
        return;
      case "revalidate_done":
      case "revalidate_failed": {
        const quorum = quorums.get(message.runId);
        if (!quorum?.pending.delete(entry)) {
          return;
        }
        if (message.type === "revalidate_failed") {
          quorum.failures.push({
            cause: message.cause,
            status: typeof message.status === "number" ? message.status : null,
          });
          miss(entry);
        } else if (entry.missed <= quorum.readsPast) {
          entry.missed = 0;
        }
        settleQuorum(message.runId, quorum);
        return;
      }
      case "frame_failed": {
        // A frame of an earlier connection counts too: a resumed one never sends it again.
        if (message.generation > lastFrameFailed) {
          lastFrameFailed = message.generation;
          emit({ kind: "frame_rejected", type: "tab", error: message.cursor });
        }
        miss(entry);
        return;
      }
    }
  }

  /**
   * Every tab announces one account change, so a reset of the change whose connection has not
   * opened joins it. Any other change supersedes it: that request may carry the earlier account's
   * credential, and its answer, a 401 included, must never reach the new account's tabs.
   */
  function reset(entry: PortEntry, change: string): void {
    if (change !== pendingChange) {
      pendingChange = change;
      controls.abandonRun();
      stream.resetCursor();
      if (stream.state().kind === "stopped") {
        stream.start();
      } else {
        stream.reconnect();
      }
    }
    post(entry, { type: "reset_done", change });
  }

  function tick(): void {
    const seq = ++heartbeatSeq;
    const threshold = EXPIRY_BEATS * heartbeatMs;
    for (const entry of [...entries.values()]) {
      post(entry, { type: "heartbeat", seq });
      if (entry.tabId !== null && !entry.expired && now() - entry.lastAckAt > threshold) {
        expire(entry);
      }
    }
  }

  function startHeartbeat(): void {
    heartbeat ??= setInterval(tick, heartbeatMs);
  }

  function stopHeartbeat(): void {
    if (heartbeat !== null) {
      clearInterval(heartbeat);
      heartbeat = null;
    }
  }

  return {
    attach(port) {
      const entry: PortEntry = {
        port,
        tabId: null,
        visible: false,
        online: true,
        lastAckAt: now(),
        unacked: 0,
        expired: false,
        heard: { state: "stopped", authLost: null },
        scope: null,
        scopeSet: null,
        pendingScopes: [],
        owedRun: false,
        missed: 0,
      };
      entries.set(port, entry);
      port.onmessage = (event: MessageEvent) => {
        const data: unknown = event.data;
        if (entries.get(port) === entry && isTabMessage(data)) {
          onMessage(entry, data);
        }
      };
      port.start();
      startHeartbeat();
    },
    stream: () => stream,
    close() {
      stopHeartbeat();
      for (const entry of [...entries.values()]) {
        remove(entry, "closed");
      }
      stream.stop();
    },
  };
}
