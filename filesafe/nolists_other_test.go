//go:build !linux && !windows

package filesafe

import "testing"

// withoutLists has nothing to fake off Linux, where no list is read.
func withoutLists(*testing.T) {}
