import { describe, expect, it } from "vitest";
import fieldCodesFile from "../testdata/field-codes.json?raw";
import { decodeEnvelope, MAX_DETAIL_BYTES, RANGE_UNITS, SCHEMA_FIELD_CODES } from "./envelope.js";
import { ENVELOPE_FIXTURES } from "./testing/index.js";

function decodeBody(body: string): ReturnType<typeof decodeEnvelope> {
  let v: unknown;
  try {
    v = JSON.parse(body);
  } catch {
    return undefined;
  }
  return decodeEnvelope(v);
}

function fixture(name: string): string {
  const f = ENVELOPE_FIXTURES.find((x) => x.name === name);
  if (f === undefined) {
    throw new Error(`no fixture ${name}`);
  }
  return f.body;
}

const minimal = {
  code: "not_found",
  message: "No such row.",
  remediation: "Check the id.",
  request_id: "req-1",
};

describe("the golden envelope fixtures", () => {
  it("holds the writer's answers, valid bodies and refused ones", () => {
    const names = ENVELOPE_FIXTURES.map((f) => f.name);
    for (const name of [
      "catalog-upstream",
      "catalog-upstream-no-status",
      "catalog-upstream-message-long",
      "catalog-upstream-message-control",
      "server-default-not-found",
      "server-default-outside-specs",
    ]) {
      expect(names).toContain(name);
    }
    expect(ENVELOPE_FIXTURES.some((f) => f.valid)).toBe(true);
    expect(ENVELOPE_FIXTURES.some((f) => !f.valid)).toBe(true);
  });

  for (const f of ENVELOPE_FIXTURES) {
    it(`${f.name} is ${f.valid ? "decoded" : "refused"}`, () => {
      expect(decodeBody(f.body) !== undefined).toBe(f.valid);
    });
  }
});

describe("decodeEnvelope", () => {
  it("answers the catalog writer's upstream answer member by member", () => {
    expect(decodeBody(fixture("catalog-upstream"))).toStrictEqual({
      code: "arr_refused",
      message: "Sonarr refused the search.",
      remediation: "Check the Sonarr connection in Settings.",
      request_id: "req-1",
      upstream: { service: "sonarr", status: 401, message: "Unauthorized" },
    });
  });

  it("leaves status out of an upstream that gave none", () => {
    const env = decodeBody(fixture("catalog-upstream-no-status"));
    expect(env?.upstream).toStrictEqual({ service: "sonarr", message: "connection refused" });
  });

  it("answers fields, reason and retry_after_ms as sent", () => {
    expect(
      decodeEnvelope({
        ...minimal,
        reason: "row_changed",
        fields: [{ path: "retention.days", code: "range", message: "Use 1 to 400." }],
        retry_after_ms: 1500,
      }),
    ).toStrictEqual({
      ...minimal,
      reason: "row_changed",
      fields: [{ path: "retention.days", code: "range", message: "Use 1 to 400." }],
      retry_after_ms: 1500,
    });
  });

  it("drops members outside the envelope, at the top, in a field and in upstream", () => {
    expect(
      decodeEnvelope({
        ...minimal,
        extra: 1,
        fields: [{ path: "a", code: "required", message: "x", hint: "y" }],
        upstream: { service: "github", message: "x", raw: "<b>" },
      }),
    ).toStrictEqual({
      ...minimal,
      fields: [{ path: "a", code: "required", message: "x" }],
      upstream: { service: "github", message: "x" },
    });
  });

  it("reads only own members, never inherited ones", () => {
    const inherited = Object.create({ code: "not_found" }) as Record<string, unknown>;
    Object.assign(inherited, { message: "x", remediation: "", request_id: "r" });
    expect(decodeEnvelope(inherited)).toBeUndefined();
  });

  it("counts string bounds in UTF-8 bytes", () => {
    expect(decodeEnvelope({ ...minimal, message: "é".repeat(2048) })).toBeDefined();
    expect(decodeEnvelope({ ...minimal, message: "é".repeat(2048) + "a" })).toBeUndefined();
    expect(decodeEnvelope({ ...minimal, reason: "a".repeat(65) })).toBeUndefined();
    expect(
      decodeEnvelope({ ...minimal, upstream: { service: "x", message: "é".repeat(256) } }),
    ).toBeDefined();
    expect(
      decodeEnvelope({ ...minimal, upstream: { service: "x", message: "é".repeat(256) + "a" } }),
    ).toBeUndefined();
  });

  // RFC 8259 section 8.2: an unpaired surrogate is no Unicode text, and Go's DecodeEnvelope refuses it.
  it("refuses a lone surrogate anywhere in the body", () => {
    expect(decodeEnvelope({ ...minimal, message: "a\ud800" })).toBeUndefined();
    expect(decodeEnvelope({ ...minimal, remediation: "\udc00b" })).toBeUndefined();
    expect(decodeEnvelope({ ...minimal, extra: { "\udc00": 1 } })).toBeUndefined();
    expect(decodeEnvelope({ ...minimal, extra: [["\ud800"]] })).toBeUndefined();
    expect(decodeEnvelope({ ...minimal, message: "\ud83d\ude00" })).toBeDefined();
  });

  it("refuses an undefined member as a present one that breaks its rule", () => {
    expect(decodeEnvelope({ ...minimal, reason: undefined })).toBeUndefined();
    expect(decodeEnvelope({ ...minimal, upstream: undefined })).toBeUndefined();
  });

  it("refuses a value that is not an object", () => {
    for (const v of [undefined, null, "x", 1, [], [minimal]]) {
      expect(decodeEnvelope(v)).toBeUndefined();
    }
  });

  it("refuses retry_after_ms and upstream.status off their integer ranges", () => {
    expect(decodeEnvelope({ ...minimal, retry_after_ms: Infinity })).toBeUndefined();
    expect(decodeEnvelope({ ...minimal, retry_after_ms: Number.NaN })).toBeUndefined();
    expect(
      decodeEnvelope({ ...minimal, retry_after_ms: Number.MAX_SAFE_INTEGER + 2 }),
    ).toBeUndefined();
    expect(decodeEnvelope({ ...minimal, retry_after_ms: -0 })?.retry_after_ms).toBe(0);
    for (const status of [99, 600, 401.5, Infinity]) {
      expect(
        decodeEnvelope({ ...minimal, upstream: { service: "x", status, message: "" } }),
      ).toBeUndefined();
    }
  });
});

