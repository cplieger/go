//go:build !unix

package httpserver

import "os"

// fileOwner is -1: this platform reports no owner, so no key file passes.
func fileOwner(os.FileInfo) int64 { return -1 }
