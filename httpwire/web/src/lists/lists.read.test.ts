import { afterEach, describe, expect, it } from "vitest";
import type { ReadAnswer } from "./index.js";
import { endWorld, pass, world } from "./test-helpers/page.js";

afterEach(endWorld);

const answer = (data: string, version = data): ReadAnswer<string> => ({
  ok: true,
  data,
  headers: new Headers({ "List-Version": `tasks="${version}"` }),
});

/** A read that is answered by hand and does not care that it is aborted. */
function byHand(): {
  read: () => Promise<ReadAnswer<string>>;
  answers: ((a: ReadAnswer<string>) => void)[];
} {
  const answers: ((a: ReadAnswer<string>) => void)[] = [];
  return { answers, read: () => new Promise((resolve) => answers.push(resolve)) };
}

describe("a list", () => {
  it("is drawn at once, and again when it changes", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(0);
    expect(tasks.drawn).toEqual(["a.1"]);
    await pass(1000);
    w.server.change("tasks", "a.2");
    await pass(100);
    expect(tasks.drawn).toEqual(["a.1", "a.2"]);
  });

  it("goes back when the server does", async () => {
    const w = world("tasks");
    w.server.versions.set("tasks", "b.9");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.change("tasks", "b.3");
    await pass(100);
    expect(tasks.drawn).toEqual(["b.9", "b.3"]);
  });

  it("is not read while nothing changes", async () => {
    const w = world("tasks");
    w.show(w.tab(), "tasks");
    await pass(60_000);
    expect(w.server.count("read")).toBe(1);
  });

  it("is read again when it changes during a read", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.slow = 400;
    w.server.change("tasks", "a.2");
    await pass(200);
    w.server.change("tasks", "a.3");
    await pass(1500);
    expect(tasks.drawn).toEqual(["a.1", "a.2", "a.3"]);
  });

  it("is not read again for a word that a read under way answers", async () => {
    const w = world("tasks");
    w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.slow = 400;
    w.server.change("tasks", "a.2");
    await pass(200);
    w.server.say();
    await pass(2000);
    expect(w.server.count("read")).toBe(2);
  });

  it("of two kinds is read again when one of them changes", async () => {
    const w = world("tasks", "users");
    const drawn: string[] = [];
    let again = 0;
    w.tab().live.show({
      read: () => {
        const at = ["tasks", "users"].map((k) => `${k}="${w.server.versions.get(k) ?? ""}"`);
        const ok = again++ !== 1; // the first try after the change fails
        return Promise.resolve(
          ok
            ? { ok, data: at.join(), headers: new Headers({ "List-Version": at.join(", ") }) }
            : { ok },
        );
      },
      draw: (d) => drawn.push(d),
      clear: () => undefined,
    });
    await pass(1000);
    w.server.change("users", "a.2");
    await pass(100);
    w.server.change("tasks", "a.2");
    await pass(300);
    expect(drawn).toEqual(['tasks="a.1",users="a.1"', 'tasks="a.2",users="a.2"']);
  });

  it("is read again when it changed during a slow first read", async () => {
    const w = world("tasks");
    w.server.slow = 400;
    const tasks = w.show(w.tab(), "tasks");
    await pass(200);
    w.server.change("tasks", "a.2");
    await pass(1000);
    expect(tasks.drawn).toEqual(["a.1", "a.2"]);
  });

  it("is read less often while it keeps changing, and at once again after that", async () => {
    const w = world("tasks");
    const list = w.show(w.tab(), "tasks");
    await pass(3000);
    const reads = (): number => w.server.calls.filter((c) => c.what === "read").length;
    const was = reads();
    for (let i = 1; i < 600; i++) {
      w.server.change("tasks", `a.${String(i)}`);
      await pass(100);
    }
    expect(reads() - was).toBeGreaterThanOrEqual(15);
    expect(reads() - was).toBeLessThanOrEqual(20);
    expect(list.states.filter((s) => s.is === "behind")).toEqual([]);
    for (const n = reads(); reads() === n; await pass(100)) {
      w.server.change("tasks", `a.0.${String(performance.now())}`);
    }
    let answered = false;
    void list.now().then(() => {
      answered = true;
    });
    await pass(300);
    expect(answered).toBe(true); // who asks does not wait for the storm
    w.server.change("tasks", "a.600");
    await pass(4500);
    expect(list.drawn.at(-1)).toBe("a.600");

    await pass(10_000);
    w.server.change("tasks", "a.601");
    await pass(400);
    expect(list.drawn.at(-1)).toBe("a.601");
    w.server.change("tasks", "a.602");
    await pass(600);
    expect(list.drawn.at(-1)).toBe("a.602");
  });
  it("is read once for each word, also when the read brings a later version", async () => {
    const w = world("tasks");
    w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.ahead.set("tasks", "a.9");
    w.server.change("tasks", "a.2");
    await pass(13_000);
    expect(w.server.count("read")).toBe(2);
    await pass(15_000);
    expect(w.server.count("read")).toBe(3);
  });
});

