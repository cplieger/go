import { parseJSON } from "./json.js";

/** One refused field: its path in the request, its code and the server's sentence for that code. */
export interface EnvelopeField {
  /** The field's path: dotted members in the row's case, each with optional `[...]` elements (a list index, an item's id or a map key), or a query key. */
  path: string;
  /** A `SCHEMA_FIELD_CODES` code, or a code of the row's error union whose remediation is the message. */
  code: string;
  /** One fixed sentence per field code, or the remediation of a row code. */
  message: string;
  /** The bound the value broke, on a `range` code only. */
  range?: EnvelopeRange;
}

/** What a field range's bounds count. */
export const RANGE_UNITS = ["value", "characters", "bytes", "items"] as const;
Object.freeze(RANGE_UNITS);

/** The bound a `range` field broke; a missing min or max is unbounded on that side. */
export interface EnvelopeRange {
  /** The least allowed, a safe integer at most max. */
  min?: number;
  /** The most allowed, a safe integer. */
  max?: number;
  /** What min and max count: the value itself, or its characters, UTF-8 bytes or items. */
  of: (typeof RANGE_UNITS)[number];
}

/**
 * errcode's eight field codes, each written with a fixed message; a field may also carry a code of
 * its row's error union.
 */
export const SCHEMA_FIELD_CODES = [
  "malformed",
  "required",
  "unknown",
  "enum",
  "union",
  "range",
  "pattern",
  "duplicate",
] as const;
Object.freeze(SCHEMA_FIELD_CODES);

/** A refusal's body, as `decodeEnvelope` answers it. */
export interface ErrorEnvelope {
  /** The refusal's code, one of the row's error union. */
  code: string;
  /** A sentence for the user, in the server's words. */
  message: string;
  /** What the user can do next, the catalog's text for `code`. */
  remediation: string;
  /** The id of the request that wrote this refusal, which a replay keeps from the first run. */
  request_id: string;
  /** A finer machine reason under `code`, in the code grammar. */
  reason?: string;
  /** Each refused field, when the refusal names fields. */
  fields?: readonly EnvelopeField[];
  /** How long to wait before a retry, in milliseconds. */
  retry_after_ms?: number;
  /** What another service said. Untrusted: show it only as quoted text under the app's own sentence. */
  upstream?: { service: string; status?: number; message: string };
  /** The code's typed detail, one JSON object of the type the server declares for `code`, an integer whose token rounds held as NaN. Untrusted text, as upstream's is. */
  detail?: Readonly<Record<string, unknown>>;
}

// The bounds the Go writer and DecodeEnvelope hold too; string lengths are UTF-8 bytes.
const MAX_STRING = 4096;
const MAX_REASON = 64;
const MAX_FIELDS = 100;
const MAX_UPSTREAM_MESSAGE = 512;
/**
 * The most bytes an error body may take, Go's MaxEnvelopeBytes: a reader stops at it and answers
 * the body unreadable, and decodeEnvelope refuses a longer one before parsing it.
 */
export const MAX_ENVELOPE_BYTES = 65536;
/** The most UTF-8 bytes `JSON.stringify` of an envelope's detail may take. */
export const MAX_DETAIL_BYTES = 4096;
const MAX_DETAIL_DEPTH = 8;

const CODE = /^[a-z0-9_]+$/;
const utf8 = new TextEncoder();

type Members = Readonly<Record<string, unknown>>;
// The members whose number token parseJSON found inexact, by the object holding them.
type Rounded = WeakMap<object, Set<string>>;

