// Package callgate is the one gate every call to an upstream service passes.
// It decides before anything is sent whether a call may go, learns from each
// answer the app's classifier reads, and tells whether a failed write may have
// run.
//
// A [Gate] serves one service, and a [Set] keeps one gate per connected
// account. [Binding.Call] runs a read and [Binding.Act] a write, which its fn
// sends at most once: the gate cannot see a retry inside fn. A client under a
// gate runs with httpclient's retry off, because the gate's hold is the retry
// policy. The app calls [Cooldowns.Check] and [Cooldowns.Start] under the
// item's lock, so no second request passes Check before the first starts its
// cooldown.
//
// # GitHub answers
//
// A GitHub classifier reads the answer, never Budget:
//
//   - A secondary limit (its message, or any Retry-After) is Limited with no
//     Pool: the connection waits for RetryAfter, else Reset when remaining
//     is 0, else the curve from one minute.
//   - A primary limit (remaining 0, not secondary) is Limited with the
//     answer's Pool and Reset, holding that pool alone.
//   - Any other 429 is Limited on the curve.
//   - A 401 is Refused and Attributed, which disables the credential.
//   - A 403 with none of those signals, or a 404, is OK with the error.
//
// The gate does not count GitHub's other secondary limits (100 concurrent
// requests, 900 REST and 2,000 GraphQL points per minute, 2,000 OAuth token
// requests per hour); a breach arrives as a secondary limit. See
// [Classifying GitHub answers].
//
// [Classifying GitHub answers]: https://github.com/cplieger/go/blob/main/callgate/docs/github.md
package callgate