describe("an answer that no longer counts is not drawn", () => {
  it("after stop", async () => {
    const w = world("tasks");
    const { read, answers } = byHand();
    const drawn: string[] = [];
    const list = w.tab().live.show({
      read,
      draw: (d) => drawn.push(d),
      clear: () => drawn.push("clear"),
    });
    await pass(0);
    list.stop();
    answers[0]?.(answer("a.1"));
    await pass(1000);
    expect(answers).toHaveLength(1);
    expect(drawn).toEqual([]);
  });

  it("after the list was refused", async () => {
    const w = world("tasks");
    const { read, answers } = byHand();
    const drawn: string[] = [];
    const list = w.tab().live.show({
      read,
      draw: (d) => drawn.push(d),
      clear: () => drawn.push("clear"),
    });
    await pass(0);
    answers[0]?.(answer("a.1"));
    await pass(1000);
    void list.now();
    await pass(0);
    w.server.secret.add("tasks");
    w.server.say();
    await pass(0);
    answers[1]?.(answer("a.1"));
    await pass(1000);
    expect(answers).toHaveLength(2);
    expect(drawn).toEqual(["a.1", "clear"]);
  });

  it("when it is the first and a word of meanwhile refuses the list", async () => {
    const w = world("tasks");
    const tab = w.tab();
    w.show(tab, "tasks");
    await pass(1000);
    const { read, answers } = byHand();
    const drawn: string[] = [];
    const list = tab.live.show({
      read,
      draw: (d) => drawn.push(d),
      clear: () => drawn.push("clear"),
    });
    const now = list.now();
    await pass(0);
    w.server.secret.add("tasks");
    w.server.say();
    await pass(0);
    answers[0]?.(answer("a.1"));
    await pass(1000);
    expect(await now).toEqual({ ok: false, why: "refused" });
    expect(drawn).toEqual(["clear"]);
    expect(list.state().is).toBe("refused");
  });

  it("after the account changed", async () => {
    const w = world("tasks", "inbox");
    w.server.account = '"ann"';
    const tab = w.tab();
    const { read, answers } = byHand();
    const drawn: string[] = [];
    tab.live.show({ read, draw: (d) => drawn.push(d), clear: () => drawn.push("clear") });
    const inbox = w.show(tab, "inbox");
    await pass(1000);
    w.server.account = '"bob"';
    void inbox.now();
    await pass(0);
    answers[0]?.(answer("a.1"));
    await pass(1000);
    expect(tab.accounts).toBe(1);
    expect(drawn).toEqual(["clear"]);
  });
});

