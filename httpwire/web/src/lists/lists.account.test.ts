import { afterEach, describe, expect, it, vi } from "vitest";
import { endWorld, pass, type Shown, type Tab, world, type World } from "./test-helpers/page.js";

afterEach(endWorld);

async function signedIn(): Promise<World & { ann: Tab; tasks: Shown; inbox: Shown }> {
  const w = world("tasks", "inbox");
  w.server.account = '"ann"';
  const ann = w.tab();
  const tasks = w.show(ann, "tasks");
  const inbox = w.show(ann, "inbox");
  await pass(3000);
  return { ...w, ann, tasks, inbox };
}

/** Everything is cleared, the page was told once, and nothing is asked or drawn after that. */
async function hasEnded(w: Awaited<ReturnType<typeof signedIn>>): Promise<void> {
  expect(w.ann.accounts).toBe(1);
  expect(w.tasks.drawn.at(-1)).toBeNull();
  expect(w.inbox.drawn.at(-1)).toBeNull();
  const [calls, drawn] = [w.server.calls.length, w.tasks.drawn.length];
  w.server.change("tasks", "a.8");
  dispatchEvent(new Event("online"));
  await pass(40_000);
  expect(w.server.calls).toHaveLength(calls);
  expect(w.tasks.drawn).toHaveLength(drawn);
  expect(w.ann.accounts).toBe(1);
  expect(await w.tasks.now()).toEqual({ ok: false, why: "stopped" });
}

describe("another account ends the page's lists", () => {
  it("when a read of its own names it", async () => {
    const w = await signedIn();
    w.server.account = '"bob"';
    w.server.versions.set("tasks", "b.1");
    const [r] = await Promise.all([w.tasks.now(), pass(0)]);
    expect(r).toEqual({ ok: false, why: "stopped" });
    expect(w.tasks.drawn).toEqual(["a.1", null]);
    await hasEnded(w);
  });

  it("when a refused read names it", async () => {
    const w = await signedIn();
    w.server.account = '""';
    w.server.reads.set("tasks", 401);
    void w.tasks.now();
    await pass(0);
    await hasEnded(w);
  });

  it("when a second tab signs in and the old session has ended with its line", async () => {
    const w = await signedIn();
    w.server.account = '"bob"';
    w.server.cut();
    const bob = w.tab();
    const theirs = w.show(bob, "tasks");
    await pass(1000);
    expect(theirs.drawn).toEqual(["a.1"]);
    expect(bob.accounts).toBe(0);
    await pass(1000);
    bob.live.close();
    await pass(1000);
    await hasEnded(w);
  });

  it("when a call of its own names it, where there is no worker", async () => {
    const w = world("tasks", "inbox");
    vi.stubGlobal("SharedWorker", undefined);
    w.server.account = '"ann"';
    const ann = w.tab();
    const [tasks, inbox] = [w.show(ann, "tasks"), w.show(ann, "inbox")];
    await pass(1000);
    w.server.account = '"bob"';
    await pass(3000);
    await hasEnded({ ...w, ann, tasks, inbox });
  });
});

describe("a 401 of one of the two rows says that somebody signed out", () => {
  it.each(["live", "now"] as const)("%s", async (row) => {
    const w = await signedIn();
    w.server.line = row === "live" ? 401 : 502;
    w.server.now = row === "now" ? 401 : 502;
    w.server.cut();
    await pass(1000);
    await hasEnded(w);
  });

  it("where there is no worker", async () => {
    const w = world("tasks");
    vi.stubGlobal("SharedWorker", undefined);
    const tab = w.tab();
    const tasks = w.show(tab, "tasks");
    await pass(1000);
    w.server.now = 401;
    await pass(3000);
    expect(tab.accounts).toBe(1);
    expect(tasks.drawn).toEqual(["a.1", null]);
  });
});

describe("a line that runs for another account than the tab's", () => {
  it("is replaced as soon as the tab knows its own, once for every tab", async () => {
    const w = await signedIn();
    w.server.account = '"bob"'; // and ann's session is still alive
    w.server.versions.set("inbox", "b.1");
    const [bob, also] = [w.tab(), w.tab()];
    const inbox = w.show(bob, "inbox");
    w.show(also, "inbox");
    await pass(0);
    expect(inbox.drawn).toEqual(["b.1"]);
    expect(w.server.count("live")).toBe(2);
    expect([...w.server.lines].map((l) => l.account)).toEqual(['"bob"']);
    expect([bob.accounts, also.accounts]).toEqual([0, 0]);
    expect(w.ann.accounts).toBe(1);
    await pass(1000);
    w.server.change("inbox", "b.2");
    await pass(100);
    expect(inbox.drawn).toEqual(["b.1", "b.2"]);
  });

  it("says nothing to the tab", async () => {
    const w = await signedIn();
    w.server.now = 502;
    w.server.account = '"bob"';
    w.server.versions.set("inbox", "b.1");
    const inbox = w.show(w.tab(), "inbox");
    await pass(0);
    w.server.versions.set("inbox", "a.9"); // ann's
    w.server.say();
    await pass(1000);
    expect(inbox.drawn).toEqual(["b.1"]);
  });

  it("is asked about again when the call that should tell has failed", async () => {
    const w = await signedIn();
    const line = [...w.server.lines][0];
    w.server.account = '"bob"';
    w.server.now = 502;
    w.show(w.tab(), "tasks");
    await pass(1000);
    expect(w.server.count("now")).toBe(1);
    expect([...w.server.lines]).toEqual([line]);
    w.server.now = "works";
    w.server.say();
    await pass(0);
    expect([...w.server.lines].map((l) => l.account)).toEqual(['"bob"']);
  });
});

it("an answer that names no account says nothing about it", async () => {
  const w = await signedIn();
  w.server.account = null;
  w.server.reads.set("tasks", 502);
  void w.tasks.now();
  await pass(5000);
  w.server.reads.clear();
  w.server.cut();
  await pass(20_000);
  expect(w.ann.accounts).toBe(0);
  expect(w.tasks.state().is).toBe("current");
});
