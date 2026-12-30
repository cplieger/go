import { afterEach, describe, expect, it, vi } from "vitest";
import { endWorld, pass, type Shown, world, type World } from "./test-helpers/page.js";

afterEach(endWorld);

/** A page with one list that has been quiet for a while. */
async function settled(): Promise<World & { tasks: Shown }> {
  const w = world("tasks");
  const tasks = w.show(w.tab(), "tasks");
  await pass(3000);
  return { ...w, tasks };
}

describe("a line that says no first word is no line", () => {
  it.each([
    ["is refused with 429", 429, 0],
    ["is refused with 502", 502, 0],
    ["ends at once", "ends", 0],
    ["is held back by a proxy", "held", 4000],
    ["is held back but for its head", "head", 4000],
  ] as const)("when it %s", async (_, line, takes) => {
    const w = world("tasks");
    w.server.line = line;
    const tasks = w.show(w.tab(), "tasks");
    await pass(15_000);
    // One call at once after the first line, then the second line, then a call every 3 s.
    expect(w.server.times("live", 0)).toEqual([0, takes]);
    const calls = [takes, 2 * takes];
    while ((calls.at(-1) ?? 0) + 3000 <= 15_000) {
      calls.push((calls.at(-1) ?? 0) + 3000);
    }
    expect(w.server.times("now", 0)).toEqual(calls);
    w.server.change("tasks", "a.2");
    await pass(3000);
    expect(tasks.drawn).toEqual(["a.1", "a.2"]);
    expect(tasks.states).toEqual([]);
  });

  it("is given up before the call that goes out with the second one is lost", async () => {
    const w = world("tasks");
    w.server.line = "held";
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.change("tasks", "a.2");
    await pass(3000);
    expect(tasks.drawn).toEqual(["a.1", "a.2"]);
  });

  it("does not count when the page itself has taken another one", async () => {
    const w = world("tasks", "inbox", "users");
    const tab = w.tab();
    w.server.line = "held";
    w.show(tab, "tasks");
    await pass(1000);
    w.show(tab, "inbox");
    await pass(1000);
    w.server.line = "works";
    w.show(tab, "users");
    await pass(3000);
    expect(w.server.lines.size).toBe(1);
    expect(w.server.count("now")).toBe(0);
  });

  it("does not get the last word: the call beside the next one is late", async () => {
    const w = world("tasks");
    w.server.line = "held";
    w.server.secret.add("tasks");
    w.server.late = 1000;
    const tasks = w.show(w.tab(), "tasks");
    await pass(3500);
    w.server.line = "works";
    await pass(1000);
    expect(tasks.drawn).toEqual(["a.1", null]);
    w.server.secret.clear();
    w.server.say();
    await pass(3000);
    expect(w.server.count("now")).toBe(1); // which said that the list may not be read
    expect(tasks.drawn).toEqual(["a.1", null, "a.1"]);
  });

  it("is tried again each minute, and used when it works", async () => {
    const w = world("tasks");
    w.server.line = "ends";
    w.show(w.tab(), "tasks");
    await pass(130_000);
    const [, second = 0, third = 0, fourth = 0, ...more] = w.server.times("live", 0);
    expect(more).toEqual([]);
    for (const wait of [third - second, fourth - third]) {
      expect(wait).toBeGreaterThanOrEqual(60_000);
      expect(wait).toBeLessThanOrEqual(63_000);
    }
    w.server.line = "works";
    await pass(60_000);
    expect(w.server.lines.size).toBe(1);
    const asked = w.server.count("now");
    await pass(60_000);
    expect(w.server.count("now")).toBe(asked);
  });

  it("is tried at once when calls had failed too and come back", async () => {
    const w = await settled();
    w.server.line = w.server.now = 502;
    w.server.cut();
    await pass(20_000);
    w.server.line = w.server.now = "works";
    await pass(16_000);
    expect(w.server.lines.size).toBe(1);
    expect(w.tasks.state().is).toBe("current");
  });
});

