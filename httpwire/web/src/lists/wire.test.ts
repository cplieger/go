import { describe, expect, it, vi } from "vitest";
import { MAX_KINDS, MAX_WORD, request, versionsOf, wordOf } from "./wire.js";

const versions = (text: string | null): [string, string][] | undefined => {
  const v = versionsOf(new Headers(text === null ? {} : { "List-Version": text }));
  return v && [...v];
};
const names = (n: number): string[] => Array.from({ length: n }, (_, i) => `k${i}`);

describe("the versions a read names", () => {
  it.each([
    ['tasks="9f2c4e1a.41"', [["tasks", "9f2c4e1a.41"]]],
    [
      'inbox="9f2c4e1a.7.2", tasks="9f2c4e1a.41"',
      [
        ["inbox", "9f2c4e1a.7.2"],
        ["tasks", "9f2c4e1a.41"],
      ],
    ],
    [
      'a="1",b_2="x, y"',
      [
        ["a", "1"],
        ["b_2", "x, y"],
      ],
    ],
    [`${"k".repeat(32)}="${"x".repeat(64)}"`, [["k".repeat(32), "x".repeat(64)]]],
    // RFC 9651 section 4.2.2: the last of two members with one key counts.
    ['a="1", a="2"', [["a", "2"]]],
  ])("reads %s", (text, want) => {
    expect(versions(text)).toEqual(want);
  });

  it.each([
    null,
    "",
    "tasks",
    "tasks=41",
    'tasks="41',
    'tasks=""',
    'tasks="4\\"1"',
    'tasks="41",',
    'tasks="41" inbox="1"',
    'Tasks="41"',
    '1a="41"',
    'tasks="41";p=1',
    `tasks="${"x".repeat(65)}"`,
    `${"k".repeat(33)}="1"`,
  ])("takes %j for no version", (text) => {
    expect(versions(text)).toBeUndefined();
  });

  it("reads 64 lists and no more", () => {
    const header = (n: number): string =>
      names(n)
        .map((k) => `${k}="1"`)
        .join(", ");
    expect(versions(header(MAX_KINDS))).toHaveLength(64);
    expect(versions(header(MAX_KINDS + 1))).toBeUndefined();
  });
});

describe("a word", () => {
  it("says a version for each list asked for, and null for one that is missing", () => {
    const at = wordOf('{"at":{"tasks":"a.1","other":"a.2"},"more":1}', ["inbox", "tasks"]);
    expect([...(at ?? [])]).toEqual([
      ["inbox", null],
      ["tasks", "a.1"],
    ]);
  });

  it("does not take what every object inherits for a list", () => {
    expect([...(wordOf('{"at":{}}', ["constructor"]) ?? [])]).toEqual([["constructor", null]]);
  });

  it.each([
    "",
    "tasks",
    "null",
    "[]",
    "{}",
    '{"at":null}',
    '{"at":[]}',
    '{"at":"tasks"}',
    '{"at":{"tasks":1}}',
    '{"at":{"tasks":null}}',
    '{"at":{"tasks":""}}',
    '{"at":{"tasks":"a\\"b"}}',
    `{"at":{"tasks":"${"x".repeat(65)}"}}`,
    `{"at":{"tasks":"a.1"},"more":"${"x".repeat(MAX_WORD)}"}`,
  ])("is no word: %.40s", (text) => {
    expect(wordOf(text, ["tasks"])).toBeUndefined();
  });

  it("fits with 64 lists of the longest names and versions", () => {
    const long = names(MAX_KINDS).map((k) => k.padEnd(32, "x"));
    const text = JSON.stringify({ at: Object.fromEntries(long.map((k) => [k, "v".repeat(64)])) });
    expect(wordOf(text, long)?.size).toBe(64);
  });
});

it("a call is no use of the page, is never answered from a cache, and follows no redirect", async () => {
  const fetch = vi.fn<typeof globalThis.fetch>(() => Promise.resolve(new Response()));
  vi.stubGlobal("fetch", fetch);
  await request(
    "https://app.example/api/lists/now",
    ["inbox", "tasks"],
    new AbortController().signal,
  );
  vi.unstubAllGlobals();
  const [url, init] = fetch.mock.calls[0] ?? [];
  expect(url).toEqual(new URL("https://app.example/api/lists/now?kind=inbox&kind=tasks"));
  expect(init).toMatchObject({
    cache: "no-store",
    redirect: "error",
    mode: "same-origin",
    headers: { "Wire-Passive": "?1" },
  });
});
