package ownersock

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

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
	overflow, unknown := overflowUID()
	switch {
	case unknown != nil:
		return -1, errOverflowUnknown
	case int64(cred.Uid) == overflow:
		return -1, errOverflowPeer
	}
	return int(cred.Uid), nil
}

// overflowUID reads the kernel's overflow uid at each check, so a change of the
// setting is followed.
var overflowUID = func() (int64, error) {
	b, err := os.ReadFile("/proc/sys/kernel/overflowuid")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}
