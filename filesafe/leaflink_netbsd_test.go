package filesafe

import "syscall"

// extraLinkErrnos are the link errnos of a no-follow open on this platform
// beyond ELOOP and EMLINK, rows of TestOpenRefusal_ARefusalNoRegularFileGivesIsRaced.
var extraLinkErrnos = []syscall.Errno{syscall.EFTYPE}
