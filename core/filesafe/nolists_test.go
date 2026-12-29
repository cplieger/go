package filesafe

import "testing"

// withoutLists makes the list reader find no list, so a test of the mode path
// gives the same answer on a filesystem that keeps lists (OpenZFS, or a folder
// with default entries), where a decoded list is the whole answer.
func withoutLists(t *testing.T) {
	t.Helper()
	fakeXattrs(t, serveMany(nil))
}
