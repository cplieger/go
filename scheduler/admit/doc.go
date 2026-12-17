// Package admit holds jobs in one in-memory queue: each job's reservation,
// its join into a queued job, the queue's bound and its cancel.
//
// A caller reserves a job with [Queue.Reserve], commits whatever state the
// job will read, and then makes the job runnable with [Queue.Publish], or
// drops it without trace with [Queue.Release]. [Queue.Run] is the queue's own
// serial worker: it runs each job with Config.Run under Config.Timeout and
// shuts the queue down when its context ends. A caller that orders the queue
// itself starts each job with [Queue.Take] instead and ends it with the done
// function Take returns. Config.Moved watches every job's changes. Nothing is
// stored: a restart starts empty, and the caller's own durable state decides
// what to queue again.
//
// The job payload is a type parameter. The queue never logs it or puts it in
// an error message the queue creates; a body's own error, and one passed to
// Take's done, is kept as it came. A callback's panic value can hold the
// payload too: Run hands that value back only through [PanicError.Value], as
// the app's own data.
package admit