describe("a line", () => {
  it("that is cut is followed by another one", async () => {
    const w = await settled();
    w.server.cut();
    w.server.versions.set("tasks", "a.2");
    await pass(600);
    expect(w.server.lines.size).toBe(1);
    expect(w.tasks.drawn).toEqual(["a.1", "a.2"]);
    expect(w.server.count("now")).toBe(0);
  });

  it("that ends soon after its first word is renewed every 3 s at most", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    const end = setInterval(() => {
      w.server.cut();
    }, 50);
    await pass(60_000);
    expect(w.server.count("live")).toBeLessThan(25);
    clearInterval(end);
    await pass(3000 + 15_000);
    const from = performance.now();
    w.server.cut();
    await pass(500);
    expect(w.server.times("live", from)).toHaveLength(1);
    expect(tasks.drawn).toEqual(["a.1"]);
  });

  it("without a word for 35 s is dead", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(0);
    w.server.stall();
    w.server.versions.set("tasks", "a.2");
    await pass(34_950);
    expect(w.server.count("live")).toBe(1);
    await pass(600);
    expect(w.server.count("live")).toBe(2);
    expect(tasks.drawn).toEqual(["a.1", "a.2"]);
  });

  it("to a server that was killed is replaced once a read comes from the next one", async () => {
    const w = world("tasks");
    const list = w.show(w.tab(), "tasks");
    await pass(3000);
    await Promise.all([list.now(), pass(3000)]);
    expect(w.server.calls.filter((c) => c.what === "live")).toHaveLength(1);

    w.server.lines.clear(); // open, and never heard of again
    w.server.versions.set("tasks", "b.1");
    await Promise.all([list.now(), pass(3000)]);
    w.server.change("tasks", "b.2");
    await pass(3000);
    expect(list.drawn).toEqual(["a.1", "a.1", "b.1", "b.2"]);
    expect(w.server.calls.filter((c) => c.what === "live")).toHaveLength(2);
  });
  it("stays right over a day with a cut every seven minutes and a restart every hour", async () => {
    const w = await settled();
    const cuts = 206;
    for (let i = 1; i <= cuts; i++) {
      w.server.change("tasks", `${i % 9 === 0 ? "b" : "a"}.${i}`);
      w.server.cut();
      await pass(7 * 60_000, 5000);
      expect(w.tasks.drawn.at(-1)).toBe(w.server.versions.get("tasks"));
    }
    expect(w.server.count("live")).toBe(cuts + 1);
    expect(w.server.count("read")).toBeLessThanOrEqual(2 * cuts + 1);
    expect(w.tasks.states).toEqual([]);
  }, 60_000);

  it("is given up when it sends without an end", async () => {
    const w = await settled();
    for (const l of w.server.lines) {
      l.send("x".repeat(16_385));
    }
    await pass(600);
    expect(w.server.count("live")).toBe(2);
    expect(w.server.lines.size).toBe(1);
  });

  it("goes on after what is no word", async () => {
    const w = await settled();
    for (const l of w.server.lines) {
      l.send(': note\n\nevent: other\ndata: {"at":{}}\n\nevent: lists\ndata: {"at":{"tas');
      l.send('ks":7}}\n\nevent: lists\ndata: {"at":{"tas');
      l.send('ks":"a.2"}}\n\n');
    }
    await pass(0);
    expect(w.tasks.drawn).toHaveLength(2);
    expect(w.server.count("live")).toBe(1);
  });

  it("asks for 64 lists at most, and does not begin again for the others", async () => {
    const kinds = Array.from({ length: 70 }, (_, i) => `k${i}`);
    const w = world(...kinds);
    const tab = w.tab();
    for (const k of kinds) {
      w.show(tab, k);
    }
    await pass(40_000);
    const [last] = w.server.lines;
    expect(last?.kinds).toHaveLength(64);
    await pass(40_000);
    expect([...w.server.lines]).toEqual([last]);
  });
});

