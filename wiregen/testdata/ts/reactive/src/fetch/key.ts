/** @internal httpwire's idempotency key grammar: 22 to 255 base64url characters. */
export const KEY = /^[A-Za-z0-9_-]{22,255}$/;

/** A random UUIDv4, canonical lowercase; `crypto.getRandomValues` works outside a secure context. */
export function newIdempotencyKey(): string {
  const b = crypto.getRandomValues(new Uint8Array(16));
  b[6] = ((b[6] ?? 0) & 0x0f) | 0x40;
  b[8] = ((b[8] ?? 0) & 0x3f) | 0x80;
  const hex = Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}
