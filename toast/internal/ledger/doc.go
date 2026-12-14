// Package ledger is the door from toastaccess into the engine: the calls
// that end grants and move the follower's cursor. toast exports none of
// them, so no app can end a grant or move the checkpoint itself.
package ledger
