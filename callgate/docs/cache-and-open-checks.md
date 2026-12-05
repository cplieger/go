# The cache and open checks

This page describes `Cache`, which keeps fetched values for a fixed time, shares one fetch between concurrent callers and forgets a key on demand, and `Checker` with `ReadSource`, which re-read an item at its upstream sources when its page opens, for anyone who calls an upstream for the same item from several places at once.

## Shared runs

`Cache` and `Checker` share one rule for concurrent callers of a key:

- Callers of one key share one run, which runs on the first caller's context values without its cancellation or deadline.
- A caller whose context ends first gets its context's error while the others keep waiting.
- The run's context ends when every caller waiting on it has left, and a later call starts afresh.
- A panic in the run reaches every caller still waiting, which re-panics with an error carrying the panic value and its stack. A panic no caller was left to see is logged at ERROR on the owner's logger.
- A run that exits through `runtime.Goexit` answers every waiter an error.

## The cache

```go
titles := callgate.NewCache(callgate.NonEmpty[Title], callgate.WithHitTTL(time.Hour))
list, err := titles.GetOrFetch(ctx, id, func(ctx context.Context) ([]Title, error) {
    var out []Title
    err := b.Call(ctx, callgate.Background, func(ctx context.Context) (err error) {
        out, err = client.Titles(ctx, id)
        return err
    })
    return out, err
})
```

`NewCache(found, opts...)` builds a cache, where `found` tells a hit from an empty answer. `NonEmpty` is that function for a slice. `GetOrFetch(ctx, key, fn)` returns the key's live value, else runs `fn` and keeps its value when it succeeds while a caller still waits on it. An error is never kept, and neither is the value of a fetch every caller left, so an older fetch that ends after a newer one never overwrites the newer value. A caller that misses the kept value just as a fetch of its key ends may start one more fetch after it, since it was not waiting while that fetch ran. A fetch that calls an upstream runs through its gate like any call, so the cache saves calls and never bypasses a rule.

The options, where a value not above 0, or a nil logger, keeps the default:

| Option | Default | What it sets |
| --- | --- | --- |
| `WithMaxEntries(n)` | 4,096 | The entries the cache keeps. When a new key would pass it, expired entries go first, then the least recently used |
| `WithHitTTL(d)` | 6 hours | How long a found value is kept |
| `WithEmptyTTL(d)` | 15 minutes | How long an empty answer is kept, short so an item the upstream lacks today is asked for again soon |
| `WithCacheLogger(l)` | `slog.Default()` | Where a fetch's panic no caller saw is logged |

`Forget(key)` drops the key's kept value and its running fetch, so the next `GetOrFetch` of the key fetches anew. Callers already waiting on that fetch still get its answer, and the cache keeps it nowhere. Call it after a write changes the item or when the item leaves, so no reader sees the old value for up to the hit TTL. `ForgetAll()` does the same for every key, for an upstream whose items may all have changed. Both do nothing after `Close`.

`Close(ctx)` ends every fetch in flight, including one every caller has left, and waits for each to return and for its log line, or for `ctx` to end, whose error it returns. A caller still waiting gets what its ended fetch returned. After `Close`, `GetOrFetch` answers an error and starts nothing.

`Cache` keeps a value for a fixed time and suits an upstream that sends no validators. The [httpcache](https://github.com/cplieger/go/tree/main/httpcache) module instead revalidates HTTP responses, serving the stored body when the server answers `304 Not Modified`. Use it on the client's transport when the upstream sends an `ETag` or `Last-Modified` and you want every read to stay current.

## The open check

Opening an item's page sends one re-read of the item at each upstream source it came from. A page opened in ten tabs costs one read per source:

```go
checks := callgate.NewChecker(func(ctx context.Context, id string) (Item, error) {
    row, _, err := callgate.ReadSource(ctx, 10*time.Second, b, func(ctx context.Context) (Item, bool, error) {
        return client.Item(ctx, id)
    })
    return row, err
})
item, err := checks.Check(ctx, id)
```

- `NewChecker(check, opts...)` builds a checker over `check`. `WithCheckerLogger(l)` sets where a check's panic no caller saw is logged, `slog.Default()` by default, and a nil logger keeps the default.
- `Check(ctx, key)` joins a running check of the key or starts one, and answers its result. A caller that leaves never ends a check another caller joined.
- `ReadSource(ctx, deadline, b, read)` reads one source as a `Person` call through `b`. The deadline bounds the read itself, so a read past it is learned as `Transient`, while the wait for a slot is bounded by `ctx`. It answers the row and whether the item was found, the read's error, or the gate's refusal. When `ctx` ended it answers `ctx`'s error, and a deadline not above 0 is an error with no read.
- The callwire module's `ReadSource` is the same read with its answer as the open check's `httpwire.CheckAnswer`: a found item answers `updated` with its row, which the app's comparison turns into `same` when nothing changed. Not found answers `gone`, and a failed read or a gate refusal answers `error`. When `ctx` ended, or the deadline is not above 0, it answers no `CheckAnswer` and the error.

The app stores an `updated` or `gone` answer in one write under the item's lock, refused as superseded when the stored row moved while the check read. The wire shape is httpwire's `Checked`, so every app's open check reads alike.
