/** The header every answer carries the API's wire version in; a write naming another answers `wire_mismatch`. */
export const WIRE_VERSION_HEADER = "Wire-Version";
/** The header a keyed write sends its key in, as an RFC 9651 String. */
export const IDEMPOTENCY_HEADER = "Idempotency-Key";
/**
 * The header every answer carries this request's id in. A refusal's `request_id` is the id of the request whose run wrote it:
 * this one's, or the first request's on a replayed answer.
 */
export const REQUEST_ID_HEADER = "X-Request-Id";

const TAG = /^[0-9a-f]{16}\.(0|[1-9][0-9]*)$/;
const MAX_REV = 2n ** 64n - 1n;

/**
 * The `If-Match` value for a tag a read answered: the tag inside double quotes, one strong entity
 * tag. Undefined unless `tag` is 16 lowercase hex characters, a dot and a decimal with no leading
 * zero of at most 2^64 - 1.
 */
export function ifMatchHeader(tag: string): string | undefined {
  const m = TAG.exec(tag);
  if (m === null || BigInt(m[1] ?? "") > MAX_REV) {
    return undefined;
  }
  return `"${tag}"`;
}
