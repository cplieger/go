# Adding toasts to an app

This page walks an app's developer through adopting toast. It covers the kind table, the service, raising toasts in the app's own saves, and health and metrics. What toast keeps in your file is in [Toasts in your app's file](store.md), and every log line is in [Log events](events.md).

## Declare the kind table

An app declares everything it can tell a person once, as a `toast.Table`. Each `toast.Kind` is one thing that happens, such as an import that finished or a disk that filled. Its `Name` keys people's preferences, so it never changes once shipped. Its `Why` states in one line why the person acts on it in the web UI, for whoever reviews the table. `CheckTable` refuses a kind with an empty `Why`.

A kind takes one of four shapes:

- An event kind is raised with `Raise` when its fact happens.
- A condition kind is reported with `Sync`, which takes the whole set of subjects present after each pass over the app's source. A new subject raises, a changed `Material` fact updates the open toast, and an absent subject closes it. A kind's first `Sync` after a first start, or after a restore, records what it finds and raises nothing, unless the kind sets `RaiseAfterClear`.
- A fold kind, with `Fold` set, gathers the toasts of the member kinds whose `Into` names it, per receiver, group and window. A `FoldBurst` fold takes its members' place once a window holds more than 3. A `FoldWindow` fold delivers once when its window ends.
- A digest kind, with `Digest` set, gathers its members into one toast per receiver, group and local date, at `At`, at 09:00 by default, or when the app calls `DigestDue` for an `Event` digest.

toast raises fold and digest toasts itself. The app only raises their members. A fold's or digest's `Subject` must stay within 128 bytes at its widest: `CheckTable` counts the grouping fact at 4 bytes per rune of its `Cap`. A fold or digest toast replaces any other open toast on its subject in place. When toast cannot write a window fold's or a digest's toast, because its subject renders empty, the receiver is at the bound of 10,000 toasts, or a locked toast or another fold's or digest's toast holds the subject, it closes the members it would have gathered. A burst fold that cannot be written leaves its members on their own.

### Words

`Table.Words` holds the text, per language, keyed by words key. `Words.Default` names the language every key must have. A kind's words use `{fact}` slots for its declared facts. A fold's or digest's words use toast's own slots: `{n}`, `{counts}`, `{list}`, `{start}` and the grouping fact.

Each kind needs these words in the default language:

- `Words`, its title and body.
- `Label`, its name in Settings, a noun phrase such as "Finished imports". `Label` is required, and `CheckTable` refuses a kind with none or with a key the default language lacks.
- `Private`, when the kind's words name something, the nameless variant shown to a person who hides names.

The table also carries the texts toast writes on its own, each required in the default language:

- `Fallback`, the generic words a push falls back to, such as when the kind's own words do not fit the push size limit.
- `Locked`, the outer words of a push for a `LockedBoth` kind.
- `Late`, the summary a browser shows for pushes that arrived late.
- `Capped`, the toast that counts what the hourly cap held back.

The `{app}` slot is filled with `Config.App` in those four texts only. A kind's own words cannot use it, so `CheckTable` refuses an `{app}` slot there as a slot that names no declared fact. `Capped` may use `{n}` and `{app}` and no other slot.

### Locked kinds and the cap

A kind with `Locked: toast.LockedBoth` is on in the app and in the browser under every preset, and a person's save that turns it off is refused with a `kind_locked` field on `custom[<kind>]` beside the save's other refused fields, in an `errcode.FieldErrors`, and the returned error matches `errors.Is(err, toast.ErrKindLocked)`. It belongs to the `account_security` category, and it is never folded, capped or held.

Each person gets at most 20 pushes an hour. Past that, a toast of an unlocked kind that is not `Critical` still shows in the app, and its push is not sent. At the end of that hour in the person's time zone, toast raises one toast with the `Capped` words, "{n} more toasts from {app}", which counts those still open that no page has shown.

toast declares two kinds itself, `reply` for the answer to a person's own press and `capped` for that count. A table kind may not take either name.

### Check the table in a test

`CheckTable` reports every declaration error at once. Call it from a test, so a broken table fails the build and never ships:

```go
func TestTable(t *testing.T) {
    if err := toast.CheckTable(notify.Table()); err != nil {
        t.Fatal(err)
    }
}
```

`toast.New` runs `CheckTable` again and refuses a table it rejects. The `CheckTable` example on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/toast#example-CheckTable) is a whole table that passes.

## Build the service

Build the service in your composition root, before your `health.Loops` starts running:

```go
svc, err := toast.New(toast.Config{
    App:       "My app",
    Table:     notify.Table(),
    DB:        db,             // your app's file, with toast.Part() in it
    Sealer:    keys.Sealer(), // your key file's own sealer
    Authorize: authorize,     // the kind's Read permission, then the object check, for the principal now
    SignedIn:  accounts.SignedIn, // whether the session of a call still stands
    Active:    accounts.Active,
    Members:   accounts.MembersOf,
    Head:      securityLog.Head,
    Zone:      settings.Zone,
    Push: toast.PushConfig{
        Contact: "https://github.com/owner/repo",
        Proxy:   proxy, // envx.Proxy(httpclient.ProxyFunc), or nil to dial direct
    },
    Loops: loops, // your *health.Loops, before its Run
})
if err != nil {
    return err
}
```

- `New` checks the whole configuration and answers every problem at once, wrapping `ErrConfig`. It reads nothing from the file, so it never fails for a store, key or network reason.
- `New` adds toast's six loops to `Loops`: `toast_delivery`, `toast_sender_1` to `toast_sender_4` and `toast_calendar`. Each comes with its own freshness lease, so your app restates none. `New` adds them in one `Loops.AddAll`, which refuses every loop once `Loops.Run` has begun or when one id is already taken, so `New` answers `ErrConfig` when it runs after `Loops.Run` or twice on one `Loops`. A `New` that fails for any reason leaves `Loops` untouched, so after a configuration error a fixed configuration's `New` on the same `Loops` succeeds.
- `SignedIn` is asked in the save that makes or renews a push grant, because a session can end between your own check of the call and that save. The call then answers `ErrSignedOut`. `Head` is asked first in the same save, so your accounts may stand in another file: a session that ends right after `SignedIn` has answered comes later in your log, and that ends the grant. An app without sign-in answers true.
- Set `Muted` when your app lets a person mute an item, and `Members` when it declares a `RuleRole` kind.
- A function in `Config` may run on toast's goroutines or on the caller's. Each that takes a `tx` runs inside an open save or read of your file and asks your tables with it. None may block on the network. [The functions your app gives toast](store.md#the-functions-your-app-gives-toast) has the rules.
- `Push.Contact` is an `https:` or `mailto:` address push services can reach you at. `Push.Proxy` picks the outbound proxy for each push. Build it from your validated `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`. `New` answers `ErrConfig` for a `Contact` webpush refuses, and in a process started with `GODEBUG=fips140=only`, where webpush cannot encrypt a push. Do not set `GODEBUG=http2debug=1` or `2`: net/http then logs each push's `Authorization` header and endpoint. webpush's [Limits](https://github.com/cplieger/go/tree/main/webpush#limits) section owns both.

Register your change callback with `OnChange` before `Run`, then run the service beside your other loops:

```go
if err := svc.OnChange(func(receiver string) { publishToastsWake(receiver) }); err != nil {
    return err
}
go func() { errs <- svc.Run(ctx) }()
```

`Run` opens or makes the push key pair, then runs the delivery loop, the senders and the calendar loop. It returns once `ctx` ends and every goroutine has returned. On shutdown, call `BeginDrain` on your `health.Status` before you cancel `ctx`, so the app reads unhealthy at once.

## Follow your accounts

`Config.Head` answers your security log's head Seq, and no push is handed off until toast's cursor reaches it. An app with no security log answers 0 from `Head`. An app with one follows it in a save for each log entry:

- `ReadCursor` answers where you left off. It reports none after a first start. After a restore it answers Seq 0, so the log is read from its beginning.
- `EndGrants` applies an entry's end of sessions to the push grants they renewed.
- `Forget`, called after `EndGrants`, marks a deleted account's data for removal.
- `Advance` moves the cursor to the entry's Seq.
- `Discontinue` ends every grant and moves the cursor to the head, for a log that lost continuity.
- `Reset` deletes every person's rows and makes a new push key pair, for a replaced accounts store.

`VerifyProof` checks an `Installation-Proof` header against an account's installations and answers the installation it proves. A header that proves none answers `""` with a nil error; a failed store read answers its error, so treat a non-nil error as a failed read, never as a refused proof.

Call `MarkReady` once your first accounts-epoch comparison has committed. An app with no account events calls it once at start. Until then the reads, subscribes and rebinds answer `ErrStarting`, and no push is sent.

## Raise toasts in your own save

toast's writes run inside the save that records the fact they report, so both are stored or neither is:

```go
err := db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
    // ... record the import as finished with tx ...
    return svc.Raise(ctx, tx, toast.Toast{
        Kind:    "import.finished",
        Subject: "import:" + id,
        To:      toast.Starter(startedBy),
        Facts:   map[string]any{"job": id, "series": title},
    })
})
```

- `Raise` writes one toast per receiver whose preferences include the kind. `Close` and `ClosePrefix` close the open toasts of a subject or a subject prefix. `Sync` reports a condition kind's set. `DigestDue` reports an `Event` digest's event.
- A declaration error, such as an unknown kind or a missing fact, drops the toast, counts it in `toast_dropped_total` and logs `toast.kind.dropped` once. The call still answers nil, so your save never fails for a toast. Only a store error or a `Config.Members` error is returned, and your save has to end with it.
- Keep the watermark that decides whether a fact is new in your own rows, beside the fact. A trigger then raises only for a first appearance, and a restore brings the watermarks back with the rows.

## Tell toast what a page shows

toast keeps a toast from the browser when the person has it in front of them. It needs two calls for that:

```go
// Where a session's live stream begins:
end := svc.PageOpen(account)
defer end()

// Where the page says which toasts have appeared on it while it was
// visible and in front, each with the ID and Rev of its View:
err := svc.Shown(ctx, principal, []toast.Shown{{ID: id, Rev: rev}})
```

- With no page of the person open, a toast goes to their browser at once. With one open, it waits ten seconds for `Shown` and goes if none comes. A page counts as open for ten more seconds after its end, and every page for the first ten seconds of the process, so a reload or an update of your app pushes nothing the person is about to see.
- `Shown` takes back only what has not gone out, and leaves the toast open. `MarkSeen` and `Dismiss` close it.
- Call `PageOpen` for a session and never for an API key. An app that takes `Shown` and never calls `PageOpen` logs `toast.page.uncounted` once, because no toast then waits for a page.
- A page lists a toast whose `Push` is `PushHeld` and pops it only when its hold ends. It then has a new `Rev`, and `OnChange` names the person.
- A `LockedBoth` toast waits for no page. It goes out even when the person dismisses it elsewhere before its next try, so nobody who holds one of their sessions can stop a notice about it.

## Wire health and metrics

Register each metric `Metrics` returns in your app's `measure` registry:

```go
for _, m := range svc.Metrics() {
    if err := registry.Register(m); err != nil {
        return err
    }
}
```

| Family | Type | Labels |
| --- | --- | --- |
| `toast_raised_total` | counter | `level` |
| `toast_dropped_total` | counter | `reason` |
| `toast_push_total` | counter | `outcome` |
| `toast_subscriptions` | gauge, read at each scrape | none |
| `toast_delivery_deadline_timestamp_seconds` | gauge | none |
| `toast_delivery_last_success_timestamp_seconds` | gauge | none |

Every label combination starts at 0, and no label carries a person, a subject, an endpoint or a push host. Your registry adds your app's prefix to each name.

`toast_raised_total` and `toast_dropped_total` count inside the save that raises, which is often your app's own, so a raise in a save that is taken back still counts. `toast_push_total` counts only what is stored. The delivery loop passes at least once a minute even when nothing is due, so `toast_delivery_deadline_timestamp_seconds` is at most a minute ahead and the stall rule `time() > deadline + grace and deadline > 0` fires only when the loop stops finishing passes.

Each loop beats its own lease, so a stalled loop names itself on your health endpoint. A push host that refuses or times out never makes your app unhealthy. It shows in `toast_push_total` and in the `toast.host.refusing` log line.

## Test your app's toasts

Package `toasttest` runs a service with no goroutines, on a clock your test moves:

```go
clock := toasttest.NewClock(start)
db := storetest.DB(t, toast.Part(), tables())
h := toasttest.NewHarness(t, notify.Table(), clock, db)
h.Commit(func(ctx context.Context, tx *sqlitestore.Tx) error {
    return h.Service().Raise(ctx, tx, toast.Toast{Kind: "import.finished", Subject: "import:1", To: toast.Starter("1"), Facts: facts})
})
h.Advance(time.Minute)
```

`Harness.Advance` runs every step due by the new time, and `FakeSender` records each push and answers from a script. `storetest` is sqlitestore's own package for tests. Write one test per kind that raises it in a save and reads it back with `List`.
