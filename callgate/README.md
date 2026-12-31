# callgate

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/callgate.svg)](https://pkg.go.dev/github.com/cplieger/go/callgate) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=callgate%2Fgo.mod)](https://github.com/cplieger/go/blob/main/callgate/go.mod)

callgate gives your Go app one gate per upstream service, which every call to that service passes. The gate refuses calls while a rate limit holds, naming when it ends, stops sending a refused credential and tells you whether a failed write may have run.

It replaces the backoff, pause and disable rules each client otherwise writes for itself. It depends on the [httpclient](https://github.com/cplieger/go/tree/main/httpclient), [masked](https://github.com/cplieger/go/tree/main/core/masked), [slogx](https://github.com/cplieger/go/tree/main/core/slogx), [urlform](https://github.com/cplieger/go/tree/main/core/urlform) and [errcode](https://github.com/cplieger/go/tree/main/core/errcode) modules, and only its callwire package imports [httpwire](https://github.com/cplieger/go/tree/main/httpwire). It is licensed under Apache-2.0.

## Why use it

callgate is built for Go services that call APIs they do not run, such as a forge, an indexer or a subtitle site, from a person's press and from their own loops.

- A rate-limit answer holds the pool it names, or the whole service, until the end the answer states, else on a curve from one to fifteen minutes.
- A refused credential waits 5 and then 30 minutes, and the third refusal in a row disables it durably. It is kept off in memory while its record cannot be saved, and comes back through a passing connection test or when your app forgets it. Each credential has its own record, so a refused token never blocks or clears its siblings.
- A person's call goes first and passes the cooldowns and pacing your background calls meet.
- A failed write tells you whether it may have run, so you never send a merge or a grab twice.
- A write cap and a response-time cap keep you under an upstream's content and CPU limits.

Consider the [httpcache](https://github.com/cplieger/go/tree/main/httpcache) module if your upstream answers `304 Not Modified`, because callgate's `Cache` keeps values for a fixed time and never revalidates.

## Install

```sh
go get github.com/cplieger/go/callgate@latest
```

## Usage

```go
dests, refused := callgate.ParseDestinations([]string{"http://sonarr:8989/api/v3/"})
serveCondition(refused) // the positions of the entries it dropped
gate, err := callgate.New(callgate.Config{
    Service:      "sonarr",
    Destinations: dests,    // where the key may be sent
    Classify:     classify, // reads your client's errors as callgate.Answer values
    Disables:     store,    // keeps the refused-credential records across restarts
})
if err != nil {
    return err
}
b := gate.Bind(ctx, apiKey)
err = b.Call(ctx, callgate.Person, func(ctx context.Context) error {
    return client.Rescan(ctx, id)
})
```

A client library that sends on its own transport takes the gate inside its retry layer: forgeapi v3 takes `gate.Wrap` through `WithAttemptObserver`, and the client is built with its retries off (`forgeapi.WithRetries(0)`), since the gate's hold is the retry policy.

```go
client, err := github.New(conn, forgeapi.WithAttemptObserver(gate.Wrap), forgeapi.WithRetries(0))
```

A hook that hands the gate no `*http.Request` calls `Admit` before each attempt, `Admitted.Headers` when its headers arrive and `Admitted.Done` after it. [A client library's attempt hook](docs/actions.md#a-client-librarys-attempt-hook) has all three.

The package examples on pkg.go.dev show a held service, a write's outcome and its re-read, and the per-item cooldown, and `go test` keeps them true. The callwire package's examples show a refusal's wire answer and the codes its Adapter declares.

## API

- Gates: `New` with its `Config`, `ParseDestinations` for its `Destinations`, `Bind`, `Binding.Call`, `Probe`, `Forget`, `State`, `Binding.State` and `Reconfigure`.
- Attempts: `Wrap` for each attempt, which the holds, the write cap and the time cap read, and `Admit` with its `Attempt`, `Admitted.Headers` and `Admitted.Done` for each attempt a client library's own hook reports.
- Gate sets: `Set` with `Add`, `Get`, `Remove`, `Forget` and `Close`, `ForgetRecord` for a key no set holds, and `InGroup` for one App's gates.
- Writes: `Binding.Act`, `OutcomeOf`, `Settle`, and `Cooldowns` with `Clear` and `ClearAll`.
- Reads: `Cache` with its options, `Forget` and `ForgetAll`, `Checker` and `ReadSource` for an item's open check.
- Errors: `*RefusedError` with its `Code` and `Until`, which `errors.Is` matches against its code's sentinel: `ErrHeld`, `ErrCooling`, `ErrCredentialWait`, `ErrCredentialDisabled`, `ErrReserve`, `ErrPaced`, `ErrWriteCapReached`, `ErrCooldownActive`, `ErrStoreUnavailable`, `ErrWriteRedirect`, `ErrDestinationRefused`, `ErrWriteUnclassified` and `ErrReleased`, or for `gate_removed` the `ErrRemoved` or `ErrClosed` its `Err` wraps; `Result.Error`, which wraps a write that may have run with `ErrOutcomeUnknown`; and `ErrActionClass`.
- HTTP answers: the [callwire](https://pkg.go.dev/github.com/cplieger/go/callgate/callwire) package's `Adapter` and `Owner` answer a refusal through httpwire, as [Refusal codes](docs/codes.md#answering-a-refusal) shows. A program that imports only callgate links neither httpwire nor httpserver, though its module graph lists them.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/callgate).

### Stable shape, and usable now

These parts have a stable shape:

- the gates: `New`, `Config`, `Bind`, `Call`, `WithPriority`, `Probe`, `Forget`, `State`, `Reconfigure` and the disable store;
- pool holds: `Config.PoolOf` and `Wrap`, which refuses an attempt on a held pool before it is sent while the other pools still send, so a download quota's 429 holds downloads alone;
- `Cache`.

These parts are usable now, and their shape may still change in a later dev tag:

- gate sets and group holds: `Set`, `ForgetRecord`, `InGroup` and `ScopeGroup`;
- the caps: `WriteCap` and `TimeCap`;
- writes and open checks: `Act`, `Config.WriteOf`, `OutcomeOf`, `Settle`, `Cooldowns`, `Checker` and `ReadSource`;
- per-attempt admission from a client library's hook: `Admit`, `Attempt`, `Admitted.Headers` and `Admitted.Done`.

An app may adopt both from this tag; what it finds while adopting the second list shapes that later tag.

## Rate limits and refused credentials

Your classifier reads each error as a `Kind`: `OK`, `Refused`, `Limited`, `Transient` or `Deferred`. The gate reads no status itself, so a 403 can mean a refused key on one upstream and a missing permission on another. Three refusals of the credential in a row disable it. A success resets the count. A hold lasts until the end the upstream states, however far out, so a weekly quota holds its pool for the rest of the week; holds live in memory only, so a restart clears a wrong one. `State()` gives the worst state for the service's row and, in `Pools`, each pool's hold and `Config.Budget` figures, so a page shows which pool is held and until when. `State().Reason` is display text; for a refused credential, `Disable` and `Status` say why and with which HTTP status. `State()` reports the newest bound credential and `Binding.State()` its own binding's, as [records per credential](docs/admission-and-learning.md#records-per-credential) describes.

`Config.Destinations` is where the credential is approved to go, built by `ParseDestinations` from entries that are each a scheme, host, port and path. A scheme and host match an entry's under ASCII case folding only, so a host with letters outside ASCII matches only an entry that spells them with the same bytes. A gate you send through `Wrap`, over your own adapter on `httpclient`, sets at least one; with none, `Wrap` refuses every attempt `destination_refused`. A gate fed only through `Admit` leaves it empty: it never sees a URL. An entry ending in `/` is a subtree: it admits its own path and every path below it at a `/`, so `https://ghe.example/api/v3/` admits `/api/v3/repos/x` and never `/api/v3x`. Any other entry is that exact path alone, such as `https://ghe.example/api/graphql`. An origin with no path is the subtree `/`. `Wrap` refuses every attempt inside no entry with `destination_refused`, inside a call or not, the first send and each redirect net/http would follow alike, so a key in a header of your client's own, such as `X-Api-Key`, never reaches another host or another path on the same host. A path with a `.` or `..` segment is inside none. A redirect into any entry is followed, except a write's redirect with a method change: that one is refused `write_redirect`, as [Writes are sent once](#writes-are-sent-once) describes. Give the upstream's base URL as the origin it answers on: an `http` address its server moves to `https` is refused too. `ParseDestinations` drops an entry that is not an absolute `http` or `https` URL with a host, or that carries userinfo, a query, a fragment or a dot segment, and returns its zero-based position, never its text, for the app to serve as the setting's condition. A broken entry never fails start: `New`, `Set.Add` and `Reconfigure` take only what it kept, and the dropped entry's attempts answer `destination_refused`. A gate whose upstream's address is set at run time changes its entries with `Reconfigure`, which keeps the gate's holds and pacing; a call already admitted is judged by the entries it was admitted under until it ends. On a redirect net/http strips userinfo from the `Referer` it sets, but keeps the query, so a client whose URL carries a credential in its query deletes `Referer` in its own `CheckRedirect`; callgate does not edit headers. [Classifying GitHub answers](docs/github.md#destinations) gives a forge's entries.

[How the gate admits and learns](docs/admission-and-learning.md) has the full order, and [Classifying GitHub answers](docs/github.md) gives the GitHub table.

## Writes are sent once

`Act` runs your write once and answers `OutcomeOK`, `OutcomeRefused` or `OutcomeUnknown`. After a 2xx the outcome is your `fn`'s reading of the answer: return an error your classifier reads as `OK` with that status, for a GraphQL `200` with errors or a merge answered not merged, and `Act` answers `OutcomeRefused` with the gate's health unchanged. An error without the status, such as an answer cut off in the middle, leaves the outcome unknown. A client under a gate runs with httpclient's retry off, for reads and writes alike: the gate's hold is the retry policy, and `fn` stops at its first error so the call learns it before any further attempt. callgate adds no retry loop either. `Settle` re-reads an unknown write to learn whether it landed. Inside `Act`, `Config.WriteOf` tells each attempt whose method is not safe as a write or not, from your client's operation table, so a `POST` that only reads, such as a GraphQL query or a token mint, is no write. An attempt it does not know is refused before it is sent. A write the upstream redirects inside `Config.Destinations` with a 307 or 308, as GitHub does for a renamed repository, is followed with its method and body, since the 307 or 308 shows it did not run; net/http resends the body only when the request has `GetBody`, which `http.NewRequest` sets for a `*bytes.Reader`, `*bytes.Buffer` or `*strings.Reader` body, so a streaming body is not followed and `fn` gets the 307 or 308 itself. A write the upstream redirects with a 301, 302 or 303, which net/http would follow as a `GET`, is refused `write_redirect` before that `GET` is sent, inside `Act` or not, and may have run, so it is `OutcomeUnknown`. So is an attempt whose method is not safe and whose fact `WriteOf` does not know, or any such attempt when `WriteOf` is nil: set `WriteOf` for a `POST` that only reads and may be redirected.

[Writes and their outcome](docs/actions.md) covers the outcome rules and the cooldowns.

## Unsupported by design

callgate has no retry loop, status table, budget reserve, counter shared across gates, persisted holds, metrics of its own or HTTP revalidation cache. [Unsupported by design](docs/non-goals.md) gives the reason for each and what to use instead.

## Documentation

- [Calling rate-limited upstreams from an app](docs/app-upstreams.md): the app's adapter, gates, holds, retries, writes and connection test.
- [How the gate admits and learns](docs/admission-and-learning.md): admission, learning, holds, state.
- [Classifying GitHub answers](docs/github.md): the GitHub classifier table.
- [Gate sets and group holds](docs/sets-and-groups.md): gates added per account.
- [Writes and their outcome](docs/actions.md): `Act`, `Settle`, cooldowns.
- [The write cap and the time cap](docs/write-cap.md): counted writes, response time.
- [The cache and open checks](docs/cache-and-open-checks.md): `Cache`, `Checker`.
- [Log lines](docs/logs.md): every line callgate writes.
- [Refusal codes](docs/codes.md): the codes a refusal carries.
- [Unsupported by design](docs/non-goals.md): what is left out.
- [Upgrading](docs/migrating.md): the edits each breaking release needs.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
