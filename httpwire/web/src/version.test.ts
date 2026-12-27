import { describe, expect, it } from "vitest";
import versionsFile from "../testdata/versions.json?raw";
import { apiVersionServes, parseApiVersion } from "./index.js";

// Go's httpwire test reads this file too, so both halves take the same texts and give one verdict.
const { versions, serves } = JSON.parse(versionsFile) as {
  versions: { text: string; major?: number; minor?: number }[];
  serves: { server: string; built: string; serves: boolean }[];
};

describe("parseApiVersion", () => {
  it.each(versions)("reads $text", ({ text, major, minor }) => {
    expect(parseApiVersion(text)).toEqual(major === undefined ? undefined : { major, minor });
  });
});

describe("apiVersionServes", () => {
  it.each(serves)("$server serves $built: $serves", ({ server, built, serves: want }) => {
    const [s, b] = [parseApiVersion(server), parseApiVersion(built)];
    if (s === undefined || b === undefined) {
      throw new Error("the corpus names a text that is no version");
    }
    expect(apiVersionServes(s, b)).toBe(want);
  });
});
