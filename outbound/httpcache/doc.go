// Package httpcache makes repeated GET requests cheap. It keeps answers in
// memory and asks the server each time whether its copy still holds
// (If-None-Match, If-Modified-Since); on a 304 the kept body is the answer.
// Nothing is ever answered without the server, so a read is never out of date.
// GitHub does not count such a 304 to a request with a credential.
//
// [NewRoundTripper] puts it under an http.Client. [New] is for a client that
// decodes its answers and keeps what it decoded.
//
// An answer belongs to its whole request: the host, the URL and every header,
// the credential among them. Two callers with different credentials never get
// each other's answer. That holds too when something beneath the cache adds a
// credential, since an answer to another request than the one asked for is
// neither kept nor served; it only makes the cache useless, so add credentials
// above it.
//
// Not kept are: anything but a 200, an answer without a validator, one that says
// no-store or whose request did, and one that came over a redirect.
package httpcache