describe("pace", () => {
  const gaps = (at: number[]): number[] => at.slice(1).map((t, i) => t - (at[i] ?? 0));

  it.each([
    ["four in a second while somebody looks", true, 250],
    ["one in a second while nobody does", false, 1000],
  ])("reads at most %s", async (_, sees, gap) => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(3000);
    w.look(sees);
    await pass(3000);
    const from = performance.now();
    for (let i = 2; i < 102; i++) {
      w.server.change("tasks", `a.${i}`);
      await pass(100);
    }
    await pass(2000);
    const reads = w.server.times("read", from);
    expect(reads[0]).toBe(100); // the first after a rest does not wait
    expect(Math.min(...gaps(reads))).toBeGreaterThanOrEqual(gap);
    expect(tasks.drawn.at(-1)).toBe("a.101");
  });

  it("tries a failed read again after 500 ms, doubling to 30 s", async () => {
    const w = world("tasks");
    w.server.reads.set("tasks", 500);
    w.show(w.tab(), "tasks");
    await pass(100_000, 250);
    expect(gaps(w.server.times("read", 0))).toEqual([
      500, 1000, 2000, 4000, 8000, 16_000, 30_000, 30_000,
    ]);
  });

  it("aborts a read after 10 s and tries again", async () => {
    const w = world("tasks");
    w.server.reads.set("tasks", "held");
    const from = performance.now();
    const tasks = w.show(w.tab(), "tasks");
    await pass(9000);
    w.server.reads.clear();
    expect(w.server.count("read")).toBe(1);
    await pass(2000);
    expect(w.server.times("read", from)).toEqual([0, 10_500]);
    expect(tasks.drawn).toEqual(["a.1"]);
  });

  it("gives up a read that does not heed its signal after 10 s", async () => {
    const w = world("tasks");
    const list = w.tab().live.show({
      read: () => new Promise(() => undefined),
      draw: () => undefined,
      clear: () => undefined,
    });
    expect((await Promise.all([list.now(), pass(10_000)]))[0]).toEqual({
      ok: false,
      why: "failed",
    });
  });

  it("ends the wait after a failed read when the page wakes", async () => {
    const w = world("tasks");
    w.server.reads.set("tasks", 500);
    const tasks = w.show(w.tab(), "tasks");
    await pass(20_000);
    w.server.reads.clear();
    dispatchEvent(new Event("online"));
    await pass(0);
    expect(tasks.drawn).toEqual(["a.1"]);
  });

  it("ends the wait after a failed read when a new word comes", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.reads.set("tasks", 500);
    w.server.change("tasks", "a.2");
    await pass(10_000); // the next try is 8 s after the one at 7.6 s
    w.server.reads.clear();
    const from = performance.now();
    w.server.change("tasks", "a.3");
    await pass(200);
    expect(w.server.times("read", from)).toEqual([100]);
    expect(tasks.drawn.at(-1)).toBe("a.3");
  });

  it.each(["now", "word", "wake"] as const)(
    "does not wait when a %s has come during it",
    async (what) => {
      const w = world("tasks");
      const tasks = w.show(w.tab(), "tasks");
      await pass(3000);
      w.server.reads.set("tasks", 500);
      w.server.change("tasks", "a.2");
      await pass(33_000); // the next read comes after 32 s more
      w.server.reads.set("tasks", "held");
      void tasks.now();
      await pass(1000);
      const reads = w.server.count("read");
      if (what === "now") {
        void tasks.now();
      } else if (what === "word") {
        w.server.versions.set("tasks", "a.3");
        w.server.say();
      } else {
        dispatchEvent(new Event("online"));
      }
      await pass(1000);
      expect(w.server.count("read")).toBe(reads);
      w.server.reads.clear();
      await pass(8050);
      expect(w.server.count("read")).toBeGreaterThan(reads);
      expect(tasks.drawn.at(-1)).toBe(what === "word" ? "a.3" : "a.2");
    },
  );

  it("does not take the same word again for a new one", async () => {
    const w = world("tasks");
    w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.reads.set("tasks", 500);
    w.server.change("tasks", "a.2");
    await pass(3000);
    const before = w.server.count("read");
    w.server.say();
    await pass(300);
    expect(w.server.count("read")).toBe(before);
  });

  it("ends the wait when a line is back that had been gone", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.reads.set("tasks", 500);
    w.server.change("tasks", "a.2");
    await pass(10_000);
    w.server.reads.clear();
    w.server.cut();
    await pass(600);
    expect(tasks.drawn.at(-1)).toBe("a.2");
  });

  it("does not call off a read that failed when a word agrees with what is drawn", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(3000);
    w.server.reads.set("tasks", 503); // such as the second page of "Load more"
    const [r] = await Promise.all([tasks.now(), pass(0)]);
    expect(r).toEqual({ ok: false, why: "failed" });
    w.server.say();
    await pass(400);
    w.server.say();
    w.server.reads.clear();
    await pass(1000);
    expect(tasks.drawn).toEqual(["a.1", "a.1"]);
  });

  it("keeps the other lists right while one fails for ten minutes", async () => {
    const w = world("tasks", "inbox");
    const tab = w.tab();
    const tasks = w.show(tab, "tasks");
    const inbox = w.show(tab, "inbox");
    await pass(1000);
    w.server.reads.set("tasks", 500);
    w.server.change("tasks", "a.2");
    for (let i = 1; i <= 10; i++) {
      w.server.change("inbox", `b.${i}`);
      await pass(60_000, 500);
      expect(inbox.drawn.at(-1)).toBe(`b.${i}`);
    }
    expect(inbox.states).toEqual([]);
    expect(tasks.state().is).toBe("behind");
  });
});

