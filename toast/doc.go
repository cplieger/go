// Package toast decides what a person gets told and where.
//
// An app declares its toast kinds once, in a [Table], and raises each toast
// inside the store transaction of the fact it reports. toast then owns
// everything up to the push service: who may still read the toast, whether
// the person is looking, the away hold, folds, digests, the hourly cap, the
// words in the reader's language and time zone, the per-device delivery
// grants, the payload, and the retries and prunes.
//
// toast writes through a [Store] it declares, so every rule runs against the
// memory store and the injected clock of package toasttest. It speaks no
// HTTP, encrypts no push and stores no bytes itself.
package toast
