// Package scheduler runs an app's work: primitives for a containerized job
// runner, and one executor for an app with many kinds of job.
//
// ParseInterval reads a *_INTERVAL value, RunLoop runs a job on a Cadence from
// the last run's end, Stamp keeps that end across a restart, TryLock and
// Exclusive guard overlap across processes, and NewCommandRunner builds
// subprocesses that shut down gracefully. The package needs syscall.Flock, so
// it is Unix-only, and so is any import that reaches it, memrecords included;
// the trigger subpackage is an in-process alternative that builds anywhere.
//
// An Executor runs every job an app starts, whoever asked, from one KindSpec
// per kind, and a Records store keeps one record per job. A job's upstream
// calls read as background work: an app using callgate passes
// callgate.Background, adding callgate.WithPriority for an Interactive Run.
package scheduler