describe("a list that may not be read", () => {
  it.each([401, 403, 404, 410])("is cleared once and refused on a %i", async (status) => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(3000);
    w.server.reads.set("tasks", status);
    const at = Date.now();
    expect(await Promise.all([tasks.now(), pass(0)])).toEqual([
      { ok: false, why: "refused" },
      undefined,
    ]);
    await pass(40_000);
    expect(tasks.drawn).toEqual(["a.1", null]);
    expect(tasks.states).toEqual([{ is: "refused", since: at }]);
  });

  it("is refused when it is missing from a word, and read again when a word names it", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.secret.add("tasks");
    w.server.say();
    await pass(0);
    expect(tasks.drawn).toEqual(["a.1", null]);
    expect(tasks.state().is).toBe("refused");
    await pass(40_000);
    expect(w.server.count("read")).toBe(1);
    w.server.secret.clear();
    w.server.say();
    await pass(0);
    expect(tasks.drawn).toEqual(["a.1", null, "a.1"]);
    expect(tasks.state().is).toBe("current");
  });

  it.each([404, 410])(
    "is read when it comes back, also when it began with a %i",
    async (status) => {
      const w = world("tasks");
      w.server.reads.set("tasks", status);
      const list = w.show(w.tab(), "tasks");
      await pass(120_000, 250);
      expect(w.server.calls.filter((c) => c.what === "read")).toHaveLength(1);
      expect(list.state().is).toBe("refused");

      w.server.reads.delete("tasks");
      w.server.change("tasks", "a.2");
      await pass(1000);
      expect(list.drawn).toEqual([null, "a.2"]);
      expect(list.state().is).toBe("current");
    },
  );
  it("stays when a proxy answers for an app that is away", async () => {
    const w = world("tasks");
    const list = w.show(w.tab(), "tasks");
    await pass(3000);
    w.server.bare = true;
    for (const status of [401, 403, 404, 410]) {
      w.server.reads.set("tasks", status);
      const [r] = await Promise.all([list.now(), pass(3000)]);
      expect(r).toEqual({ ok: false, why: "failed" });
    }
    w.server.reads.clear();
    await Promise.all([list.now(), pass(3000)]);
    expect(list.drawn).toEqual(["a.1", "a.1"]);
  });
  it("is tried again when somebody looks, also when it was never read", async () => {
    const w = world("tasks");
    w.server.reads.set("tasks", 403);
    const tasks = w.show(w.tab(), "tasks");
    await pass(60_000);
    expect(w.server.count("read")).toBe(1);
    w.server.reads.clear();
    w.look(false);
    w.look(true);
    await pass(0);
    expect(tasks.drawn).toEqual([null, "a.1"]);
  });

  it("stays when it may be read again, though the line under way does not know that yet", async () => {
    const w = world("tasks", "inbox");
    const tab = w.tab();
    const [tasks] = [w.show(tab, "tasks"), w.show(tab, "inbox")];
    await pass(1000);
    w.server.secret.add("tasks");
    w.server.say();
    await pass(1000);
    expect(tasks.drawn).toEqual(["a.1", null]);
    w.server.secret.clear();
    const lines = w.server.count("live");
    void tasks.now();
    await pass(0);
    expect(tasks.drawn).toEqual(["a.1", null, "a.1"]);
    expect(w.server.count("live")).toBe(lines + 1);
    expect(w.server.lines.size).toBe(1);
    await pass(20_000);
    expect(tasks.drawn).toEqual(["a.1", null, "a.1"]);
  });

  it("is tried again by now()", async () => {
    const w = world("tasks");
    w.server.reads.set("tasks", 403);
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.reads.clear();
    expect((await Promise.all([tasks.now(), pass(0)]))[0]).toEqual({ ok: true });
    expect(tasks.drawn).toEqual([null, "a.1"]);
  });
});

