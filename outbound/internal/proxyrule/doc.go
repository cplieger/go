// Package proxyrule checks a forward proxy URL against the grammar net/http
// can dial, and tells which 5xx status a retry may change. A refusal names
// the broken rule with a fixed word and never quotes the value, so a
// password in the URL cannot reach a log.
//
// The package uses only the standard library.
package proxyrule
