import { vi } from "vitest";
import { createHost } from "../host.js";
import { type ListState, liveLists, type LiveLists, type ShownList } from "../index.js";
import { LIVE, NOW, Server } from "./server.js";

const { port1, port2 } = new MessageChannel();
port2.start();

/** Lets every promise and stream that is ready go on. */
async function flush(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await new Promise((resolve) => {
      port2.addEventListener("message", resolve, { once: true });
      port1.postMessage(0);
    });
  }
}

/** Moves the test's clock on by `ms`, `step` at a time. */
export async function pass(ms: number, step = 50): Promise<void> {
  await flush();
  for (let left = ms; left > 0; left -= step) {
    await vi.advanceTimersByTimeAsync(Math.min(step, left));
    await flush();
  }
}

/** One end of a port whose other end is in the same script. */
class Port {
  onmessage: ((ev: { data: unknown }) => void) | null = null;
  other: Port | undefined;
  postMessage(data: unknown): void {
    const to = this.other;
    queueMicrotask(() => to?.onmessage?.({ data: structuredClone(data) }));
  }
  close(): void {
    queueMicrotask(() => {
      this.other = undefined;
    });
  }
}

/** The browser's shared workers, whose script runs in the test on the test's clock. */
class Workers {
  /** `dead`: a new worker never runs its script. `missing`: the script does not load. */
  start: "works" | "dead" | "missing" = "works";
  started = 0;
  readonly urls: string[] = [];
  #hosts = new Map<string, (port: MessagePort) => void>();
  #ports: Port[] = [];

  /** The phone ends every worker without a sign. */
  kill(): void {
    this.#hosts.clear();
    for (const p of this.#ports) {
      p.onmessage = null;
      p.other = undefined;
    }
  }
  connect(url: string, name: string, port: Port): void {
    this.urls.push(url);
    if (this.start !== "works") {
      return;
    }
    let attach = this.#hosts.get(url + name);
    if (attach === undefined) {
      this.started++;
      attach = createHost(name);
      this.#hosts.set(url + name, attach);
    }
    this.#ports.push(port);
    attach(port as unknown as MessagePort);
  }
}

export interface Tab {
  readonly live: LiveLists;
  /** How often `onAccount` was called. */
  accounts: number;
}

export interface Shown extends ShownList {
  /** What was drawn, `null` for a clear. */
  readonly drawn: (string | null)[];
  readonly states: ListState[];
}

export interface World {
  readonly server: Server;
  readonly workers: Workers;
  readonly errors: unknown[];
  tab(): Tab;
  show(tab: Tab, kind: string): Shown;
  /** Hides or shows the page to the person. */
  look(sees: boolean): void;
}

let hidden = false;
const tabs: Tab[] = [];

/** A browser and a server on a clock of their own, with nothing left to chance. */
export function world(...kinds: string[]): World {
  vi.useFakeTimers({ now: Date.UTC(2026, 0, 1) });
  vi.spyOn(Math, "random").mockReturnValue(0);
  hidden = false;
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => (hidden ? "hidden" : "visible"),
  });
  const server = new Server(...kinds);
  const workers = new Workers();
  const errors: unknown[] = [];
  vi.stubGlobal("fetch", server.fetch);
  vi.stubGlobal("reportError", (e: unknown) => errors.push(e));
  vi.stubGlobal(
    "SharedWorker",
    class {
      readonly port = new Port();
      onerror: (() => void) | null = null;
      constructor(url: string, o: { name: string }) {
        const theirs = new Port();
        theirs.other = this.port;
        this.port.other = theirs;
        workers.connect(url, o.name, theirs);
        if (workers.start === "missing") {
          queueMicrotask(() => this.onerror?.());
        }
      }
    },
  );
  return {
    server,
    workers,
    errors,
    tab() {
      const tab: Tab = {
        accounts: 0,
        live: liveLists({
          live: LIVE,
          now: NOW,
          worker: "/lists_worker.js",
          onAccount: () => {
            tab.accounts++;
          },
        }),
      };
      tabs.push(tab);
      return tab;
    },
    show(tab, kind) {
      const drawn: (string | null)[] = [];
      const states: ListState[] = [];
      const shown = tab.live.show({
        read: (o) => server.client(kind, o),
        draw: (data) => drawn.push(data),
        clear: () => drawn.push(null),
        onState: (s) => states.push(s),
      });
      return { ...shown, drawn, states };
    },
    look(sees) {
      hidden = !sees;
      document.dispatchEvent(new Event("visibilitychange"));
    },
  };
}

/** Ends what a test has opened; every `world` needs it. */
export function endWorld(): void {
  for (const t of tabs.splice(0)) {
    t.live.close();
  }
  delete (document as { visibilityState?: unknown }).visibilityState;
  vi.useRealTimers();
}
