// Package scheduler holds the primitives of a containerized job runner.
//
// ParseInterval reads a *_INTERVAL value, RunLoop runs a job on a Cadence from
// the last run's end, Stamp keeps that end across a restart, TryLock and
// Exclusive guard overlap across processes, and NewCommandRunner builds
// subprocesses whose whole process group it stops on cancel and after the
// child exits. The trigger subpackage queues runs that other processes ask for,
// and admit queues the jobs of one process.
package scheduler
