# storewire

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/storewire.svg)](https://pkg.go.dev/github.com/cplieger/go/storewire) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=storewire%2Fgo.mod)](https://github.com/cplieger/go/blob/dev/storewire/go.mod)

storewire joins the SQLite files of your Go app to its HTTP API, so that a request sent twice takes effect once, also when your app was killed in between.

It connects two libraries: [sqlitestore](../sqlitestore) keeps your app's data, and [httpwire](../httpwire) serves its API. It supports Linux only and is licensed under Apache-2.0.

## Why use it

A client that gets no answer sends its request again. httpwire knows such a repeat by its `Idempotency-Key` and gives it the first answer. For that the answer has to be saved together with what the request did.

- The answer is part of your own save. Both are on the disk, or neither is.
- A repeat gets the first answer after a restart, after a crash, and after a save of which nobody knows how it ended, for as long as httpwire keeps the answers of that call.
- Old answers go by themselves as new ones come, with no schedule.
- Each error of the store has its answer in your API. A caller is never told "nothing was saved" when nobody knows.
- Its tests kill a real program before the save, after it and in the middle of the answer, start it again, and count what was saved.

Consider an [`IdempotencyStore`](https://pkg.go.dev/github.com/cplieger/go/httpwire#IdempotencyStore) of your own if your app keeps its data in something else.

## Install

```sh
go get github.com/cplieger/go/storewire@latest
```

## Usage

Put storewire's table into the file whose saves need it:

```go
file := sqlitestore.File{Name: "app", Parts: []sqlitestore.Part{storewire.Part(), appPart}}
```

Give httpwire the way to that file, and list the store's errors on each call that saves or reads:

```go
answers := storewire.Answers(func(row string) (*sqlitestore.DB, error) { return set.DB("app") })
api, err := httpwire.New(table, bindings, httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: answers}))

// in the table
{Name: "notes.add", Keyed: true, Owners: []*httpwire.Owner{storewire.Owner()}, /* ... */}
```

Keep the answer as the last thing in your save:

```go
func (s *Notes) Add(ctx context.Context, text string) (Added, error) {
    var added Added
    err := s.db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
        row := tx.QueryRowContext(ctx, "insert into notes(body) values(?) returning number", text)
        if err := row.Scan(&added.Number); err != nil {
            return err
        }
        return storewire.Keep(ctx, tx, added, nil)
    })
    return added, err
}
```

Outside a request with a key `Keep` does nothing, so a job or a command of your app can call the same function.

An app with several files puts `Part` into each one whose saves such calls make. The function you give to `Answers` gets the name of the call and returns its file at once, or an error while the file is not open.

## Settings

The package [`settingsapi`](docs/settings.md) gives the settings of your app their calls: read a section and save it, ask what a save would refuse, the history, a file to take away and a file to bring in. You describe each section and the rules for it.

## Backups

The package [`backupapi`](docs/backups.md) gives the backups of your app their calls: see them, make one, delete one, and bring one back, whole or its settings alone. It brings the settings for them too, and no call hands out a file.

## What waits for you

The package [`needsapi`](docs/needs.md) gives your app the list of what waits for a person, such as a key that is refused or a review that somebody asks for. People mute what they know already, until something new happens there, and see what is new since their last look.

## The way into the app

The package [`reachapi`](docs/reach.md) is one section of settings for every app: the reverse proxies it trusts, a certificate that another program renews, and the names your monitoring calls it by. A save takes effect at once and never shuts its author out.

## API

- `Part` is the table of kept answers, for the parts of your file.
- `Keep` keeps the answer in the save of its effect.
- `Answers` is the store that `httpwire.WithIdempotency` takes.
- `Owner` gives each error of sqlitestore its code.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/storewire).

### What a caller is told

| Error of the store | Code | Status |
| --- | --- | --- |
| nobody knows whether it was saved (`ErrUnknown`) | `outcome_unknown` | 502 |
| no room (`ErrFull`, `ErrNoRoom`) | `store_full` | 507 |
| the disk refuses the save, as one that can only be read or is failing (`ErrDisk`) | `store_saves_failing` | 503 |
| the file cannot be read (`ErrDamaged`) | `store_damaged` | 503 |
| closed, busy, or not opened yet | `store_unavailable` | 503 |
| the file was deleted or replaced while the app runs (`ErrGone`) | `store_unavailable` | 503 |

Every code but `outcome_unknown` says that nothing was saved. Return an error of the store as it is only from the first save of a request. After a save that has landed, answer with a code of your own.

A broken rule of your tables, such as a name that exists already, has no code here. `sqlitestore.Conflict` tells you which rule it was, and your app says what that means.

## What to know about backups

The kept answers are in your app's backups. If you restore a backup, a request from before it can still be repeated without a second effect. A request that your app got after the backup is new again, as is everything it did.

## Unsupported by design

storewire opens no file, runs no save of its own beside the kept answers, and has no page.

A kept answer is readable in the file and in its backups. httpwire refuses a key on a call that is marked `ShownOnce`, but it cannot see a secret in an ordinary field. Answer with numbers and states there, never with a secret.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
