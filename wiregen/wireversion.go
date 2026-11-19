package wiregen

import "github.com/cplieger/go/httpwire"

// WireVersion answers the wire version of an OpenAPI document, the value a
// generated client holds as WIRE_VERSION and httpwire's binder sends as
// Wire-Version: httpwire.WireVersion of doc, "" when doc is not one JSON
// object.
func WireVersion(doc []byte) string { return httpwire.WireVersion(doc) }
