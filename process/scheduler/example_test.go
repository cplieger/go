package scheduler_test

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/cplieger/go/process/scheduler"
)

func ExampleParseInterval() {
	built := scheduler.ParseInterval("30m", time.Hour)
	fmt.Printf("%s every %s\n", built.Mode, built.Interval)

	fmt.Println(scheduler.ParseInterval("off", time.Hour).Mode)
	fmt.Println(scheduler.ParseInterval("0", time.Hour, scheduler.WithZeroAsOnce(true)).Mode)
	// Output:
	// built-in every 30m0s
	// external
	// once
}

func ExampleExclusive() {
	dir, err := os.MkdirTemp("", "scheduler_example_exclusive")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	ex := scheduler.NewExclusive(dir, scheduler.WithLogger(slog.New(slog.DiscardHandler)))
	outcome, err := ex.Run(func() error {
		fmt.Println("cycle ran")
		return nil
	})
	if err != nil {
		fmt.Println("run failed:", err)
		return
	}
	fmt.Println("outcome:", outcome)
	// Output:
	// cycle ran
	// outcome: ran
}

func ExampleTryLock() {
	dir, err := os.MkdirTemp("", "scheduler_example_trylock")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "job.lock")

	lock, ok, err := scheduler.TryLock(path)
	if err != nil || !ok {
		fmt.Println("first acquire failed:", ok, err)
		return
	}
	defer lock.Unlock()
	fmt.Println("first acquire:", ok)

	second, took, err := scheduler.TryLock(path)
	if err != nil {
		fmt.Println("lock failed:", err)
		return
	}
	if took {
		second.Unlock()
	}
	fmt.Println("second acquire while held:", took)
	// Output:
	// first acquire: true
	// second acquire while held: false
}

func ExampleStamp() {
	dir, err := os.MkdirTemp("", "scheduler_example_stamp")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	stamp := scheduler.NewStamp(filepath.Join(dir, "last-run"))

	// At boot: pass the last counting run's end as LoopOptions.Last, so a
	// restart neither repeats a recent run nor delays the schedule.
	fmt.Println("last run known:", !stamp.LastRun(scheduler.RetryFailed).IsZero())

	// The job records each completed scheduled run and its outcome.
	if err := stamp.Record(true); err == nil {
		fmt.Println("last run known after a success:", !stamp.LastRun(scheduler.RetryFailed).IsZero())
	}
	// Output:
	// last run known: false
	// last run known after a success: true
}