it("a word that the worker has kept is as old as it is", async () => {
  const w = world("tasks");
  const port = {
    onmessage: null as ((ev: { data: unknown }) => void) | null,
    postMessage: () => {
      port.onmessage?.({ data: { here: true } });
    },
    close: () => undefined,
  };
  vi.stubGlobal(
    "SharedWorker",
    class {
      port = port;
    },
  );
  const began = Date.now();
  const tasks = w.show(w.tab(), "tasks");
  await pass(1000);
  const at = new Map([["tasks", "a.1"]]);
  port.onmessage?.({ data: { at, account: null, heardAt: Date.now() - 3_600_000 } });
  await pass(4950);
  expect(tasks.state()).toEqual({ is: "current", since: began });
  await pass(50);
  expect(tasks.state()).toEqual({ is: "behind", since: began });
  port.onmessage?.({ data: { at, account: null, heardAt: Date.now() } });
  expect(tasks.state()).toEqual({ is: "current", since: Date.now() });
});

describe("a page that wakes", () => {
  const persisted = (is: boolean): Event => new PageTransitionEvent("pageshow", { persisted: is });

  it.each<[string, (w: World) => void]>([
    ["is looked at", (w) => (w.look(false), w.look(true))],
    ["has a network again", () => dispatchEvent(new Event("online"))],
    ["was frozen", () => document.dispatchEvent(new Event("resume"))],
    ["comes back from the browser's cache of pages", () => dispatchEvent(persisted(true))],
  ])("takes a new line when it %s", async (_, wake) => {
    const w = await settled();
    w.server.stall();
    w.server.versions.set("tasks", "a.2");
    wake(w);
    await pass(0);
    expect(w.server.count("live")).toBe(2);
    expect(w.tasks.drawn).toEqual(["a.1", "a.2"]);
    // A second sign of the same waking finds the new line young enough.
    wake(w);
    await pass(0);
    expect(w.server.count("live")).toBe(2);
  });

  it("keeps a line that said a word within 2 s", async () => {
    const w = await settled();
    w.server.say();
    await pass(1950);
    dispatchEvent(new Event("online"));
    await pass(0);
    expect(w.server.count("live")).toBe(1);
    expect(w.server.count("read")).toBe(1);
    await pass(100);
    dispatchEvent(new Event("online"));
    await pass(0);
    expect(w.server.count("live")).toBe(2);
  });

  it("does nothing when it is hidden, or shown for the first time", async () => {
    const w = await settled();
    w.look(false);
    dispatchEvent(persisted(false));
    await pass(0);
    expect(w.server.count("live")).toBe(1);
  });

  it("tries a line at once where calls had taken its place", async () => {
    const w = world("tasks");
    w.server.line = "ends";
    w.show(w.tab(), "tasks");
    await pass(10_000);
    w.server.line = "works";
    dispatchEvent(new Event("online"));
    await pass(3000);
    expect(w.server.lines.size).toBe(1);
  });
});