describe("onState", () => {
  it("is never called while nothing changes for an hour", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(3_600_000, 5000);
    expect(tasks.states).toEqual([]);
    expect(tasks.state()).toEqual({ is: "current", since: Date.now() });
  });

  it("says behind when a doubt is 5 s old, with the time of the last word that agreed", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.say();
    await pass(0);
    const agreed = Date.now();
    await pass(500);
    w.server.reads.set("tasks", 500);
    w.server.change("tasks", "a.2");
    await pass(100 + 4950);
    expect(tasks.states).toEqual([]);
    await pass(50);
    expect(tasks.states).toEqual([{ is: "behind", since: agreed }]);
    w.server.reads.clear();
    await pass(8000);
    expect(tasks.states.map((s) => s.is)).toEqual(["behind", "current"]);
    expect(tasks.drawn.at(-1)).toBe("a.2");
  });

  it("says when the read began that is shown", async () => {
    const w = world("tasks");
    w.server.slow = 1000;
    w.server.line = "held";
    w.server.now = "held";
    const began = Date.now();
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    expect(tasks.state()).toEqual({ is: "current", since: began });
  });

  it("begins to doubt when a word is 5 s late", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(0);
    w.server.stall();
    await pass(24_900);
    expect(tasks.states).toEqual([]);
    await pass(100);
    expect(tasks.states.map((s) => s.is)).toEqual(["behind"]);
  });

  it("begins to doubt when a line ends", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.line = w.server.now = 502;
    w.server.cut();
    await pass(4950);
    expect(tasks.states).toEqual([]);
    await pass(50);
    expect(tasks.states.map((s) => s.is)).toEqual(["behind"]);
  });

  it("tells a later time when a read succeeds while no word comes", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.line = w.server.now = 502;
    w.server.cut();
    await pass(10_000);
    const at = Date.now();
    void tasks.now();
    await pass(0);
    expect(tasks.states.at(-1)).toEqual({ is: "behind", since: at });
    expect(tasks.states).toHaveLength(2);
  });

  it("says behind when the first read does not come", async () => {
    const w = world("tasks");
    w.server.reads.set("tasks", "held");
    const at = Date.now();
    const tasks = w.show(w.tab(), "tasks");
    await pass(5000);
    expect(tasks.states).toEqual([{ is: "behind", since: at }]);
  });

  it("says behind when the first read fails, whatever the other lists hear", async () => {
    const w = world("tasks", "inbox");
    w.server.reads.set("tasks", 500);
    const at = Date.now();
    const tab = w.tab();
    const tasks = w.show(tab, "tasks");
    w.show(tab, "inbox");
    await pass(3000);
    w.server.say();
    await pass(2000);
    expect(tasks.states).toEqual([{ is: "behind", since: at }]);
  });

  it("does not hold an old doubt against a list shown later", async () => {
    const w = world("tasks");
    const tab = w.tab();
    const first = w.show(tab, "tasks");
    await pass(1000);
    w.server.line = w.server.now = 502;
    w.server.cut();
    await pass(3000);
    first.stop();
    await pass(10_000);
    w.server.line = w.server.now = "works";
    const next = w.show(tab, "tasks");
    await pass(3000);
    expect(next.states).toEqual([]);
  });
});

it("a page that showed no list for long does not doubt its first one", async () => {
  const w = world("tasks");
  const tab = w.tab();
  await pass(60_000);
  w.server.slow = 100;
  const tasks = w.show(tab, "tasks");
  await pass(3000);
  expect(tasks.states).toEqual([]);
});

it("a list that is stopped while it is drawn says and does nothing more", async () => {
  const w = world("tasks");
  const said: string[] = [];
  const list = w.tab().live.show({
    read: (o) => w.server.client("tasks", o),
    draw: () => {
      list.stop();
    },
    clear: () => said.push("clear"),
    onState: (s) => said.push(s.is),
  });
  await pass(60_000);
  expect(said).toEqual([]);
  expect(w.server.count("read")).toBe(1);
});

