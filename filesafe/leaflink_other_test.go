//go:build darwin || dragonfly || freebsd || illumos || linux || openbsd

package filesafe

import "syscall"

// extraLinkErrnos is empty here: ELOOP and EMLINK are this platform's link
// errnos, with DragonFly's EINVAL a row of its own.
var extraLinkErrnos []syscall.Errno
