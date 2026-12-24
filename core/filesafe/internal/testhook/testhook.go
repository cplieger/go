// Package testhook lets filesafe/filesafetest set the cause of the error
// types whose fields are unexported. Being internal, code outside the module
// cannot import it.
package testhook

// SetWriteCause sets the cause of we, a *filesafe.WriteError. filesafe's init
// sets it; we is an any because this package cannot import filesafe.
var SetWriteCause func(we any, cause error)
