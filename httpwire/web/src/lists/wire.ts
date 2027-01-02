import { PASSIVE_HEADER } from "../headers.js";
import { FIRST_WORD_MS } from "./times.js";

const LIST_VERSION = "List-Version";
const ACCOUNT_HINT = "Account-Hint";

/** The most lists one line, call or header names. */
export const MAX_KINDS = 64;
/** The longest word, in characters: 64 lists with the longest names and versions fit. */
export const MAX_WORD = 16_384;

/** The run of the server that a version is from. */
export function runOf(version: string): string {
  return version.split(".", 1)[0] ?? "";
}

const VERSION = /^[\x20\x21\x23-\x5b\x5d-\x7e]{1,64}$/;
const ENTRY =
  /([a-z][a-z0-9_]{0,31})="([\x20\x21\x23-\x5b\x5d-\x7e]{1,64})"(?:$|[ \t]*,[ \t]*(?=[a-z]))/y;

/** The version of each list that was asked for; null for one the caller may not read. */
export type At = ReadonlyMap<string, string | null>;

/** What a page hears from whoever listens for it. */
export type Said =
  /** A word, the raw account hint of the answer it came in, and when it was heard, on the wall. */
  | { readonly at: At; readonly account: string | null; readonly heardAt: number }
  /** The line has ended, or a call has failed. */
  | { readonly lost: true }
  /** The server answered 401. */
  | { readonly out: true }
  /** The worker's sign of life. */
  | { readonly here: true };

/** The account an answer is for, as its raw header; null when it names none. */
export function accountOf(headers: Headers | undefined): string | null {
  return headers?.get(ACCOUNT_HINT) ?? null;
}

/** The raw header a read names its lists' versions in. */
export function versionHeader(headers: Headers): string | null {
  return headers.get(LIST_VERSION);
}

/** The versions in a read's header; undefined for none, too many, or anything malformed. */
export function versionsOf(headers: Headers): ReadonlyMap<string, string> | undefined {
  const text = versionHeader(headers) ?? "";
  const out = new Map<string, string>();
  ENTRY.lastIndex = 0;
  for (let end = 0; end < text.length; end = ENTRY.lastIndex) {
    const m = ENTRY.exec(text);
    if (m?.[1] === undefined || m[2] === undefined || out.size === MAX_KINDS) {
      return undefined;
    }
    out.set(m[1], m[2]);
  }
  return out.size > 0 ? out : undefined;
}

function member(v: unknown, name: string): unknown {
  return typeof v === "object" && v !== null && Object.hasOwn(v, name)
    ? (v as Record<string, unknown>)[name]
    : undefined;
}

/** What `text` says about `kinds`; undefined when it is no word. */
export function wordOf(text: string, kinds: readonly string[]): At | undefined {
  if (text.length > MAX_WORD) {
    return undefined;
  }
  let at: unknown;
  try {
    at = member(JSON.parse(text), "at");
  } catch {
    return undefined;
  }
  if (typeof at !== "object" || at === null || Array.isArray(at)) {
    return undefined;
  }
  const out = new Map<string, string | null>();
  for (const kind of kinds) {
    const v = member(at, kind);
    if (v !== undefined && !(typeof v === "string" && VERSION.test(v))) {
      return undefined;
    }
    out.set(kind, v ?? null);
  }
  return out;
}

/** Sends a passive GET that asks for `kinds`, to the page's own server whatever `href` names. */
export function request(
  href: string,
  kinds: readonly string[],
  signal: AbortSignal,
): Promise<Response> {
  const url = new URL(href);
  for (const kind of kinds) {
    url.searchParams.append("kind", kind);
  }
  return fetch(location.origin + url.pathname + url.search, {
    signal,
    cache: "no-store",
    mode: "same-origin",
    redirect: "error",
    headers: { [PASSIVE_HEADER]: "?1" },
  });
}

/** An answer's body as text, piece by piece. */
export async function* texts(res: Response): AsyncGenerator<string> {
  const reader = res.body?.getReader();
  const utf8 = new TextDecoder();
  for (;;) {
    const part = await reader?.read();
    if (part?.value === undefined) {
      return;
    }
    yield utf8.decode(part.value);
  }
}

/** Asks once with a plain call; undefined when it brought no word in time. */
export async function ask(
  href: string,
  kinds: readonly string[],
  way = new AbortController(),
): Promise<Said | undefined> {
  const limit = setTimeout(() => {
    way.abort();
  }, FIRST_WORD_MS);
  try {
    const res = await request(href, kinds, way.signal);
    if (res.status === 401) {
      return { out: true };
    }
    let text = "";
    for await (const part of texts(res)) {
      text += part;
      if (text.length > MAX_WORD) {
        return undefined;
      }
    }
    const at = res.ok ? wordOf(text, kinds) : undefined;
    return at && { at, account: accountOf(res.headers), heardAt: Date.now() };
  } catch {
    return undefined;
  } finally {
    clearTimeout(limit);
    way.abort();
  }
}
