# What waits for you

An app often needs a person: a key is refused, a disk is nearly full, somebody asks for a review. The package `needsapi` gives your app the list of that. It has the calls to read the list, to mute what somebody knows already, and to say what is new.

Your app works out what waits each time somebody reads the list, and `needsapi` stores nothing of it. It stores what people do with the list: a mute, which holds for everybody, and when each person has last seen the list.

## Set it up

Add its two tables to a file of your store:

```go
file := sqlitestore.File{Name: "app", Parts: []sqlitestore.Part{needsapi.Part(), appPart}}
```

Say what can wait in your app, in a type of your own. The API document then lists every code, and a page can check that it has words for each. An app that has only conditions takes the type that its `status.get` has. One with a list of its own writes a second type for the list, whose `Values` have its own codes too, such as `review_requested`:

```go
type NeedCode string

func (NeedCode) Values() []string    { return codes.Names() } // your health.Codes
func (NeedCode) Open() bool          { return true }          // an older page shows a new code
func (NeedCode) Bytes() (lo, hi int) { return 1, 64 }
```

Register it with `wiregen.StringEnum`, as each type with a fixed list.

Give the package this type, and the function that your app's status has already, which answers its [conditions](../../health/docs/conditions.md):

```go
needs, err := needsapi.New[NeedCode](needsapi.Config{
    Open:       func() *sqlitestore.Set { return app.store() },
    File:       "app",
    Conditions: app.Conditions,
    Caller:     app.caller, // the person behind a call, and the name beside a mute
    Changes:    "needs",    // the list for the live lists
    Read:       mayRead,
    Mute:       mayOperate,
    See:        person,     // a Session with PersonOnly
})
```

`Caller` answers the person as your guard names them for the live lists. An app that knows only one person answers the same one each time. Otherwise everything stays new for ever.

`Conditions` also answers the codes of which nobody can tell now, such as those of a disk that does not answer. They are not taken for over.

Each condition needs a `Since`: the moment this start of your app found it. You need not keep it. `needsapi` remembers when it first saw each one, so an update of your app ends no mute, and "since when" on the page is the true day. A condition begins anew after a look that could ask and did not find it, or when your app says so with another `Since`. In the first 15 minutes after a start what is missing does not count as over, because an app finds some things only then.

Let `status.get` take its conditions from `needs.Conditions(ctx)` too, so that both say the same day.

Then put `needs.Adapter()` into your table, and call `needs.Changed()` when a condition begins or ends, so that open pages read the list again. An app that has only conditions is done.

| Call | What it does |
| --- | --- |
| `GET /needs` | Lists what waits: `broken` first, then `decide`, then `stale`, the oldest first in each. |
| `POST /needs/mute` | Takes up to 500 entries out of the list for everybody. |
| `POST /needs/unmute` | Puts them back. |
| `POST /needs/seen` | Keeps when a person has last seen the list. An API key cannot call it, so that an agent does not take the "new" away from its person. |

A condition that is a problem is `broken`, and one that is a warning is `stale`. Each row has the condition's `facts`, and your page has the words for each `code`.

For the number in a menu, read the list with `limit=1&counts=true`. `counts` has how many rows there are for each `level` and how many are new.

## When a mute ends

- When something new happens. Each entry has a `mark`, such as the newest commit of a pull request, and a mute holds as long as the mark is the same. A condition has another mark when it begins anew, and when a warning becomes a problem.
- At the time in `until`, when the person has given one. Open pages then read the list again, and the entry is new to everybody who has looked meanwhile.
- Some time after the entry has gone, 30 days at the least. An entry that is away for a day, as when a site does not answer, comes back muted.

`POST /needs/mute` takes each entry with the `mark` that the person saw. When the entry is gone or has another mark by then, it stays unmuted and `refused` names it. So let your page say that something has changed there, and not that something new has happened.

A mute changes nothing but this list. Your metrics and alerts go on as before.

## What is new

An entry is new to a person when it came up after they have last seen the list. Send the `at` of the list's answer to `POST /needs/seen`, and not the time of the browser. What comes up in between is then new the next time.

