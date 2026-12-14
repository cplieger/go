// Package toastaccess is toast's security follower: it reads access's
// security log and ends the delivery grants of a person whose sessions end.
// The engine never imports access; the follower reaches the engine through
// toast's internal ledger.
package toastaccess
