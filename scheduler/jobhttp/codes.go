package jobhttp

import "github.com/cplieger/go/httpserver/v2"

// CodeSpecs answers the codes the job rows and the start rows answer, for
// Catalog.AddOwned. store_unavailable is the recovery gate's and is not
// declared here.
func CodeSpecs() map[httpserver.ErrorCode]httpserver.CodeSpec {
	return nil
}
