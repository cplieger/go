# parts

What several of our apps have, ready to plug in. The thing itself comes from `process` or `bolttable`; here come its calls, its permissions and its change messages for `api`.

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
- **stopped:** the commands for a stopped app: `restore`, which lists the copies or brings one back, `go-back` to the data from before an update, and `new-key` for sealed values. Accounts have a command of their own.
- **jobtable:** keeps the jobs in the app's bolttable store:

```go
var (
	schema = bolttable.Must(bolttable.NewSchema("subflux"))
	own    = bolttable.Must(schema.Namespace("own", bolttable.NamespaceOptions{ID: "subflux"}))
	kept   = bolttable.Must(jobtable.Define(own, "subflux.jobs"))
)
```

Work that changes the store can save its result and its own end in one: `kept.Put(tx, run.End(job.Done, ""))`.
