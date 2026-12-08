/**
 * Every code httpwire's Go catalog holds at its start, at the httpserver/v2 version this release
 * requires: httpwire's own and httpserver's.
 */
export const WIRE_CODES = [
  "account_mismatch",
  "accounts_unavailable",
  "bad_body",
  "bad_header",
  "bad_query",
  "bad_request",
  "body_too_large",
  "cross_origin_refused",
  "cursor_invalid",
  "held_limit",
  "host_not_allowed",
  "idempotency_credential_changed",
  "idempotency_in_flight",
  "idempotency_key_invalid",
  "idempotency_key_required",
  "idempotency_key_reused",
  "idempotency_key_unsupported",
  "idempotency_record_expired",
  "idempotency_record_stale",
  "idempotency_store_full",
  "if_match_invalid",
  "if_match_required",
  "internal_error",
  "internal_not_run",
  "invalid_body",
  "invalid_path",
  "loopback_only",
  "method_not_allowed",
  "not_found",
  "outcome_unknown",
  "person_required",
  "precondition_failed",
  "rate_limited",
  "sealing_key_unavailable",
  "http11_required",
  "stale_version",
  "store_unavailable",
  "timeout",
  "too_many_auth_failures",
  "ui_unbuilt",
  "unsupported_media_type",
  "upload_over_cap",
  "upgrade_required",
  "wire_mismatch",
] as const;
Object.freeze(WIRE_CODES);

/** A library code. An app's own codes come from its generated client's unions. */
export type WireCode = (typeof WIRE_CODES)[number];
