/** The header every answer carries the API's version in; a write built for a version the API does not serve answers `wire_mismatch`. */
export const WIRE_VERSION_HEADER = "Wire-Version";
/**
 * The header a client sends as `?1` on a read it starts on its own, such as the change feed's
 * re-read or catch-up, so the server counts it as a poll, not the person's activity; any other
 * value counts as activity. No row lists it: it is the wire's own, like `Wire-Version`.
 */
export const PASSIVE_HEADER = "Wire-Passive";
/**
 * The header a client the app ships sends its version in, which the server's client version floor
 * reads. No row declares it as a header of its own: it is the wire's own, like `Wire-Version`.
 */
export const CLIENT_VERSION_HEADER = "Client-Version";
/** The header a keyed write sends its key in, as an RFC 9651 String. */
export const IDEMPOTENCY_HEADER = "Idempotency-Key";
/**
 * The header every answer carries this request's id in. A refusal's `request_id` is the id of the
 * request whose run wrote it: this one's, or the first request's on a replayed answer.
 */
export const REQUEST_ID_HEADER = "X-Request-Id";

// RFC 9110 section 8.8.3's etagc with obs-text left out (section 5.5): %x21 / %x23-7E.
const TAG = /^[\x21\x23-\x7e]*$/;

/**
 * The `If-Match` value for a tag a read answered: the tag inside double quotes, one strong entity
 * tag. Undefined unless every character of `tag` is visible ASCII other than `"`.
 */
export function ifMatchHeader(tag: string): string | undefined {
  return TAG.test(tag) ? `"${tag}"` : undefined;
}
