package ownersock

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// socketPeerUID is the uid of [socketPeerCred].
func socketPeerUID(c *net.UnixConn) (int, error) {
	cred, err := socketPeerCred(c)
	return cred.UID, err
}

// socketPeerCred reads what SO_PEERCRED (unix(7)) recorded for the peer when it
// called connect(2) or listen(2). With an error the UID is -1.
func socketPeerCred(c *net.UnixConn) (Cred, error) {
	none := Cred{UID: -1}
	rc, err := c.SyscallConn()
	if err != nil {
		return none, err
	}
	var (
		cred    *syscall.Ucred
		credErr error
	)
	if err := rc.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return none, err
	}
	if credErr != nil {
		return none, fmt.Errorf("SO_PEERCRED: %w", credErr)
	}
	overflow, unknown := overflowUID()
	switch {
	case unknown != nil:
		return none, errOverflowUnknown
	case int64(cred.Uid) == overflow:
		return none, errOverflowPeer
	}
	return Cred{PID: int(cred.Pid), UID: int(cred.Uid), GID: int(cred.Gid)}, nil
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