describe("now()", () => {
  it("right after show() is answered by the first read", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    const [r] = await Promise.all([tasks.now(), pass(0)]);
    expect(r).toEqual({ ok: true });
    expect(tasks.drawn).toEqual(["a.1"]);
    await pass(1000);
    expect(w.server.count("read")).toBe(1);
  });

  it("is not answered by a read that began before it", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    w.server.slow = 400;
    void tasks.now();
    await pass(100);
    w.server.versions.set("tasks", "a.2");
    let drawn: unknown;
    void tasks.now().then(() => (drawn = tasks.drawn.at(-1)));
    await pass(200);
    expect(w.server.count("read")).toBe(2); // one at a time
    await pass(150);
    expect(drawn).toBeUndefined();
    await pass(600);
    expect(drawn).toBe("a.2");
  });

  it("asked for while a read is drawn is not answered by that read", async () => {
    const w = world("tasks");
    const { read, answers } = byHand();
    const ends: unknown[] = [];
    const list = w.tab().live.show({
      read,
      draw: (d) => {
        if (d === "a.1") {
          void list.now().then((r) => ends.push(r));
        }
      },
      clear: () => undefined,
    });
    await pass(500);
    answers[0]?.(answer("a.1"));
    await pass(300);
    expect(answers).toHaveLength(2);
    expect(ends).toEqual([]);
    answers[1]?.(answer("a.2"));
    await pass(0);
    expect(ends).toEqual([{ ok: true }]);
  });

  it("counts as use, and so does a first read; what the page does by itself is passive", async () => {
    const w = world("tasks");
    const tasks = w.show(w.tab(), "tasks");
    await pass(1000);
    void tasks.now();
    await pass(1000);
    w.server.change("tasks", "a.2");
    await pass(1000);
    w.server.line = "ends";
    w.server.cut();
    await pass(1000);
    const passive = (what: string): boolean[] =>
      w.server.calls.filter((c) => c.what === what).map((c) => c.passive);
    expect(passive("read")).toEqual([false, false, true]);
    expect(new Set(passive("live"))).toEqual(new Set([true]));
    expect(new Set(passive("now"))).toEqual(new Set([true]));
  });

  it("answers why not", async () => {
    const w = world("tasks");
    const tab = w.tab();
    const tasks = w.show(tab, "tasks");
    await pass(1000);
    w.server.reads.set("tasks", 500);
    expect((await Promise.all([tasks.now(), pass(0)]))[0]).toEqual({ ok: false, why: "failed" });
    w.server.reads.set("tasks", "held");
    const under = tasks.now();
    await pass(300);
    const after = tasks.now();
    tasks.stop();
    const stopped = { ok: false, why: "stopped" };
    expect(await Promise.all([under, after, tasks.now()])).toEqual([stopped, stopped, stopped]);
    tab.live.close();
    const reads = w.server.count("read");
    const late = w.show(tab, "tasks");
    expect(await late.now()).toEqual(stopped);
    await pass(1000);
    expect(late.drawn).toEqual([]);
    expect(w.server.count("read")).toBe(reads);
    expect(tasks.drawn).toEqual(["a.1"]);
    expect(tab.accounts).toBe(0);
  });

  it("does not wait for the time after a failed read", async () => {
    const w = world("tasks");
    w.server.reads.set("tasks", 500);
    const tasks = w.show(w.tab(), "tasks");
    await pass(20_000);
    w.server.reads.clear();
    expect((await Promise.all([tasks.now(), pass(0)]))[0]).toEqual({ ok: true });
  });
});

describe("a fault", () => {
  it("of the table is thrown at once: a read that names no list", async () => {
    const w = world("tasks");
    const drawn: string[] = [];
    const list = w.tab().live.show({
      read: () => Promise.resolve({ ok: true, data: "rows", headers: new Headers() }),
      draw: (d) => drawn.push(d),
      clear: () => undefined,
    });
    expect((await Promise.all([list.now(), pass(3000)]))[0]).toEqual({ ok: false, why: "failed" });
    expect(w.errors).toEqual([
      new Error("liveLists: a read's answer names no list in List-Version"),
    ]);
    expect(drawn).toEqual([]);
  });

  it("of draw is reported, and the list goes on", async () => {
    const w = world("tasks");
    let drawn = 0;
    w.tab().live.show({
      read: (o) => w.server.client("tasks", o),
      draw: () => {
        drawn++;
        throw new Error("draw");
      },
      clear: () => undefined,
    });
    await pass(1000);
    w.server.change("tasks", "a.2");
    await pass(1000);
    expect(drawn).toBe(2);
    expect(w.errors).toEqual([new Error("draw"), new Error("draw")]);
  });

  it("of read counts as a read that failed", async () => {
    const w = world("tasks");
    const list = w.tab().live.show({
      read: () => {
        throw new Error("read");
      },
      draw: () => undefined,
      clear: () => undefined,
    });
    expect((await Promise.all([list.now(), pass(0)]))[0]).toEqual({ ok: false, why: "failed" });
  });
});
