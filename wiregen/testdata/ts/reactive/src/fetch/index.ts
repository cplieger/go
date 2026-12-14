/** Typed HTTP requests that never throw: each resolves to a result envelope, or to `null` on failure. @module */

export { createFetch } from "./instance.js";
export type { FetchInstance } from "./instance.js";

export { keyedAction } from "./action.js";
export { newIdempotencyKey } from "./key.js";
export type { KeyedAction, KeyedOutcome, KeyedSaved } from "./action.js";

export { clientRequest, configureClient } from "./client.js";
export type {
  AnswerShape,
  ClientConfig,
  ClientOpts,
  ClientResult,
  ConditionalSpec,
  EndpointSpec,
  NotModified,
} from "./client.js";

export { accountHintOf } from "./request.js";
export { accountChanged, onAccountChanged } from "./account.js";

export { parseRetryAfter, RETRY_AFTER_CAP_MS } from "./retry-after.js";

export { API_TIMEOUT_MS, withTimeout } from "./timeout.js";

export type {
  ApiErr,
  ApiOk,
  ApiResult,
  BlobRequestOptions,
  Decoder,
  FailedRequest,
  FetchConfig,
  HttpMethod,
  RedirectMode,
  RequestOptions,
} from "./types.js";
