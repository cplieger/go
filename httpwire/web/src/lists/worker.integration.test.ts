import { afterEach, describe, expect, it, vi } from "vitest";
import { liveLists, type LiveLists } from "./index.js";
import script from "./worker.ts?sharedworker&url";

const tabs: LiveLists[] = [];
afterEach(() => {
  for (const t of tabs.splice(0)) {
    t.close();
  }
});

interface Seen {
  readonly opened: number;
  readonly asked: number;
  readonly open: readonly (readonly string[])[];
}

let servers = 0;

/** A server of the test's own, and tabs on it. Each tab has its own port to the worker. */
function browser(worker = script): {
  tab(): LiveLists;
  show(tab: LiveLists, kind: string): string[];
  tell(what: string): Promise<Seen>;
} {
  const base = `/__lists/${Date.now().toString(36)}-${servers++}`;
  return {
    tab() {
      const tab = liveLists({ live: `${base}/live`, now: `${base}/now`, worker });
      tabs.push(tab);
      return tab;
    },
    show(tab, kind) {
      const drawn: string[] = [];
      tab.show({
        async read({ signal }) {
          const res = await fetch(`${base}/read/${kind}`, { signal });
          return { ok: true, data: await res.text(), headers: res.headers };
        },
        draw: (d) => drawn.push(d),
        clear: () => drawn.push("clear"),
      });
      return drawn;
    },
    async tell(what) {
      const res = await fetch(`${base}/${what}`, { method: "POST" });
      return (await res.json()) as Seen;
    },
  };
}

const soon = { timeout: 4000, interval: 20 };

describe("the shared worker script", () => {
  it("keeps the lists of two tabs right over one line", async () => {
    const b = browser();
    const drawn = [b.show(b.tab(), "tasks"), b.show(b.tab(), "tasks")];
    await vi.waitFor(async () => {
      expect((await b.tell("state")).open).toEqual([["tasks"]]);
    }, soon);
    await b.tell("change/tasks");
    await vi.waitFor(() => {
      expect(drawn).toEqual([
        ["a.1", "a.2"],
        ["a.1", "a.2"],
      ]);
    }, soon);
    expect(await b.tell("state")).toEqual({ opened: 1, asked: 0, open: [["tasks"]] });
  });

  it("takes one line for both lists when a second one is asked for", async () => {
    const b = browser();
    b.show(b.tab(), "tasks");
    await vi.waitFor(async () => {
      expect((await b.tell("state")).open).toEqual([["tasks"]]);
    }, soon);
    const inbox = b.show(b.tab(), "inbox");
    await vi.waitFor(async () => {
      expect((await b.tell("state")).open).toEqual([["inbox", "tasks"]]);
    }, soon);
    await b.tell("change/inbox");
    await vi.waitFor(() => {
      expect(inbox).toEqual(["a.1", "a.2"]);
    }, soon);
  });

  it("takes another line after one that was cut", async () => {
    const b = browser();
    const drawn = b.show(b.tab(), "tasks");
    await vi.waitFor(async () => {
      expect((await b.tell("state")).opened).toBe(1);
    }, soon);
    await b.tell("cut");
    await b.tell("change/tasks");
    await vi.waitFor(() => {
      expect(drawn).toEqual(["a.1", "a.2"]);
    }, soon);
    expect((await b.tell("state")).opened).toBe(2);
  });

  it("is not needed: a page whose script is missing asks by itself", async () => {
    const b = browser("/__lists/none.js/no-such-script");
    b.show(b.tab(), "tasks");
    await vi.waitFor(
      async () => {
        expect((await b.tell("state")).asked).toBeGreaterThan(0);
      },
      { timeout: 9000, interval: 50 },
    );
    expect((await b.tell("state")).opened).toBe(0);
  }, 10_000);
});
