//go:build unix && !linux

package filesafe

import "testing"

// watchOpens cannot watch opens here: these kernels have no open event, so
// the returned function reports none and a test checks only the outcome.
func watchOpens(t *testing.T, _ string) func() bool {
	t.Helper()
	return func() bool { return false }
}