function isObject(v: unknown): v is Members {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function str(o: Members, name: string, limit: number): string | undefined {
  if (!Object.hasOwn(o, name)) {
    return undefined;
  }
  const v = o[name];
  return typeof v === "string" && utf8.encode(v).length <= limit ? v : undefined;
}

function code(o: Members, name: string, limit: number): string | undefined {
  const v = str(o, name, limit);
  return v !== undefined && CODE.test(v) ? v : undefined;
}

function integer(
  o: Members,
  name: string,
  lo: number,
  hi: number,
  rounded: Rounded,
): number | undefined {
  const v = o[name];
  if (
    typeof v !== "number" ||
    !Number.isInteger(v) ||
    v < lo ||
    v > hi ||
    rounded.get(o)?.has(name) === true
  ) {
    return undefined;
  }
  // -0 answers 0, as Go's integer conversion does.
  return v === 0 ? 0 : v;
}

function decodeFields(v: unknown, rounded: Rounded): EnvelopeField[] | undefined {
  if (!Array.isArray(v) || v.length > MAX_FIELDS) {
    return undefined;
  }
  const out: EnvelopeField[] = [];
  for (const item of v as readonly unknown[]) {
    if (!isObject(item)) {
      return undefined;
    }
    const path = str(item, "path", MAX_STRING);
    const c = str(item, "code", MAX_STRING);
    const message = str(item, "message", MAX_STRING);
    if (path === undefined || c === undefined || message === undefined) {
      return undefined;
    }
    const f: EnvelopeField = { path, code: c, message };
    if (Object.hasOwn(item, "range")) {
      const r = decodeRange(item["range"], c, rounded);
      if (r === undefined) {
        return undefined;
      }
      f.range = r;
    }
    out.push(f);
  }
  return out;
}

function decodeRange(v: unknown, fieldCode: string, rounded: Rounded): EnvelopeRange | undefined {
  if (fieldCode !== "range" || !isObject(v)) {
    return undefined;
  }
  const of = v["of"];
  if (!Object.hasOwn(v, "of") || !RANGE_UNITS.some((u) => u === of)) {
    return undefined;
  }
  const r: EnvelopeRange = { of: of as EnvelopeRange["of"] };
  for (const name of ["min", "max"] as const) {
    if (Object.hasOwn(v, name)) {
      const n = integer(v, name, -Number.MAX_SAFE_INTEGER, Number.MAX_SAFE_INTEGER, rounded);
      if (n === undefined) {
        return undefined;
      }
      r[name] = n;
    }
  }
  return r.min !== undefined && r.max !== undefined && r.min > r.max ? undefined : r;
}

// The runes Go's textsafe.IsUnsafeSingleLine names: C0, DEL, C1, the bidi controls and the
// line separators, which the Go writer turns into spaces.
function unsafeRune(c: number): boolean {
  return (
    c < 0x20 ||
    (c >= 0x7f && c <= 0x9f) ||
    c === 0x61c ||
    c === 0x200e ||
    c === 0x200f ||
    (c >= 0x202a && c <= 0x202e) ||
    (c >= 0x2066 && c <= 0x2069) ||
    c === 0x2028 ||
    c === 0x2029
  );
}

/**
 * @internal s as the Go writer cleans an upstream message: each unsafeRune a space, and past cap
 * UTF-8 bytes cut on a code point boundary to end in "…" within the cap.
 */
export function singleLine(s: string, cap: number): string {
  let clean = "";
  for (const ch of s) {
    clean += unsafeRune(ch.codePointAt(0) ?? 0) ? " " : ch;
  }
  if (utf8.encode(clean).length <= cap) {
    return clean;
  }
  let out = "";
  let n = utf8.encode("…").length;
  for (const ch of clean) {
    n += utf8.encode(ch).length;
    if (n > cap) {
      break;
    }
    out += ch;
  }
  return out + "…";
}

function detailString(s: string): boolean {
  if (!s.isWellFormed()) {
    return false;
  }
  for (let i = 0; i < s.length; i++) {
    if (unsafeRune(s.charCodeAt(i))) {
      return false;
    }
  }
  return utf8.encode(s).length <= MAX_UPSTREAM_MESSAGE;
}

/**
 * Answers v when it holds the detail bounds the Go writer cleans to: one object, every
 * string and member name well-formed UTF-16 and one line of at most 512 UTF-8 bytes, every number
 * finite, at most 100 members per object and
 * 100 items per array, nesting at most 8 deep, and JSON.stringify(v) at most MAX_DETAIL_BYTES
 * UTF-8 bytes; else undefined. It walks with its own stack, as wellFormed does. A member or item
 * holding an integer whose token was rounded is answered as NaN, a value no typed decoder takes.
 */
function boundDetail(v: unknown, rounded: Rounded): Members | undefined {
  if (!isObject(v)) {
    return undefined;
  }
  const marked: object[] = [];
  const stack: [unknown, number][] = [[v, 1]];
  for (let top = stack.pop(); top !== undefined; top = stack.pop()) {
    const [x, depth] = top;
    if (typeof x === "string") {
      if (!detailString(x)) {
        return undefined;
      }
    } else if (typeof x === "number" && !Number.isFinite(x)) {
      return undefined;
    } else if (Array.isArray(x) || isObject(x)) {
      const entries = Array.isArray(x)
        ? (x as readonly unknown[]).map((item): [string, unknown] => ["", item])
        : Object.entries(x);
      if (depth > MAX_DETAIL_DEPTH || entries.length > MAX_FIELDS) {
        return undefined;
      }
      if (rounded.has(x)) {
        marked.push(x);
      }
      for (const [k, item] of entries) {
        if (!detailString(k)) {
          return undefined;
        }
        stack.push([item, depth + 1]);
      }
    }
  }
  if (utf8.encode(JSON.stringify(v)).length > MAX_DETAIL_BYTES) {
    return undefined;
  }
  for (const holder of marked) {
    const h = holder as Record<string, unknown>;
    for (const key of rounded.get(holder) ?? []) {
      if (Number.isInteger(h[key])) {
        h[key] = Number.NaN;
      }
    }
  }
  return v;
}

function decodeUpstream(v: unknown, rounded: Rounded): ErrorEnvelope["upstream"] {
  if (!isObject(v)) {
    return undefined;
  }
  const service = code(v, "service", MAX_STRING);
  const message = str(v, "message", MAX_UPSTREAM_MESSAGE);
  if (service === undefined || message === undefined) {
    return undefined;
  }
  if (!Object.hasOwn(v, "status")) {
    return { service, message };
  }
  const status = integer(v, "status", 100, 599, rounded);
  return status === undefined ? undefined : { service, status, message };
}

/**
 * Reports whether every string and member name under v is well-formed UTF-16, as Go's
 * decoders require of a body's bytes (RFC 8259 section 8.2). It walks with its own stack, since
 * JSON.parse admits nesting deep enough to overflow a recursive walk.
 */
function wellFormed(v: unknown): boolean {
  const stack: unknown[] = [v];
  while (stack.length > 0) {
    const x = stack.pop();
    if (typeof x === "string") {
      if (!x.isWellFormed()) {
        return false;
      }
    } else if (Array.isArray(x)) {
      for (const item of x as readonly unknown[]) {
        stack.push(item);
      }
    } else if (isObject(x)) {
      for (const [k, item] of Object.entries(x)) {
        if (!k.isWellFormed()) {
          return false;
        }
        stack.push(item);
      }
    }
  }
  return true;
}

/**
 * Decodes an error body's bytes by the Go DecodeEnvelope's rules: at most MAX_ENVELOPE_BYTES of
 * one JSON object of UTF-8 text, each member named once per object, every member within the
 * bounds above and written as its type. A null member breaks its rule and an unknown one is
 * dropped; anything else answers undefined.
 */
export function decodeEnvelope(body: BufferSource): ErrorEnvelope | undefined {
  if (body.byteLength > MAX_ENVELOPE_BYTES) {
    return undefined;
  }
  const rounded: Rounded = new WeakMap();
  let v: unknown;
  try {
    v = parseJSON(body, (holder, key) => {
      rounded.set(holder, (rounded.get(holder) ?? new Set()).add(key));
    });
  } catch {
    return undefined;
  }
  if (!isObject(v) || !wellFormed(v)) {
    return undefined;
  }
  const c = code(v, "code", MAX_STRING);
  const message = str(v, "message", MAX_STRING);
  const remediation = str(v, "remediation", MAX_STRING);
  const requestId = str(v, "request_id", MAX_STRING);
  if (
    c === undefined ||
    message === undefined ||
    remediation === undefined ||
    requestId === undefined
  ) {
    return undefined;
  }
  const env: ErrorEnvelope = { code: c, message, remediation, request_id: requestId };
  if (Object.hasOwn(v, "reason")) {
    const reason = code(v, "reason", MAX_REASON);
    if (reason === undefined) {
      return undefined;
    }
    env.reason = reason;
  }
  if (Object.hasOwn(v, "fields")) {
    const fields = decodeFields(v["fields"], rounded);
    if (fields === undefined) {
      return undefined;
    }
    env.fields = fields;
  }
  if (Object.hasOwn(v, "retry_after_ms")) {
    const ms = integer(v, "retry_after_ms", 0, Number.MAX_SAFE_INTEGER, rounded);
    if (ms === undefined) {
      return undefined;
    }
    env.retry_after_ms = ms;
  }
  if (Object.hasOwn(v, "upstream")) {
    const upstream = decodeUpstream(v["upstream"], rounded);
    if (upstream === undefined) {
      return undefined;
    }
    env.upstream = upstream;
  }
  if (Object.hasOwn(v, "detail")) {
    const detail = boundDetail(v["detail"], rounded);
    if (detail === undefined) {
      return undefined;
    }
    env.detail = detail;
  }
  return env;
}