describe("the tabs of a browser", () => {
  it("share one line, and one that nobody looks at hears all the same", async () => {
    const w = world("tasks", "inbox");
    const [one, two, three] = [w.tab(), w.tab(), w.tab()];
    const lists = [w.show(one, "tasks"), w.show(two, "tasks")];
    await pass(3000);
    w.look(false);
    lists.push(w.show(three, "tasks"));
    await pass(3000);
    w.server.change("tasks", "a.2");
    await pass(100);
    expect(lists.map((l) => l.drawn.at(-1))).toEqual(["a.2", "a.2", "a.2"]);
    expect(w.server.count("live")).toBe(1);
    expect(w.workers.started).toBe(1);
  });

  it("take a new line for a list that none has asked for before", async () => {
    const w = world("tasks", "inbox");
    const tasks = w.show(w.tab(), "tasks");
    await pass(3000);
    const inbox = w.show(w.tab(), "inbox");
    await pass(0);
    expect(w.server.count("live")).toBe(2);
    expect([...w.server.lines].map((l) => l.kinds)).toEqual([["inbox", "tasks"]]);
    await pass(1000);
    w.server.change("tasks", "a.2");
    w.server.change("inbox", "a.3");
    await pass(100);
    expect([tasks.drawn.at(-1), inbox.drawn.at(-1)]).toEqual(["a.2", "a.3"]);
    expect([...tasks.drawn, ...inbox.drawn]).not.toContain(null);
  });

  it("keep the line when one of them closes or goes", async () => {
    const w = world("tasks", "inbox");
    const one = w.tab();
    w.show(one, "inbox");
    const tasks = w.show(w.tab(), "tasks");
    await pass(3000);
    one.live.close();
    await pass(1000);
    w.server.change("tasks", "a.2");
    await pass(1000);
    expect(tasks.drawn.at(-1)).toBe("a.2");
    expect(w.server.count("live")).toBe(1);
    w.server.cut();
    await pass(1000);
    expect([...w.server.lines].map((l) => l.kinds)).toEqual([["tasks"]]);
  });

  it("keep no line when none of them shows a list", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(3000);
    expect(w.server.lines.size).toBe(1);
    tasks.stop();
    await pass(0);
    expect(w.server.lines.size).toBe(0);
    await pass(60_000);
    expect(w.server.count("live") + w.server.count("now")).toBe(1);
  });

  it("are heard for again when they come back from the browser's cache of pages", async () => {
    const w = await settled();
    dispatchEvent(new PageTransitionEvent("pagehide", { persisted: true }));
    await pass(3000);
    w.server.change("tasks", "a.2");
    await pass(3000);
    expect(w.tasks.drawn).toEqual(["a.1"]);
    dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    await pass(0);
    expect(w.tasks.drawn).toEqual(["a.1", "a.2"]);
  });

  it("do not wait for a pause that began before they came", async () => {
    const w = await settled();
    w.server.line = w.server.now = 502;
    w.server.cut();
    await pass(40_700);
    w.server.line = w.server.now = "works";
    const from = performance.now();
    w.show(w.tab(), "tasks");
    await pass(0);
    expect(w.server.times("now", from)).toEqual([0]);
    expect(w.tasks.state().is).toBe("current");
  });

  it("of two releases have a worker each, and both are right", async () => {
    const w = world("tasks");
    const old = w.show(w.tab(), "tasks");
    vi.stubGlobal(
      "SharedWorker",
      class extends (SharedWorker as unknown as new (url: string, o: object) => object) {
        constructor(_url: string, o: object) {
          super("/lists_worker-2.js", o);
        }
      },
    );
    const fresh = w.show(w.tab(), "tasks");
    await pass(3000);
    w.server.change("tasks", "a.2");
    await pass(100);
    expect([old.drawn.at(-1), fresh.drawn.at(-1)]).toEqual(["a.2", "a.2"]);
    expect(w.workers.urls).toEqual(["/lists_worker.js", "/lists_worker-2.js"]);
    expect(w.server.lines.size).toBe(2);
  });
});

