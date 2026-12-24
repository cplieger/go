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
- **settings:** for each section of an app's settings a call to read, to save and to try it, and for all together the fields, the history, export and import. It stands on `bolttable/settings`.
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

## stopped

Commands that need the app stopped: `restore` lists the copies or brings one back, `go-back` returns to the data from before an update, and `new-key` gives the sealed values a new key. They go into `command.Env.Stopped`, and their name is what a person types: `docker compose run --rm subflux new-key`. Accounts have a command of their own.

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
