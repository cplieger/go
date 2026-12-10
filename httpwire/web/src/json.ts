/** The deepest nesting Go's jsontext reads; one more array or object is refused there and here. */
const MAX_DEPTH = 10000;

/**
 * @internal Parses body as Go's strictJSON reads it: UTF-8 text with no byte order mark (RFC 8259
 * section 8.1) naming each member once per object (RFC 7493 section 2.3), nested at most 10,000
 * deep. It reads iteratively, so its work follows body's length. It calls inexact with the holder
 * and key of each number whose token is not exactly the safe integer it parses to. Anything else
 * that is no JSON throws, as does whatever inexact throws.
 */
export function parseJSON(
  body: BufferSource,
  inexact: (holder: object, key: string) => void,
): unknown {
  const text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(body);
  return new Reader(text).document(inexact);
}

interface Open {
  readonly holder: Record<string, unknown> | unknown[];
  readonly names: Set<string> | undefined; // undefined for an array
  key: string;
}

const NUMBER = /-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?/y;
const HEX4 = /^[0-9a-fA-F]{4}$/;
const ESCAPES = new Map([
  ['"', '"'],
  ["\\", "\\"],
  ["/", "/"],
  ["b", "\b"],
  ["f", "\f"],
  ["n", "\n"],
  ["r", "\r"],
  ["t", "\t"],
]);

class Reader {
  private i = 0;
  private readonly text: string;

  constructor(text: string) {
    this.text = text;
  }

  document(inexact: (holder: object, key: string) => void): unknown {
    const stack: Open[] = [];
    for (;;) {
      this.space();
      let v: unknown;
      let token: string | undefined;
      const c = this.text[this.i];
      if (c === "{" || c === "[") {
        if (stack.length >= MAX_DEPTH) {
          throw new SyntaxError(`nested deeper than ${MAX_DEPTH}`);
        }
        this.i++;
        this.space();
        const open: Open =
          c === "{"
            ? { holder: {}, names: new Set(), key: "" }
            : { holder: [], names: undefined, key: "" };
        if (this.text[this.i] !== (c === "{" ? "}" : "]")) {
          stack.push(open);
          this.name(open);
          continue;
        }
        this.i++;
        v = open.holder;
      } else if (c === '"') {
        v = this.string();
      } else {
        [v, token] = this.scalar();
      }
      for (;;) {
        const top = stack.at(-1);
        if (top === undefined) {
          this.space();
          if (this.i !== this.text.length) {
            throw new SyntaxError("text after the value");
          }
          return v;
        }
        if (Array.isArray(top.holder)) {
          top.key = String(top.holder.length);
          top.holder.push(v);
        } else {
          // defineProperty keeps a member named __proto__ an own member, as JSON.parse does.
          Object.defineProperty(top.holder, top.key, {
            value: v,
            writable: true,
            enumerable: true,
            configurable: true,
          });
        }
        if (token !== undefined && exactSafeInteger(token) !== v) {
          inexact(top.holder, top.key);
        }
        token = undefined;
        this.space();
        const next = this.text[this.i++];
        if (next === ",") {
          this.name(top);
          break;
        }
        if (next !== (top.names === undefined ? "]" : "}")) {
          throw new SyntaxError("an array or object not closed");
        }
        stack.pop();
        v = top.holder;
      }
    }
  }

  // name reads an object member's name and colon; it does nothing in an array.
  private name(open: Open): void {
    if (open.names === undefined) {
      return;
    }
    this.space();
    if (this.text[this.i] !== '"') {
      throw new SyntaxError("a member name is no string");
    }
    const name = this.string();
    if (open.names.has(name)) {
      throw new SyntaxError("a member named twice");
    }
    open.names.add(name);
    open.key = name;
    this.space();
    if (this.text[this.i++] !== ":") {
      throw new SyntaxError("no colon after a member name");
    }
  }

  private scalar(): [unknown, string | undefined] {
    for (const [word, v] of [
      ["true", true],
      ["false", false],
      ["null", null],
    ] as const) {
      if (this.text.startsWith(word, this.i)) {
        this.i += word.length;
        return [v, undefined];
      }
    }
    NUMBER.lastIndex = this.i;
    const m = NUMBER.exec(this.text);
    if (m === null) {
      throw new SyntaxError("no JSON value");
    }
    this.i += m[0].length;
    return [Number(m[0]), m[0]];
  }

  private string(): string {
    let out = "";
    let from = ++this.i;
    for (;;) {
      const c = this.text.charCodeAt(this.i);
      if (Number.isNaN(c) || c < 0x20) {
        throw new SyntaxError("a string not closed, or a control character in one");
      }
      if (c === 0x22) {
        out += this.text.slice(from, this.i++);
        return out;
      }
      if (c !== 0x5c) {
        this.i++;
        continue;
      }
      out += this.text.slice(from, this.i);
      const e = this.text[this.i + 1] ?? "";
      const hex = this.text.slice(this.i + 2, this.i + 6);
      if (e === "u" && HEX4.test(hex)) {
        out += String.fromCharCode(parseInt(hex, 16));
        this.i += 6;
      } else if (ESCAPES.has(e)) {
        out += ESCAPES.get(e) ?? "";
        this.i += 2;
      } else {
        throw new SyntaxError("a bad escape");
      }
      from = this.i;
    }
  }

  private space(): void {
    while (" \t\n\r".includes(this.text[this.i] ?? "x")) {
      this.i++;
    }
  }
}

const MAX_EXPONENT = 10000; // Go's exactDecimal refuses a larger exponent
const INT64_MAX = "9223372036854775807"; // strconv.Atoi's bound on a 64-bit build

/**
 * @internal Answers the safe integer a JSON number token is exactly, read from its digits alone
 * as Go's exactDecimal reads them: 1.5e3 is 1500 and 1.000 is 1, while 1.00000000000000001,
 * 9007199254740993 and an exponent past strconv.Atoi's range answer undefined.
 */
export function exactSafeInteger(token: string): number | undefined {
  const m = /^(-?)(\d+)(?:\.(\d+))?(?:[eE]([+-]?)(\d+))?$/.exec(token);
  if (m === null) {
    return undefined;
  }
  const expDigits = (m[5] ?? "0").replace(/^0+(?=\d)/, "");
  const atoiMax = m[4] === "-" ? "9223372036854775808" : INT64_MAX;
  if (
    expDigits.length > atoiMax.length ||
    (expDigits.length === atoiMax.length && expDigits > atoiMax)
  ) {
    return undefined;
  }
  const frac = m[3] ?? "";
  const digits = ((m[2] ?? "") + frac).replace(/^0+/, "");
  if (digits === "") {
    return 0;
  }
  let end = digits.length;
  while (digits.charCodeAt(end - 1) === 48) {
    end--;
  }
  const trimmed = digits.slice(0, end);
  const sign = m[4] === "-" ? -1 : 1;
  const exp = sign * Number(expDigits) - frac.length + (digits.length - trimmed.length);
  if (exp < 0 || exp > MAX_EXPONENT || trimmed.length + exp > 16) {
    return undefined;
  }
  const n = Number(trimmed + "0".repeat(exp));
  if (n > Number.MAX_SAFE_INTEGER) {
    return undefined;
  }
  return m[1] === "-" ? -n : n;
}