describe("a page without a worker never opens a line and asks every 3 seconds", () => {
  async function asks(w: World): Promise<void> {
    const tasks = w.show(w.tab(), "tasks");
    await pass(0);
    const from = performance.now();
    await pass(12_000);
    expect(w.server.times("now", from)).toEqual([0, 3000, 6000, 9000, 12_000]);
    w.server.change("tasks", "a.2");
    await pass(3000);
    expect(tasks.drawn).toEqual(["a.1", "a.2"]);
    expect(tasks.states).toEqual([]);
    const at = w.server.count("now");
    dispatchEvent(new Event("online"));
    await pass(70_000, 500);
    expect(w.server.count("live")).toBe(0);
    expect(w.server.count("now")).toBeGreaterThan(at + 20);
  }

  it("where the browser has none", async () => {
    const w = world("tasks");
    vi.stubGlobal("SharedWorker", undefined);
    await asks(w);
  });

  it("where its script does not load", async () => {
    const w = world("tasks");
    w.workers.start = "missing";
    await asks(w);
  });

  it("asks again sooner after a call that failed, and at least every 3 seconds", async () => {
    const w = world("tasks");
    vi.stubGlobal("SharedWorker", undefined);
    w.show(w.tab(), "tasks");
    await pass(0);
    w.server.now = 503;
    const from = performance.now();
    await pass(16_000, 250);
    expect(w.server.times("now", from)).toEqual([0, 3000, 3500, 4500, 6500, 9500, 12_500, 15_500]);
  });

  it("asks at once when it wakes or shows another list, and gives up the call under way", async () => {
    const w = world("tasks", "inbox");
    vi.stubGlobal("SharedWorker", undefined);
    const tab = w.tab();
    w.show(tab, "tasks");
    await pass(2500);
    let from = performance.now();
    dispatchEvent(new Event("online"));
    await pass(0);
    expect(w.server.times("now", from)).toEqual([0]);
    await pass(2000);
    w.server.now = "held";
    await pass(1500);
    from = performance.now();
    w.server.now = "works";
    const inbox = w.show(tab, "inbox");
    await pass(100);
    expect(w.server.times("now", from)).toEqual([0]);
    expect(w.server.givenUp).toBe(1);
    expect(inbox.drawn).toEqual(["a.1"]);
  });

  it("gives up a call after 4 s, and doubts from then on", async () => {
    const w = world("tasks");
    vi.stubGlobal("SharedWorker", undefined);
    const tab = w.tab();
    const tasks = w.show(tab, "tasks");
    await pass(1000);
    w.server.now = "held";
    const from = performance.now();
    await pass(2000 + 4000 + 4950);
    expect(w.server.times("now", from)).toEqual([2000, 6500]);
    expect(tasks.states).toEqual([]);
    await pass(50);
    expect(tasks.states.map((s) => s.is)).toEqual(["behind"]);
    const n = w.server.givenUp;
    await pass(1000);
    tab.live.close();
    expect(w.server.givenUp).toBe(n + 1);
  });

  it("stops to ask when it is closed or shows nothing", async () => {
    const w = world("tasks");
    vi.stubGlobal("SharedWorker", undefined);
    const tab = w.tab();
    const tasks = w.show(tab, "tasks");
    await pass(4000);
    tasks.stop();
    await pass(3000);
    const n = w.server.count("now");
    await pass(10_000);
    expect(w.server.count("now")).toBe(n);
    w.show(tab, "tasks");
    await pass(4000);
    tab.live.close();
    const m = w.server.count("now");
    await pass(10_000);
    expect(w.server.count("now")).toBe(m);
  });
});

describe("a worker that a phone has ended", () => {
  it("is replaced 2 s after the page wakes", async () => {
    const w = await settled();
    w.workers.kill();
    w.server.stall();
    w.server.versions.set("tasks", "a.2");
    dispatchEvent(new Event("online"));
    await pass(1950);
    expect(w.workers.started).toBe(1);
    await pass(50);
    expect(w.workers.started).toBe(2);
    expect(w.tasks.drawn).toEqual(["a.1", "a.2"]);
  });

  it("is noticed within 17 s when nothing wakes the page", async () => {
    const w = await settled();
    w.workers.kill();
    await pass(14_000);
    expect(w.workers.started).toBe(2);
    expect(w.tasks.states).toEqual([]);
  });

  it("is given up after three that did not answer", async () => {
    const w = await settled();
    w.workers.kill();
    w.workers.start = "dead";
    w.server.stall();
    const from = performance.now();
    dispatchEvent(new Event("online"));
    await pass(12_100);
    expect(w.workers.urls).toHaveLength(3);
    expect(w.server.times("now", from)).toEqual([6000, 9000, 12_000]);
    expect(w.server.count("live")).toBe(1);
  });

  it("counts from none again after one that answered", async () => {
    const w = await settled();
    for (let i = 0; i < 4; i++) {
      w.workers.kill();
      w.server.stall();
      dispatchEvent(new Event("online"));
      await pass(5000);
    }
    expect(w.workers.started).toBe(5);
    expect(w.server.lines.size).toBe(1);
  });
});
