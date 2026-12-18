//go:build !linux

package ownersock

import (
	"errors"
	"net"
)

var errPeerCredLinuxOnly = errors.New("peer credentials are read on Linux only")

// socketPeerUID refuses every peer: the check reads Linux's SO_PEERCRED.
func socketPeerUID(*net.UnixConn) (int, error) {
	return -1, errPeerCredLinuxOnly
}
