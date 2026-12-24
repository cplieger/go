# parts

What several of our apps have, ready to plug in: the thing itself comes from `process`, and here come its calls, its permissions and its change messages for `api`.

```go
runner, jobCalls, err := jobs.New(ctx, job.Config{Kinds: kinds}, changes)
open, problemCalls := problems.New(problem.Config{Kinds: problemKinds}, changes)

go runner.Run(ctx) // without it no job runs

api.Config{
	Calls:       slices.Concat(ownCalls, jobCalls, problemCalls),
	Permissions: append(ownPermissions, jobs.Read, jobs.Stop, problems.Read),
	Changes:     changes,
}
```

- **jobs:** `jobs.list`, `jobs.get`, `jobs.leave`, `jobs.cancel`, and `jobs.Start` for one call per kind of job.
- **problems:** `problems.list`, what is wrong right now, since when, and what helps.
- **jobtable:** keeps the jobs in the app's bolttable store: `job.Config{Store: kept.In(db)}`. Work that changes the store can save its result and its own end in one.
