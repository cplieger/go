/** The header every answer carries the API's wire version in; a write naming another answers `wire_mismatch`. */
export const WIRE_VERSION_HEADER = "Wire-Version";
/** The header a keyed write sends its key in, as an RFC 9651 String. */
export const IDEMPOTENCY_HEADER = "Idempotency-Key";
/**
 * The header every answer carries this request's id in. A refusal's `request_id` is the id of the request whose run wrote it:
 * this one's, or the first request's on a replayed answer.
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