Call it once each time somebody opens the whole list. Do not call it for a count, a filter or a second page. The page keeps the marks of its first answer until it is closed, because the call makes the person's own windows read the list again, and nothing is new there any more.

## A list of your own

Some apps have hundreds of entries with a title, an author and filters of their own. Give `Entries` for that, and serve `GET /needs` yourself:

```go
needs, err := needsapi.New[NeedCode](needsapi.Config{
    Entries: func(ctx context.Context, tx *sqlitestore.Tx) ([]needsapi.Entry, error) { return app.reviews(ctx, tx) },
    /* the others as above */
})
```

`Entries` runs in the save of a mute, so read your file through `tx`. It also answers what your settings leave out of the list. Otherwise the mutes of those end some time. What your app no longer reads at all it does not know any more. `needsapi.MutedEntries` has what is muted. Hand back those that your settings leave out, after what waits now. You know them by their `ID`, so let it say where they are, such as `owner/repo#7`.

When your app has several people, an entry can wait for one of them alone, such as a review that somebody is asked for. Name that person in `Person`, as `Caller` does. Nobody else can mute it then, nor end its mute, and the call answers them as if the entry was not there. A review that two people are asked for is an entry for each, with an `ID` of its own such as `7@ada`. `Entries` has the entries of everybody. What you give to `Judge` is only what the caller may see. When a person's account is gone, call `needsapi.ForgetPersons`. It deletes when they have last seen the list, and the mutes of what waited for them alone. If the accounts are in a file of their own, that is a second save, and what an end of your app between the two leaves is shown to nobody. `needsapi.Persons` names everybody whose last look or own mute is stored. At a start take these names first, and read your accounts after them. Forget whoever has none, and nobody when the accounts could not be read. In the other order you would forget somebody who has come in between. What they have muted for everybody stays muted, with their name beside it.

Your row embeds `needsapi.Need` with your type for the codes, so a page reads every app in the same way:

```go
type Review struct {
    needsapi.Need[NeedCode]
    Title string `json:"title"`
}

type Reviews struct {
    At time.Time `json:"at"`
    httpwire.Counted
    httpwire.List[Review]
}
```

A page takes the number for its menu from `counts`. So embed `httpwire.AskCounts` and `httpwire.Page` in the query of your list, and count by `level`, `code` and `new` when somebody asks for it, as the list of the package does.

`needs.Adapter()` leaves `needs.list` out then. Put your own beside it in the table, personal and with the same `Changes`:

```go
adapter := needs.Adapter()
table := httpwire.Table{
    Adapters: []httpwire.AdapterUse{{Adapter: adapter, Mount: []string{"needs.mute", "needs.unmute", "needs.seen"}}},
    Endpoints: []httpwire.Endpoint{{
        Name: "needs.list", Method: http.MethodGet, Path: "/needs", Access: mayRead,
        List: true, Personal: true, Changes: []string{"needs"},
        Query: reflect.TypeFor[query](), Response: reflect.TypeFor[Reviews](),
        Owners: []*httpwire.Owner{storewire.Owner()}, /* ... */
    }},
}
```

In its handler, take the time first, then work out what waits, and ask `Judge` what is muted and new. The conditions of your app belong into the list too, and `OfCondition` makes entries of them:

```go
at := time.Now()
entries := app.waiting(ctx)
conditions, _, err := needs.Conditions(ctx)
for i := range conditions {
    entries = append(entries, needsapi.OfCondition(&conditions[i]))
}
judged, err := needs.Judge(ctx, person, entries) // in the order of entries
```

`needsapi.Compare` puts them into the order of the list.

When your app learns that something has ended for certain, call `Forget` in the save that writes this down:

```go
err := db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
    return errors.Join(removeReview(ctx, tx, id), needsapi.Forget(ctx, tx, "review_requested", id))
})
```

`Forget` takes the `ID` as it is. When an entry was there for several people, such as `7@ada` and `7@bob`, call it with each. `MutedEntries` has those that are muted.

When the same comes up once more, it is news. Give it another mark then, such as the moment it came up. A page that is still open could mute it with the old one.
