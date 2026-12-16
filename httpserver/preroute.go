package httpserver

import (
	"slices"

	"github.com/cplieger/go/errcode"
)

// preRouteCodes are the codes the whole-listener gates write at their
// defaults before any handler runs.
var preRouteCodes = [...]errcode.Code{
	hostRefusalCode,
	loopbackRefusalCode,
	codeNonCanonicalPath,
	codeAuthHTTPSRequired,
	codeForwardedProtoRequired,
	codeCrossOriginRefused,
}

// PreRouteCodes returns the codes httpserver's whole-listener gates write
// before any handler runs, each at its default: HostPolicy's, LoopbackOnly's,
// CanonicalPaths', and the codes HTTPSGate and HTTPGate answer, their
// cross-origin check's included. A code set with WithLoopbackError is the
// app's own and not listed, and neither is a code written inside a handler or
// by middleware an app mounts on some routes only. The slice is the caller's
// own.
func PreRouteCodes() []errcode.Code {
	return slices.Clone(preRouteCodes[:])
}
