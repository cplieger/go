// Package jobhttp serves a scheduler.Executor's jobs over httpwire: the
// rows jobs.list, jobs.get, jobs.history, jobs.cancel, jobs.wake and
// jobs.dismiss, the app's Keyed start rows, the idempotency store that
// answers a start's key from its record, the Quiescer a snapshot swap
// holds, and the codes the rows answer.
//
// The rows come in httpwire's two halves: Endpoints for the table, which
// needs no executor so wiregen reads it at go generate, and Bindings for
// New, matched by name. An app appends both on each table it serves them
// on, the product table and the admin table alike.
package jobhttp
