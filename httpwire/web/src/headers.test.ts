import { describe, expect, it } from "vitest";
import tagsFile from "../testdata/tags.json?raw";
import {
  CLIENT_VERSION_HEADER,
  IDEMPOTENCY_HEADER,
  ifMatchHeader,
  PASSIVE_HEADER,
  REQUEST_ID_HEADER,
  WIRE_VERSION_HEADER,
} from "./headers.js";
import { CLIENT_VERSION_HEADER as ROOT_CLIENT_VERSION_HEADER } from "./index.js";

// Go's httpwire test reads this file through its own If-Match parse, so an accepted tag here
// is one the server accepts.
const tags = JSON.parse(tagsFile) as { tag: string; valid: boolean }[];

describe("the header names", () => {
  it("are the names the Go binder reads and writes", () => {
    expect(WIRE_VERSION_HEADER).toBe("Wire-Version");
    expect(IDEMPOTENCY_HEADER).toBe("Idempotency-Key");
    expect(REQUEST_ID_HEADER).toBe("X-Request-Id");
    expect(PASSIVE_HEADER).toBe("Wire-Passive");
    expect(CLIENT_VERSION_HEADER).toBe("Client-Version");
    expect(ROOT_CLIENT_VERSION_HEADER).toBe(CLIENT_VERSION_HEADER);
  });
});

describe("ifMatchHeader", () => {
  // RFC 9110 section 8.8.3: a strong entity-tag is DQUOTE *etagc DQUOTE, etagc %x21 / %x23-7E
  // once obs-text is left out (section 5.5).
  it("gives every corpus tag the Go parse's verdict", () => {
    expect(tags.some((c) => c.valid) && tags.some((c) => !c.valid)).toBe(true);
    for (const { tag, valid } of tags) {
      expect(ifMatchHeader(tag), JSON.stringify(tag)).toBe(valid ? `"${tag}"` : undefined);
    }
  });
});
