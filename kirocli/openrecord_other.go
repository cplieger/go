//go:build !unix

package kirocli

import "os"

func openRecord(path string) (*os.File, error) {
	return os.Open(path) // #nosec G304 -- the caller's session directory
}
