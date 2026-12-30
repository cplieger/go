# scheduler

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/scheduler/v3.svg)](https://pkg.go.dev/github.com/cplieger/go/scheduler/v3) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=scheduler%2Fgo.mod)](https://github.com/cplieger/go/blob/main/scheduler/go.mod)

scheduler lets your Go container run its job on an interval or an outside trigger, with no overlapping runs and a clean shutdown.

It replaces the interval parsing, ticker loop, lock-file handling and graceful child-process shutdown you would otherwise write in each job runner's `main`. Its one dependency at run time is the sibling [slogx](https://github.com/cplieger/go/tree/main/core/slogx) module. It works on Unix systems only because its locks use `flock(2)`, except its portable `admit` package, and is licensed under Apache-2.0.

## Why use it

scheduler is built for a long-running container with one job, such as a backup, sync or polling daemon.

- `ParseInterval` reads a setting such as `JOB_INTERVAL` as a cadence, external-trigger mode or run-once mode.
- `RunLoop` runs one job at a time on an interval or each day at a wall-clock time, at once when a run has come due since the last one, and waits for it on shutdown.
- `Stamp` records the last run on a volume, so a recreated container keeps its schedule and runs at start only when due.
- `TryLock` and `Exclusive` keep two runs of one job from overlapping when it starts from more than one place, such as a timer and a `docker exec` trigger. [Overlap guard and run coalescing](docs/coordination.md) explains both.
- `NewCommandRunner` stops a child's whole process group on cancel and after it exits, with SIGTERM, then SIGKILL after a default 5-second grace.
- With the `trigger` package, one daemon runs every job and each trigger waits for its own run's result. The daemon binds its socket with [ownersock](https://github.com/cplieger/go/tree/main/ownersock) in a private directory of its own and passes the listener to `Server.Serve`.

Consider [robfig/cron](https://github.com/robfig/cron) if you need cron expressions. It parses the standard cron format, with an optional seconds field and per-schedule time zones.

## Install

```sh
go get github.com/cplieger/go/scheduler/v3@latest
```

## Usage

A typical `main` reads the interval setting, picks a mode, and runs each pass under the overlap lock. It keeps the lock file in `/config`, a directory the service owns:

```go
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cplieger/go/scheduler/v3"
)

const lockPath = "/config/myjob.lock"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sched := scheduler.ParseInterval(os.Getenv("JOB_INTERVAL"), 6*time.Hour,
		scheduler.WithName("JOB_INTERVAL"))

	switch sched.Mode {
	case scheduler.ModeBuiltin:
		// Run now, then every interval with ±10% jitter, draining on SIGTERM.
		scheduler.RunLoop(ctx, runPass, scheduler.LoopOptions{
			Cadence: scheduler.Scheduled(sched.Interval),
			Jitter:  0.10,
		})
	case scheduler.ModeExternal:
		// Idle: runs arrive from outside, for example a docker exec of a
		// one-shot subcommand, and the lock keeps them from overlapping.
		<-ctx.Done()
	case scheduler.ModeOnce:
		runPass(ctx) // run exactly once, then exit
	}
}

// run builds subprocesses whose whole process group gets SIGTERM on shutdown
// and after the child exits, and SIGKILL only after the grace period.
var run = scheduler.NewCommandRunner(scheduler.DefaultGrace)

func runPass(ctx context.Context) {
	lock, ok, err := scheduler.TryLock(lockPath)
	if err != nil {
		return // could not acquire; mark unhealthy in a real app
	}
	if !ok {
		return // another run is in flight; the overlap guard skips this one
	}
	defer lock.Unlock()

	cmd := run(ctx, "rsync", "-a", "/src/", "remote:/dst/")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	_ = cmd.Run()
}
```

In `ModeExternal`, an external scheduler such as [Ofelia](https://github.com/mcuadros/ofelia) starts each run with `docker exec`. The package examples on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/scheduler/v3#pkg-examples) show `ParseInterval`, `TryLock`, `Exclusive` and `Stamp` on their own, and `go test` keeps them true. `ParseInterval` warnings never echo the interval value, because the setting can hold an expanded secret. The trigger server never logs request payloads, because a forwarded environment can carry secrets.

The trigger client never logs an event kind the daemon sent.

- [Scheduling a job](docs/scheduling.md) covers every interval value, restart-aware startup runs and subprocess shutdown.
- [Overlap guard and run coalescing](docs/coordination.md) covers `TryLock`, `Exclusive` and `SlotFile`, for a run that starts from more than one process.
- [Trigger broker](docs/trigger.md) covers the `trigger` package, where each trigger gets its own run and result.

## API

- Interval parsing: `ParseInterval`, `Schedule`, `Mode` and the `With*` interval options.
- Run loop: `RunLoop`, `LoopOptions` and `JitteredDelay`.
- Restart record: `Stamp` with `LastRun`, `RunRecord` and `FailurePolicy`.
- Overlap guard: `TryLock`, `Lock` and `ReadHolder`, and `Error`, the lock, slot and stamp file failure.
- Run coalescing: `Exclusive` with `WithLogger`, `WithQueueCapacity` and `WithGate`, `Outcome`, and `SlotFile`.
- Subprocesses: `CommandRunner`, `NewCommandRunner`, `Command`, `ErrGroupSurvived` and `DefaultGrace`.
- Package `trigger`: `Queue`, `Job` with its `Result`, `Execute`, `Server` and its blocking `Serve`, `Submit`, `Event` with its `EventKind` and `Refusal`, `Error`, `PanicError` and their error values.
- Package `admit`: `Queue` with `New` and its `Config`, `Reserve`, `Publish`, `Release`, `Enqueue`, `Cancel`, `Touch`, `Wait` and `Snapshot`. The queue runs its own jobs with `Run`, or the app runs them with `Take`. Each job has a `View` with its `ID`, `State` and `Cause`. The package also exports `PanicError` and the error values. The [admission queue guide](docs/admit.md) walks through it.
- Cadence: `Cadence` with `Scheduled`, `Daily` and `Every`.

The full reference is on pkg.go.dev for [scheduler](https://pkg.go.dev/github.com/cplieger/go/scheduler/v3), [trigger](https://pkg.go.dev/github.com/cplieger/go/scheduler/v3/trigger) and [admit](https://pkg.go.dev/github.com/cplieger/go/scheduler/v3/admit).

## Unsupported by design

These are deliberate non-goals, which keep the library small.

| Feature | Rationale |
| --- | --- |
| Logging setup | Your `main` owns logging. The library logs through `slog.Default()` or a logger you pass, and never configures a handler. |
| Health signaling | Set health inside your job, with the companion [health](https://github.com/cplieger/go/tree/main/health) library. |
| Metrics | The package imports no metrics library. Count in your job, and export the next run from `LoopOptions.Scheduled`. |
| What a job does and its result type | `RunLoop` takes a `func(context.Context)`. Exit codes, health and log lines are your policy. |
| Cron expressions and calendar schedules | `Daily` runs a job at one wall-clock time each day. For anything richer, run an external scheduler such as Ofelia or cron in `ModeExternal`. |
| Coordination across hosts | The `flock` guard works on one host. Leader election across nodes needs a lease store. |
| Concurrent runs in one process | `RunLoop` runs one job at a time by design. |
| Backoff of a failed run | Retrying outbound calls belongs to [httpclient](https://github.com/cplieger/go/tree/main/httpclient). `RunLoop` runs the job again at its next due instant, whether the last run failed or not. |

## Documentation

- [Scheduling a job](docs/scheduling.md) covers every interval value, the run loop, restart-aware startup runs and subprocess shutdown.
- [Overlap guard and run coalescing](docs/coordination.md) covers `TryLock`, `Exclusive` and `SlotFile`, for a job that starts from more than one process.
- [Trigger broker](docs/trigger.md) covers the `trigger` package, for a daemon that runs every job itself.
- [Job admission queue](docs/admit.md) covers the `admit` package, for an app that runs its own jobs from one in-memory queue.
- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
