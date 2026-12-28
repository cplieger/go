// Package rar reads RAR for [github.com/cplieger/go/unpack]. Pass [Reader] to a call, and call [Child] at the very start
// of the app's main.
//
// RAR is read by github.com/nwaples/rardecode/v2. The format is complex, and a Go function that reads it cannot be
// stopped from outside. So the app's own program is started once more as a child that only reads the RAR: the system
// ends it at a time and a memory that follow from the call's limits, a fault of the package ends only the child, and
// the child gets nothing of the app's environment. It writes the entries as a tar, which unpack then checks like any
// other tar.
package rar
