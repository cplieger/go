// Package admit holds jobs in one in-memory queue: each job's reservation,
// its join into a queued job, the queue's bound and its cancel.
//
// A caller reserves a job with [Queue.Reserve], commits whatever state the
// job will read, and then makes the job runnable with [Queue.Publish], or
// drops it without trace with [Queue.Release]. A caller that orders the queue
// itself starts each job with [Queue.Take] and ends it with the done function
// Take returns. Nothing is stored: a restart starts empty, and the caller's
// own durable state decides what to queue again.
//
// The job payload is a type parameter. The queue never logs it or puts it in
// an error.
package admit
