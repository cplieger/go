// The reviver's third argument (JSON.parse source text access) is newer than the ES2024 lib.
type Reviver = (
  this: unknown,
  key: string,
  value: unknown,
  context?: { source?: string },
) => unknown;

/**
 * @internal Parses body as Go's strictJSON reads it: UTF-8 text with no byte order mark (RFC 8259
 * section 8.1) naming each member once per object (RFC 7493 section 2.3). It calls rounded with
 * the holder and key of each number whose token is an integer past 2^53 - 1 or rounds onto a safe
 * integer, where the runtime gives a reviver the token's source (Chrome 114, Firefox 135, Safari
 * 18.4, Node.js 21). Anything else that is no JSON throws, as does whatever rounded throws.
 */
export function parseJSON(
  body: BufferSource,
  rounded: (holder: object, key: string) => void,
): unknown {
  const text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(body);
  const reviver: Reviver = function (key, value, context) {
    const source = context?.source;
    if (typeof value === "number" && source !== undefined && roundsOnto(source, value)) {
      rounded(this as object, key);
    }
    return value;
  };
  const v = JSON.parse(text, reviver as Parameters<typeof JSON.parse>[1]) as unknown;
  if (repeatsName(text)) {
    throw new SyntaxError("a member named twice");
  }
  return v;
}

// An integer token past the safe range rounds onto a neighbour, as 9007199254740993 does, and a
// token that is no integer can round onto one, as 1.00000000000000001 does.
function roundsOnto(source: string, value: number): boolean {
  return Number.isSafeInteger(value)
    ? exactInteger(source) !== BigInt(value)
    : /^-?\d+$/.test(source);
}

// The exact value of a JSON number token when it is an integer, so a token rounding onto an
// integer is told apart from the integer itself.
function exactInteger(source: string): bigint | undefined {
  const m = /^(-?)(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(source);
  if (m === null) {
    return undefined;
  }
  const frac = m[3] ?? "";
  const digits = BigInt((m[2] ?? "") + frac);
  const exp = Number(m[4] ?? "0") - frac.length;
  // Past 400 the token's value is 0 or not finite, and the power would cost seconds.
  if (Math.abs(exp) > 400) {
    return digits === 0n ? 0n : undefined;
  }
  let n: bigint;
  if (exp >= 0) {
    n = digits * 10n ** BigInt(exp);
  } else {
    const p = 10n ** BigInt(-exp);
    if (digits % p !== 0n) {
      return undefined;
    }
    n = digits / p;
  }
  return m[1] === "-" ? -n : n;
}

// Reports whether an object in text names one member twice. text has passed JSON.parse, so a
// string runs to the first quote no backslash escapes, and a string is a name exactly when it
// opens an object or follows a comma inside one.
function repeatsName(text: string): boolean {
  const open: (Set<string> | undefined)[] = []; // undefined for an array
  let atName = false;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (c === '"') {
      let j = i + 1;
      while (text[j] !== '"') {
        j += text[j] === "\\" ? 2 : 1;
      }
      const names = open.at(-1);
      if (atName && names !== undefined) {
        const raw = text.slice(i, j + 1);
        const name = raw.includes("\\") ? (JSON.parse(raw) as string) : raw.slice(1, -1);
        if (names.has(name)) {
          return true;
        }
        names.add(name);
      }
      atName = false;
      i = j;
    } else if (c === "{") {
      open.push(new Set());
      atName = true;
    } else if (c === "[") {
      open.push(undefined);
    } else if (c === "}" || c === "]") {
      open.pop();
      atName = false;
    } else if (c === ",") {
      atName = open.at(-1) !== undefined;
    }
  }
  return false;
}
