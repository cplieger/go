package filesafe

import (
	"syscall"
	"testing"
)

// NetBSD refuses a no-follow open of a link with EFTYPE, which the lease
// classes as a link like ELOOP (TestOpenRefusal_ARefusalNoRegularFileGivesIsRaced).
func TestLeafLinkErrno_NetBSDsEFTYPEIsALink(t *testing.T) {
	if !leafLinkErrno(syscall.EFTYPE) {
		t.Error("leafLinkErrno(EFTYPE) = false, want true")
	}
}
