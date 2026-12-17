// Package proxyrule holds one grammar for a forward proxy URL and one rule
// for which status a retry may change. ParseURL reads a proxy setting's value
// and CheckURL checks a URL already parsed or built by hand; each refuses
// with an *Error whose Reason is a fixed word that never quotes the value, so
// a password in the URL cannot reach a log. RetryableConnectStatus says which
// 5xx answer, a proxy's CONNECT answer included, may change on a retry.
//
// The package uses only the standard library.
package proxyrule