// A range rides only a range code; its bounds are safe integers, min at most max.
describe("decodeEnvelope's field range", () => {
  const field = (range: unknown): unknown => ({
    ...minimal,
    fields: [{ path: "tags", code: "range", message: "1 to 8 items", range }],
  });

  it("answers the catalog writer's range member by member", () => {
    expect(decodeBody(fixture("catalog-field-range"))?.fields).toStrictEqual([
      {
        path: "tags",
        code: "range",
        message: "1 to 8 items",
        range: { min: 1, max: 8, of: "items" },
      },
    ]);
  });

  it("drops members outside the range and answers -0 as 0", () => {
    expect(decodeEnvelope(field({ min: -0, of: "value", step: 2 }))).toStrictEqual({
      ...minimal,
      fields: [
        { path: "tags", code: "range", message: "1 to 8 items", range: { min: 0, of: "value" } },
      ],
    });
  });

  it("answers bounds at ±(2^53 - 1) and refuses one past them", () => {
    const max = Number.MAX_SAFE_INTEGER;
    expect(decodeEnvelope(field({ min: -max, max, of: "value" }))).toBeDefined();
    expect(decodeEnvelope(field({ max: max + 1, of: "value" }))).toBeUndefined();
    expect(decodeEnvelope(field({ min: -max - 1, of: "value" }))).toBeUndefined();
  });

  it("refuses a range on any code but range", () => {
    expect(
      decodeEnvelope({
        ...minimal,
        fields: [{ path: "a", code: "pattern", message: "x", range: { max: 8, of: "bytes" } }],
      }),
    ).toBeUndefined();
  });

  it("refuses an inherited unit", () => {
    expect(decodeEnvelope(field(Object.create({ of: "value" }) as unknown))).toBeUndefined();
  });

  it("lists the units in a frozen list", () => {
    expect(RANGE_UNITS).toEqual(["value", "characters", "bytes", "items"]);
    expect(Object.isFrozen(RANGE_UNITS)).toBe(true);
  });
});

