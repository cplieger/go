// Package admit holds jobs in one in-memory queue: each job's reservation,
// its join into a queued job, the queue's bound and its cancel.
//
// A caller reserves a job with [Queue.Reserve], commits whatever state the
// job will read, and then makes the job runnable with [Queue.Publish], or
// drops it without trace with [Queue.Release]. [Queue.Run] is the queue's own
// serial worker: it runs the queued jobs with Config.Run under
// Config.Timeout and shuts the queue down when its context ends. A caller
// that orders the queue itself starts each job with [Queue.Take] instead and
// ends it with the done function Take returns. Config.Moved watches the
// published jobs' changes. Nothing is stored: a restart starts empty, and the
// caller's own durable state decides what to queue again.
//
// The job payload is a type parameter. docs/admit.md is the guide: what the
// queue does with a payload, how a running job's stops decide its end, how
// Run shuts down and ends, and how views reach Moved.
package admit
