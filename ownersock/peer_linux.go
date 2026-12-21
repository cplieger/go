package ownersock

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// platformErr is nil: Listen serves on Linux, where SO_PEERCRED and
// filesafe's custody judge both work.
func platformErr() error { return nil }

// socketPeerUID reads the uid SO_PEERCRED (unix(7)) recorded for the peer
// when it called connect(2) or listen(2).
func socketPeerUID(c *net.UnixConn) (int, error) {
	rc, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	var (
		cred    *syscall.Ucred
		credErr error
	)
	if err := rc.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if credErr != nil {
		return -1, fmt.Errorf("SO_PEERCRED: %w", credErr)
	}
	if int64(cred.Uid) == overflowUID() {
		return -1, errOverflowPeer
	}
	return int(cred.Uid), nil
}

// overflowUID reads /proc/sys/kernel/overflowuid at each check, so a change
// of the setting is followed, and falls back to the kernel's default 65534
// where that file cannot be read.
var overflowUID = func() int64 {
	b, err := os.ReadFile("/proc/sys/kernel/overflowuid")
	if err != nil {
		return 65534
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 65534
	}
	return n
}
