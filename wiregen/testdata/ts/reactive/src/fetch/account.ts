import { callHook } from "./request.js";

const CHANNEL = "@cplieger/reactive/fetch:account";
const SIGNED_IN = `${CHANNEL}:signed-in`;
const GENERATION = /^[0-9a-f]{32}$/;

/** @internal The account generation a request began under. */
export interface Generation {
  /** Aborts at the next change. */
  readonly signal: AbortSignal;
  /** Whether an answer under this generation showed this tab a signed-in principal. */
  signedIn: boolean;
}

interface Account {
  controller: AbortController;
  /** Every request captures the one current at its start. */
  current: Generation;
  /** `""` until this origin's first change. */
  generation: string;
  /** The account hint the last sign-in or sign-out answer of this generation left signed in. */
  ceremony: string | undefined;
  readonly listeners: Set<{ readonly listener: (generation: string) => void }>;
  readonly channel: BroadcastChannel | undefined;
  readonly unhook: AbortController;
}

let account: Account | undefined;

// localStorage is a Window's, and Node's warns when read without --localstorage-file.
function storage(): Storage | undefined {
  try {
    return typeof document === "undefined" ? undefined : localStorage;
  } catch {
    // A sandboxed frame or blocked site data throws a SecurityError.
    return undefined;
  }
}

function read(key: string): string | undefined {
  try {
    return storage()?.getItem(key) ?? undefined;
  } catch {
    return undefined;
  }
}

function write(key: string, value: string): void {
  const store = storage();
  try {
    store?.setItem(key, value);
  } catch {
    // An absent value leaves the announcement to the message; a stale one would hide it.
    try {
      store?.removeItem(key);
    } catch {
      // Nothing left to clear.
    }
  }
}

/** The generation every tab of the origin last stored, or `undefined` when none is readable. */
function stored(): string | undefined {
  const v = read(CHANNEL);
  return v !== undefined && GENERATION.test(v) ? v : undefined;
}

// Opened on first use, not at import: the package is free of side effects.
function state(): Account {
  if (account !== undefined) {
    return account;
  }
  const Channel = (globalThis as { readonly BroadcastChannel?: typeof BroadcastChannel })
    .BroadcastChannel;
  const channel = Channel === undefined ? undefined : new Channel(CHANNEL);
  const controller = new AbortController();
  const s: Account = {
    controller,
    current: { signal: controller.signal, signedIn: false },
    generation: stored() ?? "",
    ceremony: undefined,
    listeners: new Set(),
    channel,
    unhook: new AbortController(),
  };
  // The stored generation is the origin's current one; the message is read only without it.
  channel?.addEventListener("message", (e: MessageEvent<unknown>) => {
    if (stored() !== undefined) {
      catchUp(s);
    } else if (typeof e.data === "string" && GENERATION.test(e.data) && e.data !== s.generation) {
      apply(s, e.data);
    }
  });
  // Node's BroadcastChannel keeps the process alive until closed or unref'd:
  // https://nodejs.org/api/worker_threads.html#broadcastchannelunref
  (channel as { readonly unref?: () => void } | undefined)?.unref?.();
  if (storage() !== undefined) {
    const opts = { signal: s.unhook.signal };
    // The storage event can come before or after the message; a page restored from the
    // back/forward cache heard neither.
    addEventListener(
      "storage",
      (e) => {
        if (e.key === CHANNEL || e.key === null) {
          catchUp(s);
        }
      },
      opts,
    );
    addEventListener(
      "pageshow",
      () => {
        catchUp(s);
      },
      opts,
    );
  }
  account = s;
  return s;
}

function catchUp(s: Account): void {
  const v = stored();
  if (v !== undefined && v !== s.generation) {
    apply(s, v);
  }
}

function apply(s: Account, generation: string, signedIn = false): void {
  const old = s.controller;
  s.generation = generation;
  s.ceremony = undefined;
  s.controller = new AbortController();
  s.current = { signal: s.controller.signal, signedIn };
  // After the new state is in place: an abort callback that announces again is not overwritten.
  old.abort();
  // A listener subscribed during delivery did not exist when the change was made.
  for (const entry of [...s.listeners]) {
    // A listener's own accountChanged() has already delivered a later generation.
    if (s.generation !== generation) {
      return;
    }
    if (s.listeners.has(entry)) {
      callHook("onAccountChanged listener", entry.listener, generation);
    }
  }
}

function announce(s: Account, signedIn: boolean): string {
  const generation = Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) =>
    b.toString(16).padStart(2, "0"),
  ).join("");
  // Stored before it is posted, so a tab that reads the store before the message arrives has it.
  if (signedIn) {
    write(SIGNED_IN, generation);
  }
  write(CHANNEL, generation);
  s.channel?.postMessage(generation);
  apply(s, generation, signedIn);
  return generation;
}

/**
 * Announce a sign-in, a sign-out or a lost session to every tab of the origin, this one first:
 * mint a new account generation, 32 random lowercase hex digits, store it as the origin's current
 * one, and return it. In each tab, the reads `clientRequest` has in flight are aborted, every
 * answer begun before the change is refused, a write's refusal keeping only what settles it, and
 * each {@link onAccountChanged} listener is called with the generation. Without
 * `BroadcastChannel` and `localStorage`, only this tab hears it.
 */
export function accountChanged(): string {
  const s = state();
  return announce(s, s.ceremony !== undefined && s.ceremony !== "");
}

/**
 * Call `listener` with each account generation this tab hears after it subscribes, at most once
 * each and never one that a later change has superseded: in the tab that called
 * {@link accountChanged} before it returns, in every other tab when the announcement arrives or
 * when its transport first reads the stored generation, whichever is first. A throw is logged
 * with `console.error`. Returns the function that removes this subscription. Throws a
 * `TypeError` when `listener` is not a function.
 */
export function onAccountChanged(listener: (generation: string) => void): () => void {
  if (typeof listener !== "function") {
    throw new TypeError("onAccountChanged: listener must be a function");
  }
  const { listeners } = state();
  const entry = { listener };
  listeners.add(entry);
  return () => {
    listeners.delete(entry);
  };
}

/** @internal The current generation, whose signal the next account change aborts. */
export function currentGeneration(): Generation {
  return state().current;
}

/** @internal Whether `g` is still current, after taking any change another tab stored. */
export function fresh(g: Generation): boolean {
  catchUp(state());
  return !g.signal.aborted;
}

/** @internal Record that an answer under the current `g` showed a signed-in principal. */
export function signIn(g: Generation): void {
  const s = state();
  if (g === s.current && !g.signedIn) {
    g.signedIn = true;
    write(SIGNED_IN, s.generation);
  }
}

/** @internal Record the account hint a sign-in or sign-out answer under the current `g` named. */
export function ceremony(g: Generation, hint: string): void {
  const s = state();
  if (g === s.current) {
    s.ceremony = hint;
  }
}

/**
 * @internal A session-lost refusal under `g`: announce a signed-out change once, when `g` is
 * current and this tab or another saw it signed in.
 */
export function sessionLost(g: Generation): void {
  const s = state();
  if (fresh(g) && (g.signedIn || read(SIGNED_IN) === s.generation)) {
    announce(s, false);
  }
}

/** @internal Test-only. */
export function _resetAccountForTest(): void {
  account?.channel?.close();
  account?.unhook.abort();
  account = undefined;
  const store = storage();
  store?.removeItem(CHANNEL);
  store?.removeItem(SIGNED_IN);
}
