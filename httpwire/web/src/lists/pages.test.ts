import { afterEach, describe, expect, it } from "vitest";
import { pages, type ReadAnswer, type ReadOptions } from "./index.js";
import { endWorld, pass, world } from "./test-helpers/page.js";

afterEach(endWorld);

interface Part {
  readonly from: number;
  readonly next?: number;
}

const o: ReadOptions = { signal: new AbortController().signal, passive: true };

/** A list of `size` pages. `versions` holds the version each answer names, the last one for all that follow. */
function list(
  size: number,
  versions: string[],
  account = (_call: number): string => '"ann"',
): {
  asked: number[];
  one: (last: Part | undefined, o: ReadOptions) => Promise<ReadAnswer<Part>> | undefined;
} {
  const asked: number[] = [];
  return {
    asked,
    one(last, options) {
      expect(options).toBe(o);
      if (last !== undefined && last.next === undefined) {
        return undefined;
      }
      const from = last?.next ?? 0;
      const version = versions[Math.min(asked.length, versions.length - 1)] ?? "";
      const headers = new Headers({
        "List-Version": `tasks="${version}"`,
        "Account-Hint": account(asked.length),
      });
      asked.push(from);
      return Promise.resolve({
        ok: true,
        data: from + 1 < size ? { from, next: from + 1 } : { from },
        headers,
      });
    },
  };
}

const shown = (a: ReadAnswer<readonly Part[]>): unknown =>
  a.ok
    ? [a.data.map((p) => p.from), a.headers.get("List-Version")]
    : a.headers?.get("Account-Hint");

describe("pages", () => {
  it("reads the first n pages and no more", async () => {
    const l = list(5, ["a.1"]);
    let n = 1;
    const read = pages(() => n, l.one);
    expect(shown(await read(o))).toEqual([[0], 'tasks="a.1"']);
    n = 3;
    expect(shown(await read(o))).toEqual([[0, 1, 2], 'tasks="a.1"']);
    expect(l.asked).toEqual([0, 0, 1, 2]);
  });

  it("ends with the last page", async () => {
    expect(shown(await pages(() => 9, list(2, ["a.1"]).one)(o))).toEqual([[0, 1], 'tasks="a.1"']);
  });

  it("begins again when a later page is of another version", async () => {
    const l = list(3, ["a.1", "a.2"]);
    expect(shown(await pages(() => 3, l.one)(o))).toEqual([[0, 1, 2], 'tasks="a.2"']);
    expect(l.asked).toEqual([0, 1, 0, 1, 2]);
  });

  it("begins again twice at most, and then names the first page's version", async () => {
    const l = list(3, ["a.1", "a.2", "a.3", "a.4", "a.5", "a.6", "a.7"]);
    expect(shown(await pages(() => 3, l.one)(o))).toEqual([[0, 1, 2], 'tasks="a.5"']);
    expect(l.asked).toEqual([0, 1, 0, 1, 0, 1, 2]);
  });

  it("does not put the pages of two accounts together", async () => {
    const l = list(3, ["a.1"], (call) => (call < 2 ? '"ann"' : '"bob"'));
    expect(shown(await pages(() => 3, l.one)(o))).toBe('"bob"');
  });

  it("answers what a page that failed answers", async () => {
    const no: ReadAnswer<Part> = { ok: false, status: 403, code: "auth_forbidden" };
    const l = list(3, ["a.1"]);
    const read = pages(
      () => 3,
      (last, options) => (last === undefined ? l.one(last, options) : Promise.resolve(no)),
    );
    expect(await read(o)).toBe(no);
  });

  it("shows a list that grew by a page, and one that changed under the read once more", async () => {
    const w = world("tasks");
    let n = 1;
    const drawn: string[] = [];
    const tasks = w.tab().live.show({
      read: pages<string>(
        () => n,
        (_, options) => w.server.client("tasks", options),
      ),
      draw: (all) => drawn.push(all.join(" ")),
      clear: () => undefined,
    });
    await pass(1000);
    n = 2;
    void tasks.now();
    await pass(1000);
    expect(drawn).toEqual(["a.1", "a.1 a.1"]);
    w.server.change("tasks", "a.2");
    await pass(100);
    expect(drawn.at(-1)).toBe("a.2 a.2");
  });
});
