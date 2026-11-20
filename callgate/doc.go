// Package callgate is the one gate every call to an upstream service passes.
// It decides before anything is sent whether a call may go, learns from each
// answer the app's classifier reads, decides whether a failed write may have
// run, and joins concurrent open checks of one item.
package callgate
