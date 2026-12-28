// Package toast decides what a person gets told and where.
//
// An app declares its toast kinds once, in a [Table], and raises each toast
// inside the save of the fact it reports. toast then owns
// everything up to the push service: who may still read the toast, whether a
// page of theirs is open to show it, folds, digests, the hourly cap, the
// words in the reader's language and time zone, the per-device delivery
// grants, the payload, and the retries and prunes.
//
// toast keeps its rows in the app's own SQLite file, in the tables of [Part].
// Package toasttest runs every rule on a file of a test and a clock the test
// moves. toast speaks no HTTP and encrypts no push.
package toast
