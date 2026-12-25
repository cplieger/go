// Package httpclient makes HTTP calls to other services: it tells what went
// wrong, repeats what is worth repeating, and keeps addresses with keys in them
// out of logs.
//
// There are three ways to repeat a call, on one loop: [Do] repeats a function,
// [GetBytes] a GET whose body comes back as bytes, and [NewRetryRoundTripper]
// every safe request of an http.Client that other code uses.
//
// # What is repeated
//
// [IsTransient] says whether a failure is worth another try: a name that did not
// resolve, a connection refused, reset or timed out, and the statuses of
// [IsRetryableStatus]. A 429 is repeated by GetBytes and the transport, and by
// Do only with [WithRateLimitRetry]. An app marks its own errors with
// [Permanent], [MarkTransient] or [AttemptTimeout], or gives them the methods of
// [Transient] and [RetryAfterHint].
//
// The end of the caller's context is final, and the end of one attempt is not.
// Put the whole budget on the context, and the bound of one attempt on
// http.Client.Timeout, on Transport.ResponseHeaderTimeout or into
// [WithAttemptTimeout]. Under the retrying transport http.Client.Timeout spans
// all attempts, so there the bound of one belongs on the base transport.
//
// # Logs
//
// Go's *url.Error quotes the whole address, and a path or a query can hold a key
// (Plex, Discord webhooks); other errors quote what the server sent.
// [LogSafeError] gives an error a text built from what is known about it. The
// errors of GetBytes and of the retrying transport, and all an [Observer] gets,
// have been through it. The error of a client.Do of your own has not.
//
// # Redirects
//
// Go takes a header of your own, such as X-Api-Key, along to any host a redirect
// names. [New] and [NewRetry] always have a redirect policy; a client of an API
// that never redirects takes [RefuseAllRedirects].
//
// The package never reads the environment by itself: a proxy is what the app passes to
// [WithProxy], and [ProxyFunc] builds that from the usual three settings.
package httpclient
