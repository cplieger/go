// Package httpclient is a resilient outbound-HTTP toolkit: transient-error
// classification, retries over one jittered exponential backoff loop,
// Retry-After parsing, status mapping, errors safe to log, body helpers,
// custom-CA TLS transports with their CA-file read, and redirect
// allowlists. They live together because they compose into one
// [net/http.Client]. The revalidation cache that composes with them is the
// httpcache module (github.com/cplieger/go/httpcache/v2).
//
// # Retry doors
//
// Three entry points share one option vocabulary and one backoff progression,
// and passing an option to the wrong door does not compile:
//
//   - [Do] retries a typed operation. You build the requests and keep the
//     typed result.
//   - [GetBytes] is a bounded-bytes GET with redacted diagnostics. It owns the
//     request, the body cap and the close.
//   - [NewRetryRoundTripper] retries transparently beneath any client, under a
//     [TransportConfig].
//
// [New] and [NewRetry] build clients with a redirect policy in place. [New],
// [Transport], [CATransport] and a retry round tripper with no base dial
// every host direct unless [WithProxy] passes a proxy, which
// [HomeProxyFunc] or [ProxyFunc] builds from the app's proxy settings; httpclient never reads the
// environment. An [Observer], set with [WithObserver] or
// TransportConfig.Observer, receives each door's attempts and outcome.
//
// # Errors
//
// [IsTransient] decides retryability, extended through the [Transient] and
// [RetryAfterHint] interfaces or [MarkTransient]. [Permanent] marks an error
// non-retryable. A context deadline is the total budget and is never retried,
// while [AttemptTimeout] marks the end of one attempt, which is.
// For every non-2xx status, [CheckStatus] and [GetBytes] return an error whose
// chain holds a *[StatusError], matched with errors.As or with errors.Is
// against [ErrUnauthorized], [ErrForbidden], [ErrRateLimited] and
// [ErrServerError].
//
// # Secrets
//
// [LogSafeError] keeps a URL and every word of an error from outside out of what
// you log, and [GetBytes] never logs or returns a raw URL. A text of the server's,
// such as the body of an error, can quote the key you sent: take it out with
// github.com/cplieger/go/core/textsafe, whose functions take your secrets.
//
// The README groups the API by task and pkg.go.dev lists every identifier.
// docs/retries.md, docs/timeouts.md, docs/responses.md and
// docs/security-model.md hold the full contracts.
package httpclient
