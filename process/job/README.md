# job

An app's background jobs: started by hand or by time, one after another in a lane, never twice for the same thing, with progress, cancel and a short history.

```go
runner, err := job.New(ctx, job.Config{
	Kinds: []job.Kind{{
		Name:    "scan",
		Lane:    func(target string) string { return "disk" }, // all scans one after another
		Targets: func() []string { return folders() },          // what the timed starts are for
		Cadence: job.Every(6 * time.Hour).Retry(10 * time.Minute),
		Limit:   time.Hour,
		Work: func(ctx context.Context, run *job.Run) error {
			files, err := list(ctx, run.Job().Target)
			if err != nil {
				return job.Fail("folder_away", err) // the code goes to who asks, the error into the log
			}
			for i, f := range files {
				if err := look(ctx, f); err != nil {
					return err
				}
				run.Progress(i+1, len(files))
			}
			return nil
		},
	}},
	Store: store, // nil: the history ends with the app
})
go runner.Run(ctx) // without it nothing runs; it returns once every job has ended

j, how, err := runner.Start(ctx, "scan", "/media/tv", "ann", nil) // how: started, joined or waits
j, err = runner.Wait(ctx, j.ID)
```

- **Lanes.** Jobs of one lane run one after another, lanes beside each other; without `Lane` each kind is one. At most two at once: two lanes, and each target always in the same one.
- **The same again.** A second start of the same kind and target becomes the first one's (`Join`), waits (`Wait`) or is refused (`Refuse`).
- **By time.** `Every` counts from the end of the last run, also over a restart if there is a store. `Daily` keeps to the clock. One that never ran starts at once.
- **A timetable that is a setting:** `runner.SetCadence("scan", job.Every(d))` when it was saved, `job.Cadence{}` for off. No restart.
- **How the work hears of an end.** Its context ends. After a cancel `context.Cause(ctx)` is `job.ErrCancelled`; at the time limit `ctx.Err()` is `context.DeadlineExceeded`. Return soon then, with whatever error: the runner knows why it ended, and your own code does not count. A failure of a single request is not the end of `ctx`: ask `ctx.Err()` before you take it for one.
- **Work that does not end** a minute after its `Limit`, as on a disk that is gone, is said in the log, and `runner.OK` is false: give it to a `health.Check`, since only a restart ends it.
- **Work that saves.** `ctx, err := run.Saving(ctx)` marks the point of no return: from there on nothing cuts it off. `run.End(job.Done, "")` gives the finished job, to be saved together with the result.
- **In a test** call the work with `new(job.Run)`; `job.CodeOf` gives the code of its error.
- **States:** waiting, running, stopping, saving, then done, partly, failed, cancelled or interrupted. More may come.
- **A stop of the app** interrupts what runs. Work whose result is something outside the store, such as a file, says in `Settle` what became of it.

`parts/jobs` makes calls of all this, `parts/jobtable` keeps it in a bolttable store.