// The detail bounds are the Go writer's (one object; strings one line of at most 512 UTF-8
// bytes after textsafe.SanitizeSingleLineCapped; 100 entries; depth 8; 4096 bytes encoded).
describe("decodeEnvelope's detail", () => {
  const withDetail = (detail: unknown): unknown => ({ ...minimal, detail });

  it("answers the value it measured", () => {
    const detail = { queue: "sonarr", position: 3 };
    expect(decodeEnvelope(withDetail(detail))?.detail).toBe(detail);
    expect(decodeBody(fixture("catalog-detail"))?.detail).toStrictEqual({
      queue: "sonarr",
      position: 3,
    });
  });

  it("refuses every rune the Go writer turns into a space", () => {
    for (const r of [
      "\u0000",
      "\t",
      "\r",
      "\u007f",
      "\u0085",
      "\u061c",
      "\u200f",
      "\u202e",
      "\u2066",
      "\u2028",
      "\u2029",
    ]) {
      expect(decodeEnvelope(withDetail({ msg: `a${r}b` })), JSON.stringify(r)).toBeUndefined();
      expect(decodeEnvelope(withDetail({ [`a${r}`]: 1 })), JSON.stringify(r)).toBeUndefined();
    }
    expect(decodeEnvelope(withDetail({ msg: "a\u00a0b\u200d" }))).toBeDefined();
  });

  it("counts a string's bound in UTF-8 bytes, in arrays and member names too", () => {
    expect(decodeEnvelope(withDetail({ msg: "é".repeat(256) }))).toBeDefined();
    expect(decodeEnvelope(withDetail({ msg: "é".repeat(256) + "a" }))).toBeUndefined();
    expect(decodeEnvelope(withDetail({ list: ["é".repeat(256) + "a"] }))).toBeUndefined();
    expect(decodeEnvelope(withDetail({ ["é".repeat(256) + "a"]: 1 }))).toBeUndefined();
  });

  it("holds nesting to 8 deep, the detail object being the first", () => {
    // Eight containers, alternating, with an object outermost.
    let deep: unknown = {};
    for (let i = 1; i < 8; i++) {
      deep = i % 2 === 1 ? { a: deep } : [deep];
    }
    expect(decodeEnvelope(withDetail(deep))).toBeDefined();
    expect(decodeEnvelope(withDetail({ d: deep }))).toBeUndefined();
    expect(decodeEnvelope(withDetail({ d: [1, [2]] }))).toBeDefined();
  });

  it("holds an object to 100 members and an array to 100 items", () => {
    const members = (n: number): Record<string, number> =>
      Object.fromEntries(Array.from({ length: n }, (_, i) => [`m${String(i)}`, i]));
    expect(decodeEnvelope(withDetail(members(100)))).toBeDefined();
    expect(decodeEnvelope(withDetail(members(101)))).toBeUndefined();
    expect(decodeEnvelope(withDetail({ l: Array<number>(100).fill(1) }))).toBeDefined();
    expect(decodeEnvelope(withDetail({ l: Array<number>(101).fill(1) }))).toBeUndefined();
  });

  it("measures JSON.stringify's UTF-8 bytes against MAX_DETAIL_BYTES", () => {
    expect(MAX_DETAIL_BYTES).toBe(4096);
    // Each member is "x": and 500 escaped quotes in quotes, 1006 bytes; 4 of them, 3 commas, 2 braces.
    const quoted = (n: number): Record<string, string> =>
      Object.fromEntries(
        Array.from({ length: n }, (_, i) => [String.fromCharCode(97 + i), '"'.repeat(500)]),
      );
    const size = (v: unknown): number => new TextEncoder().encode(JSON.stringify(v)).length;
    const four = quoted(4);
    expect(size(four)).toBe(4029);
    expect(decodeEnvelope(withDetail(four))).toBeDefined();
    const pad = { ...four, e: "x".repeat(MAX_DETAIL_BYTES - 4029 - 7) };
    expect(size(pad)).toBe(MAX_DETAIL_BYTES);
    expect(decodeEnvelope(withDetail(pad))).toBeDefined();
    expect(decodeEnvelope(withDetail({ ...pad, e: pad.e + "x" }))).toBeUndefined();
  });
});

describe("SCHEMA_FIELD_CODES", () => {
  it("lists the Go field-code map's codes in its order", () => {
    expect(SCHEMA_FIELD_CODES).toEqual(JSON.parse(fieldCodesFile));
  });

  it("cannot be changed at run time", () => {
    expect(Object.isFrozen(SCHEMA_FIELD_CODES)).toBe(true);
  });
});
