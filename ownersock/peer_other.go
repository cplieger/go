//go:build !linux

package ownersock

import (
	"errors"
	"fmt"
	"net"
)

var errPeerCredLinuxOnly = errors.New("peer credentials are read on Linux only")

// errListenLinuxOnly is Listen's refusal here: Accept could read no peer's
// uid, and filesafe judges no directory's custody.
var errListenLinuxOnly = fmt.Errorf("ownersock: Listen serves on Linux only: %w", errors.ErrUnsupported)

func platformErr() error { return errListenLinuxOnly }

// socketPeerUID refuses every peer: the check reads Linux's SO_PEERCRED.
func socketPeerUID(*net.UnixConn) (int, error) {
	return -1, errPeerCredLinuxOnly
}
