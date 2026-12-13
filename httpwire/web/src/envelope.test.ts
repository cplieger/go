import { describe, expect, it } from "vitest";
import fieldCodesFile from "../testdata/field-codes.json?raw";
import {
  decodeEnvelope,
  MAX_DETAIL_BYTES,
  MAX_ENVELOPE_BYTES,
  RANGE_UNITS,
  SCHEMA_FIELD_CODES,
} from "./envelope.js";
import { exactSafeInteger } from "./json.js";
import { ENVELOPE_FIXTURES } from "./testing/index.js";

const utf8 = new TextEncoder();

function decodeBody(body: string): ReturnType<typeof decodeEnvelope> {
  return decodeEnvelope(utf8.encode(body));
}

// An envelope written from a value, for the rules a value can show.
function decode(v: unknown): ReturnType<typeof decodeEnvelope> {
  return decodeBody(JSON.stringify(v));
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

// The rules a parsed value cannot show, as Go's DecodeEnvelope holds them: a name once per object
// (RFC 7493 section 2.3), UTF-8 with no byte order mark (RFC 8259 section 8.1), and an integer
// member's exact token.
describe("decodeEnvelope's byte entry", () => {
  const body = (extra: string): string =>
    `{"code":"not_found","message":"No such row.","remediation":"Check the id.","request_id":"req-1"${extra}}`;
  it.each([
    ["one name in sibling objects", body(`,"a":{"k":1},"b":{"k":2}`), true],
    ["one name in each item of an array", body(`,"a":[{"k":1},{"k":2}]`), true],
    ["a value spelling a member's name", body(`,"a":["code","code"],"b":"code"`), true],
    ["two names sharing an escaped quote", body(`,"a\\"b":1,"a\\"c":2`), true],
    ["a name repeated under an escape", body(`,"\\u0063ode":"x"`), false],
    ["a name repeated in a nested object", body(`,"a":[{"k":1,"k":2}]`), false],
    ["a name repeated after a nested object", body(`,"a":{"k":{"k":1}},"a":1`), false],
    ["a leading byte order mark", `\ufeff${body("")}`, false],
    [
      "retry_after_ms rounded onto an integer",
      body(`,"retry_after_ms":1.00000000000000001`),
      false,
    ],
    [
      "upstream.status rounded onto an integer",
      body(`,"upstream":{"service":"a","status":401.00000000000000001,"message":""}`),
      false,
    ],
    [
      "a range bound rounded onto an integer",
      body(
        `,"fields":[{"path":"a","code":"range","message":"m","range":{"max":8.00000000000000001,"of":"items"}}]`,
      ),
      false,
    ],
    ["an integer member written as an exponent", body(`,"retry_after_ms":1.5e3`), true],
    ["an unknown member rounded onto an integer", body(`,"extra":1.00000000000000001`), true],
    ["a retry_after_ms that overflows to Infinity", body(`,"retry_after_ms":1e400`), false],
  ])("%s answers valid %s", (_name, text, valid) => {
    expect(decodeEnvelope(utf8.encode(text)) !== undefined).toBe(valid);
  });

  // Go's MaxEnvelopeBytes and jsontext's nesting limit, so both decoders give each body one answer.
  it.each([
    ["at the budget", body("").padEnd(MAX_ENVELOPE_BYTES), true],
    ["a byte over the budget", body("").padEnd(MAX_ENVELOPE_BYTES + 1), false],
    ["nested 10,000 deep", body(`,"x":${"[".repeat(9999)}${"]".repeat(9999)}`), true],
    ["nested 10,001 deep", body(`,"x":${"[".repeat(10000)}${"]".repeat(10000)}`), false],
  ])("%s answers valid %s", (_name, text, valid) => {
    expect(decodeEnvelope(utf8.encode(text)) !== undefined).toBe(valid);
  });

  it("reads a long mantissa in an ignored member without work past its length", () => {
    const text = body(`,"extra":1${"0".repeat(60000)}e-60000`);
    expect(text.length).toBeLessThanOrEqual(MAX_ENVELOPE_BYTES);
    const started = performance.now();
    expect(decodeEnvelope(utf8.encode(text))?.code).toBe("not_found");
    expect(performance.now() - started).toBeLessThan(1000);
  });

  it("refuses bytes that are not UTF-8", () => {
    const at = utf8.encode(body(""));
    const bad = Uint8Array.from([...at.subarray(0, 20), 0xff, ...at.subarray(20)]);
    expect(decodeEnvelope(at)).toBeDefined();
    expect(decodeEnvelope(bad)).toBeUndefined();
  });

  it("reads an ArrayBuffer and a view at an offset", () => {
    const at = utf8.encode(`  ${body("")}`);
    expect(decodeEnvelope(at.buffer)?.code).toBe("not_found");
    expect(decodeEnvelope(at.subarray(2))?.code).toBe("not_found");
    expect(decodeEnvelope(new DataView(at.buffer, 2))?.code).toBe("not_found");
  });

  it("answers undefined for bytes that are no JSON object", () => {
    for (const text of ["", "null", '"x"', "1", "[]", `[${body("")}]`, '{"code":']) {
      expect(decodeEnvelope(utf8.encode(text)), text).toBeUndefined();
    }
  });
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
      decode({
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
      decode({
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

  it("counts string bounds in UTF-8 bytes", () => {
    expect(decode({ ...minimal, message: "é".repeat(2048) })).toBeDefined();
    expect(decode({ ...minimal, message: "é".repeat(2048) + "a" })).toBeUndefined();
    expect(decode({ ...minimal, reason: "a".repeat(65) })).toBeUndefined();
    expect(
      decode({ ...minimal, upstream: { service: "x", message: "é".repeat(256) } }),
    ).toBeDefined();
    expect(
      decode({ ...minimal, upstream: { service: "x", message: "é".repeat(256) + "a" } }),
    ).toBeUndefined();
  });

  // RFC 8259 section 8.2: an unpaired surrogate is no Unicode text, and Go's DecodeEnvelope refuses it.
  it("refuses a lone surrogate anywhere in the body", () => {
    expect(decode({ ...minimal, message: "a\ud800" })).toBeUndefined();
    expect(decode({ ...minimal, remediation: "\udc00b" })).toBeUndefined();
    expect(decode({ ...minimal, extra: { "\udc00": 1 } })).toBeUndefined();
    expect(decode({ ...minimal, extra: [["\ud800"]] })).toBeUndefined();
    expect(decode({ ...minimal, message: "\ud83d\ude00" })).toBeDefined();
  });

  it("refuses retry_after_ms and upstream.status off their integer ranges", () => {
    expect(decode({ ...minimal, retry_after_ms: Number.MAX_SAFE_INTEGER + 2 })).toBeUndefined();
    expect(decode({ ...minimal, retry_after_ms: -0 })?.retry_after_ms).toBe(0);
    for (const status of [99, 600, 401.5]) {
      expect(
        decode({ ...minimal, upstream: { service: "x", status, message: "" } }),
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
        message: "The value is outside the field's range.",
        range: { min: 1, max: 8, of: "items" },
      },
    ]);
  });

  it("drops members outside the range and answers -0 as 0", () => {
    expect(decode(field({ min: -0, of: "value", step: 2 }))).toStrictEqual({
      ...minimal,
      fields: [
        { path: "tags", code: "range", message: "1 to 8 items", range: { min: 0, of: "value" } },
      ],
    });
  });

  it("answers bounds at ±(2^53 - 1) and refuses one past them", () => {
    const max = Number.MAX_SAFE_INTEGER;
    expect(decode(field({ min: -max, max, of: "value" }))).toBeDefined();
    expect(decode(field({ max: max + 1, of: "value" }))).toBeUndefined();
    expect(decode(field({ min: -max - 1, of: "value" }))).toBeUndefined();
  });

  it("refuses a range on any code but range", () => {
    expect(
      decode({
        ...minimal,
        fields: [{ path: "a", code: "pattern", message: "x", range: { max: 8, of: "bytes" } }],
      }),
    ).toBeUndefined();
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
    expect(decode(withDetail(detail))?.detail).toStrictEqual(detail);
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
      expect(decode(withDetail({ msg: `a${r}b` })), JSON.stringify(r)).toBeUndefined();
      expect(decode(withDetail({ [`a${r}`]: 1 })), JSON.stringify(r)).toBeUndefined();
    }
    expect(decode(withDetail({ msg: "a\u00a0b\u200d" }))).toBeDefined();
  });

  it("counts a string's bound in UTF-8 bytes, in arrays and member names too", () => {
    expect(decode(withDetail({ msg: "é".repeat(256) }))).toBeDefined();
    expect(decode(withDetail({ msg: "é".repeat(256) + "a" }))).toBeUndefined();
    expect(decode(withDetail({ list: ["é".repeat(256) + "a"] }))).toBeUndefined();
    expect(decode(withDetail({ ["é".repeat(256) + "a"]: 1 }))).toBeUndefined();
  });

  it("holds nesting to 8 deep, the detail object being the first", () => {
    // Eight containers, alternating, with an object outermost.
    let deep: unknown = {};
    for (let i = 1; i < 8; i++) {
      deep = i % 2 === 1 ? { a: deep } : [deep];
    }
    expect(decode(withDetail(deep))).toBeDefined();
    expect(decode(withDetail({ d: deep }))).toBeUndefined();
    expect(decode(withDetail({ d: [1, [2]] }))).toBeDefined();
  });

  it("holds an object to 100 members and an array to 100 items", () => {
    const members = (n: number): Record<string, number> =>
      Object.fromEntries(Array.from({ length: n }, (_, i) => [`m${String(i)}`, i]));
    expect(decode(withDetail(members(100)))).toBeDefined();
    expect(decode(withDetail(members(101)))).toBeUndefined();
    expect(decode(withDetail({ l: Array<number>(100).fill(1) }))).toBeDefined();
    expect(decode(withDetail({ l: Array<number>(101).fill(1) }))).toBeUndefined();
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
    expect(decode(withDetail(four))).toBeDefined();
    const pad = { ...four, e: "x".repeat(MAX_DETAIL_BYTES - 4029 - 7) };
    expect(size(pad)).toBe(MAX_DETAIL_BYTES);
    expect(decode(withDetail(pad))).toBeDefined();
    expect(decode(withDetail({ ...pad, e: pad.e + "x" }))).toBeUndefined();
  });

  // An integer-valued number whose token it does not spell reaches the detail as NaN, which every
  // typed number, integer or string check refuses, as wiregen's client refuses it in a body.
  const head = `"code":"not_found","message":"No such row.","remediation":"Check the id.","request_id":"req-1"`;
  it.each([
    ["an integer past 2^53", "9007199254740993", Number.NaN],
    ["a fraction that rounds onto an integer", "503.00000000000001", Number.NaN],
    ["an exponent that rounds onto an integer", "5.0300000000000001e2", Number.NaN],
    ["an exact integer", "503", 503],
    ["an exact integer in exponent form", "5.03e2", 503],
    ["a fraction", "1.5", 1.5],
  ])("hands the decoder %s (%s) as %s, in an object and an array", (_name, token, want) => {
    const env = decodeBody(`{${head},"detail":{"n":${token},"l":[${token}]}}`);
    expect(env?.detail).toStrictEqual({ n: want, l: [want] });
  });

  it("leaves a mark that a typed integer decoder refuses", () => {
    // wiregen's emitted checkRange (wiregen/emitters.go).
    const checkRange = (v: unknown): unknown => {
      if (!Number.isSafeInteger(v)) {
        throw new TypeError("expected an integer");
      }
      return v;
    };
    const detail = decodeBody(`{${head},"detail":{"status":503.00000000000001}}`)?.detail;
    expect(() => checkRange(detail?.["status"])).toThrow(TypeError);
  });
});

describe("SCHEMA_FIELD_CODES", () => {
  it("lists Go's FieldCodes in its order", () => {
    expect(SCHEMA_FIELD_CODES).toEqual(JSON.parse(fieldCodesFile));
  });

  it("cannot be changed at run time", () => {
    expect(Object.isFrozen(SCHEMA_FIELD_CODES)).toBe(true);
  });

  // errcode's eight field codes, duplicate last.
  it("holds errcode's eight codes", () => {
    expect(SCHEMA_FIELD_CODES).toHaveLength(8);
    expect(SCHEMA_FIELD_CODES.at(-1)).toBe("duplicate");
  });
});

// Go's exactDecimal, whose verdicts envelope_test.go's decodeInteger cases hold too.
describe("exactSafeInteger", () => {
  it.each([
    ["0", 0],
    ["-0", 0],
    ["1500", 1500],
    ["1.5e3", 1500],
    ["15e2", 1500],
    ["1.000", 1],
    [`1.${"0".repeat(401)}`, 1],
    ["0e400", 0],
    ["9007199254740991", 9007199254740991],
    ["-9007199254740991", -9007199254740991],
    ["9007199254740993", undefined],
    ["9007199254740993e0", undefined],
    ["1.00000000000000001", undefined],
    ["1.5", undefined],
    ["1e-1", undefined],
    ["1e17", undefined],
    ["1e10001", undefined],
    ["0e99999999999999999999", undefined],
    ["0e-9223372036854775808", 0],
    ["0e9223372036854775808", undefined],
  ])("reads %s as %s", (token, want) => {
    expect(exactSafeInteger(token)).toBe(want);
  });
});
