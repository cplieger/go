# Classifying GitHub answers

This page gives the table a GitHub classifier follows to turn an answer into a callgate `Answer`, for anyone writing the classifier of a REST or GraphQL client.

## Read the answer, not the budget

GitHub sends the `x-ratelimit-*` headers with every answer and calls them "the authoritative source for your current rate limit status", which "may differ from values reported by the `GET /rate_limit` endpoint" ([REST rate limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api), "Checking the status of your rate limit"). So the classifier reads the remaining figure, the reset time and the secondary-limit mark from the answer itself. `Config.Budget` serves only a deferral's end and the figures of `State().Pools`.

callgate names no status code. Each row below keys on what the answer says, and the status is how GitHub carries it.

## The table

| The answer's facts | `Kind` | `Pool` | The hold ends at |
| --- | --- | --- | --- |
| A secondary limit: the secondary-limit message, or any `Retry-After` | `Limited` | empty, whatever pool the request drew on | `RetryAfter`, else `Reset` when the remaining figure is 0, else the curve from one minute |
| A primary limit: not secondary, remaining figure 0 | `Limited` | the answer's pool (`x-ratelimit-resource`, such as `core`, `search` or `graphql`) | the answer's own `Reset` (`x-ratelimit-reset`) |
| Any other 429 | `Limited` | empty | the curve from one minute |
| The bound token refused: a 401 | `Refused`, `Attributed` | | disabled at once |
| This request alone refused: a 403 with none of the signals above, or a 404 | `OK` with the error | | nothing is held and nothing counts toward a disable |

On REST, GitHub answers both limits with a 403 or a 429. On a GraphQL document, a primary limit comes at 200 with `x-ratelimit-remaining` at 0, and a secondary limit at 200 or 403 with the secondary-limit message in the envelope's `errors` ([GraphQL rate limits](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api), "Exceeding the rate limit"). A remaining figure of 0 alone does not tell the two limits apart, but the message and `Retry-After` do.

## Why each row reads so

- A secondary limit holds the whole connection, because GitHub warns that "Continuing to make requests while you are rate limited may result in the banning of your integration" (REST rate limits, "Exceeding the rate limit"). The hold is never narrowed to the request's pool.
- `Reset` is set only at remaining 0. A secondary 403 with budget left still carries an `x-ratelimit-reset` that can be most of an hour away. The classifier sets `Answer.Reset` only when the remaining figure is 0, and leaves it zero otherwise. A 403 with the secondary message, remaining 4000, a reset 50 minutes ahead and no `Retry-After` therefore holds the connection one minute, as GitHub asks: "Otherwise, wait for at least one minute before retrying".
- With no stated end, a hold lasts one minute and doubles on each repeat to 15 minutes. A success sets it back to one minute.
- A secondary limit never counts toward a disable, since it is `Limited`, never `Refused`.
- A 401 is attributed only when the token sent is the bound credential itself, such as a personal access token. A token the client mints from the bound credential, such as a GitHub App's installation token, is not: its 401 retires that token and the client mints the next, so the classifier answers `Transient`. A failure to mint or refresh one is the credential source's own and disables nothing; the client reports the source's condition.
- A bare 403 is a working credential that lacks the permission for one resource, such as code scanning on a repository the token cannot read or a merge without write access. It is `OK` with the error, so one repository's settings never hold or disable the connection, and an action answered so is `OutcomeRefused`.
- A primary limit holds its pool alone. The other pools keep running, and an attempt `Config.PoolOf` cannot place is refused while any pool is held.

## Destinations

A gate fed only through forgeapi's attempt hook, which calls `Admit` ([A client library's attempt hook](actions.md#a-client-librarys-attempt-hook)), sets no `Config.Destinations`: forgeapi holds every exchange and redirect to its own root, and the gate never sees a URL. An adapter of your own that sends through `Wrap` sets them. A forge's REST and GraphQL endpoints share no version prefix, so such a gate's `Config.Destinations` has two entries: the instance's REST subtree, ending in `/`, and the exact GraphQL endpoint, with no `/` after it.

| Instance | REST subtree | GraphQL endpoint |
| --- | --- | --- |
| GitHub.com | `https://api.github.com/` | `https://api.github.com/graphql`, already inside the subtree |
| GitHub Enterprise Server | `https://ghe.example/api/v3/` | `https://ghe.example/api/graphql` |
| GitLab | `https://gitlab.example/api/v4/` | `https://gitlab.example/api/graphql` |

A forge client built on forgeapi passes the entries forgeapi's `DestinationOf` returns for its connection rather than deriving them. GitHub answers a renamed repository's request with a redirect inside the REST subtree ([Follow redirects](https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api#follow-redirects)), which `Wrap` follows, a write's 307 or 308 with its body.

## What the gate does not count

The time cap, the write cap and the two call slots do not enforce GitHub's other secondary limits ([REST rate limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api), "About secondary rate limits"):

- 100 concurrent requests, shared across REST and GraphQL.
- 900 points per minute for REST endpoints, where most `GET` requests cost 1 point and most `POST`, `PATCH`, `PUT` and `DELETE` requests cost 5.
- 2,000 points per minute for the GraphQL endpoint.
- 2,000 OAuth access token requests per hour for GitHub Apps and OAuth apps.

GitHub says these limits are "subject to change without notice". Two slots keep one gate far below 100 concurrent requests, but `Held` calls and other gates on the same credential count toward the same limits. A breach of any of them arrives as a secondary limit and holds the connection, the first row of the table. The gate keeps no counter shared across gates.

## Several installations of one App

A process that connects several accounts keeps a gate per account in a `Set`, with each App's gates in the group `app:<app_id>`. GitHub names no owner for a secondary limit, so one installation's limit holds only its own gate. The group holds when two installations draw a secondary limit inside one minute, or when the classifier marks an answer `ScopeGroup` because its cause is shared, such as an App-level call. [Gate sets and group holds](sets-and-groups.md) gives the rules.
