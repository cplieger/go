import { describe, expect, it } from "vitest";
import tagsFile from "../testdata/tags.json?raw";
import {
  IDEMPOTENCY_HEADER,
  ifMatchHeader,
  REQUEST_ID_HEADER,
  WIRE_VERSION_HEADER,
} from "./headers.js";

// Go's httpwire test reads this file through its own If-Match parse, so an accepted tag here
// is one the server accepts.
const tags = JSON.parse(tagsFile) as { tag: string; valid: boolean }[];

describe("the header names", () => {
  it("are the names the Go binder reads and writes", () => {
    expect(WIRE_VERSION_HEADER).toBe("Wire-Version");
    expect(IDEMPOTENCY_HEADER).toBe("Idempotency-Key");
    expect(REQUEST_ID_HEADER).toBe("X-Request-Id");
  });
});

describe("ifMatchHeader", () => {
  it("quotes a tag", () => {
    expect(ifMatchHeader("0123456789abcdef.7")).toBe('"0123456789abcdef.7"');
    expect(ifMatchHeader("ffffffffffffffff.18446744073709551615")).toBe(
      '"ffffffffffffffff.18446744073709551615"',
    );
  });

  it("answers undefined for a value outside the tag grammar", () => {
    for (const tag of [
      "7",
      "0123456789ABCDEF.7",
      "0123456789abcde.7",
      "0123456789abcdef.07",
      "0123456789abcdef.18446744073709551616",
    ]) {
      expect(ifMatchHeader(tag), tag).toBeUndefined();
    }
  });

  it("gives every corpus tag the Go parse's verdict", () => {
    expect(tags.length).toBeGreaterThan(20);
    for (const { tag, valid } of tags) {
      expect(ifMatchHeader(tag), JSON.stringify(tag)).toBe(valid ? `"${tag}"` : undefined);
    }
  });
});
