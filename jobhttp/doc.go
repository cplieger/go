// Package jobhttp serves a scheduler.Executor's jobs over httpwire: the
// rows jobs.list, jobs.get, jobs.history, jobs.cancel, jobs.wake and
// jobs.dismiss, the app's start rows, and the codes the rows answer.
//
// The job rows come as one httpwire.Adapter, which an app lists on each
// table it serves them on, the product table and the admin table alike.
// The start rows are the app's own: Start declares one and BindStart binds it.
package jobhttp
