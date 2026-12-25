# parts

What several of our apps have, ready to plug in. The thing itself comes from `process` or `bolttable`; here come its calls, its permissions and its change messages for `api`.

```sh
go get github.com/cplieger/go/parts@latest
```

```go
changes := api.NewChanges(version)

runner, jobCalls, err := jobs.New(ctx, job.Config{Kinds: kinds, Store: kept.In(db)}, changes)
open, problemCalls := problems.New(problem.Config{Kinds: problemKinds}, changes)
scan := jobs.Start(runner, "scan", "/api/scans", "library.scan", "Scans one folder.",
	func(ctx context.Context, in scanStart) (target string, input any, err error) {
		return in.Body.Folder, nil, nil // or a refusal, one of those named at the end
	}, NoFolder)

handler, err := api.New(api.Config{
	Calls:       slices.Concat(ownCalls, jobCalls, problemCalls, []api.Call{scan}),
	Permissions: append(ownPermissions, jobs.Read, jobs.Stop, problems.Read),
	Changes:     changes,
	...
})
go runner.Run(ctx) // without it no job runs
```

- **jobs:** `jobs.list`, `jobs.get`, `jobs.wait` for the end of one, `jobs.leave`, `jobs.cancel`, and with `Start` one call per kind: the kind `scan` is started by `scan.start`.
- **problems:** `problems.list`, what is wrong right now, since when, and what helps.
- **messages:** what an app has to say to people, in the page and by their browser, [below](#messages).
- **settings:** for each section of an app's settings a call to read, to save and to try it, and for all together the fields, the history, export and import. It stands on `bolttable/settings`. With `Config.Copies` also one that brings back the settings alone from a copy, without a restart.
- **copies:** `copies.list`, `copies.check`, `copies.restore` and `copies.take_back` for `bolttable/copies`. Making one is a job of the kind `copy`: `jobs.Start(runner, "copy", "/api/copies", copies.Make.Name, ...)`.
- **stopped:** the commands for a stopped app, [below](#stopped).
- **jobtable:** keeps the jobs in the app's bolttable store:

```go
var (
	schema = bolttable.Must(bolttable.NewSchema("subflux"))
	own    = bolttable.Must(schema.Namespace("own", bolttable.NamespaceOptions{ID: "subflux"}))
	kept   = bolttable.Must(jobtable.Define(own, "subflux.jobs"))
)
```

Work that changes the store can save its result and its own end in one: `kept.Put(tx, run.End(job.Done, ""))`.

## messages

What somebody has to act on in the app, told in the open page, and by their browser when nobody has seen it there within ten seconds.

```go
var said = bolttable.Must(messages.Define(schema, "subflux.messages")) // beside the app's own tables

told, calls, err := messages.New(ctx, said, messages.Config{
	DB: db, Changes: changes, Holders: door.Holders, PersonOf: door.PersonOf, SessionOf: door.SessionOf,
	Kinds: []messages.Kind{{Name: "site_refuses", About: "A site refuses the key.", Level: messages.Urgent, Needs: "sites.edit"}},
	App: "subflux", Site: "https://subflux.example.org", Contact: "mailto:you@example.org", Sealer: sealer, // for the browsers
})
go told.Run(ctx) // beside the server; it sends to the browsers

err = db.Update(ctx, func(tx *bolttable.Tx) error {
	// ... the save itself; if it fails, nobody is told
	return told.Raise(tx, messages.Message{Kind: "site_refuses", Subject: site.ID, To: "/settings/sites", Values: map[string]any{"site": site.Name}})
})
```

- **What is one:** what a person can put right or has to answer in the app, such as a key that is refused. Not the machine, another service that is down, what comes right by itself or what needs nobody: those belong to the open problems, the logs and the history.
- **It can be missed.** What must not be missed has its alarm elsewhere too.
- **Raise it when it begins,** not each time the work finds it again: each time tells people anew, in place of the older message of that subject. `Settle` takes it back when it is over, and after 30 days it ends by itself.
- It carries a code and values; the words are the page's, also those the browser shows: a sentence that says what happened and what to do. Put no secret into the values and no text that a stranger wrote: a locked phone shows them.
- Each person chooses what they want to hear. A browser stops with the sign-in it was added with: give `told.Ended` and `told.SignedOut` to `access`.
- **Changes of somebody's own sign-in** get a kind with `Always`. Nobody can switch it off, and the browsers show it at once, also when the page has shown it, and also those that were just signed out: whoever took over the sign-in cannot keep it from its owner.
- A mistake in a message is logged and never costs the app what it saves with it. `To` is written as in a link: `"/files/" + url.PathEscape(name)`.
- Without `Site` and `Sealer` there are no browser messages, and the rest works. Whoever holds a browser's address and the app's key can send to it, so both lie sealed and are in no copy of the data. What was sent before a sign-out and still waits at that service can show on the browser for up to a day; one that shows no names says little then. A browser goes when its service says that it takes no more, never after a number of failures, and a person has at most 20.

## stopped

Commands that need the app stopped: `restore` lists the copies or brings one back, `go-back` returns to the data from before the last update and leaves a store alone that this update did not change, and `new-key` gives the sealed values a new key. They go into `command.Env.Stopped`, and their name is what a person types: `docker compose run --rm subflux new-key`. Accounts have a command of their own.

```go
stopped.NewKey("new-key", "Gives the sealed values a new key.", keyFile, stopped.Sealed{
	Path: store, // one entry for every file with sealed values: what is left out can never be read again
	Change: func(ctx context.Context, both, fresh *sealed.Sealer) error {
		return bolttable.Rewrite(ctx, store, schema, bolttable.Options{Key: bolttable.Key{ID: fresh.ID(), Has: both.Has}},
			func(ctx context.Context, tx *bolttable.Tx) error {
				// Open each value with both, seal it with fresh, and store it.
			})
	},
})
```

A whole program with a job, its commands and a new key is the [example](stopped/example_test.go).
