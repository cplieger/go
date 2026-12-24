package ssrf

import (
	"encoding/binary"
	"io"
	"net"
)

// SOCKS5 wire values, RFC 1928 and RFC 1929.
const (
	socksVersion     = 0x05
	socksNoAuth      = 0x00
	socksUserPass    = 0x02
	socksNoMethod    = 0xff
	socksUserPassVer = 0x01
	socksConnect     = 0x01
	socksATypIPv4    = 0x01
	socksATypDomain  = 0x03
	socksATypIPv6    = 0x04
)

// The SOCKS5 REP values that mean the proxy failed on its side (RFC 1928
// section 6).
const (
	socksGeneralFailure  = 0x01
	socksNetUnreachable  = 0x03
	socksHostUnreachable = 0x04
	socksConnRefused     = 0x05
	socksTTLExpired      = 0x06
)

// socks5Reply reads the proxy's answer to a socks5Request. It reads exactly
// the reply's bytes, so the connection holds nothing of the proxy's after it.
func socks5Reply(conn net.Conn) (ProxyReason, error) {
	var head [5]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return ioReason(err), err
	}
	if head[0] != socksVersion || head[2] != 0 {
		return ProxyBadResponse, nil
	}
	switch head[1] {
	case 0:
	case socksGeneralFailure, socksNetUnreachable, socksHostUnreachable, socksConnRefused, socksTTLExpired:
		return ProxyUnavailable, nil
	default:
		return ProxyRefused, nil
	}
	// head[4] is BND.ADDR's first byte: the domain's length, or the
	// address's first octet.
	var rest int
	switch head[3] {
	case socksATypIPv4:
		rest = net.IPv4len - 1 + 2
	case socksATypIPv6:
		rest = net.IPv6len - 1 + 2
	case socksATypDomain:
		rest = int(head[4]) + 2
	default:
		return ProxyBadResponse, nil
	}
	if _, err := io.ReadFull(conn, make([]byte, rest)); err != nil {
		return ioReason(err), err
	}
	return 0, nil
}

// socks5Auth offers no authentication, and username/password when the URL
// carries userinfo, then runs the method the proxy picks.
func socks5Auth(conn net.Conn, pt *proxyTarget) (ProxyReason, error) {
	greeting := []byte{socksVersion, 1, socksNoAuth}
	if pt.auth {
		greeting = []byte{socksVersion, 2, socksNoAuth, socksUserPass}
	}
	if _, err := conn.Write(greeting); err != nil {
		return ioReason(err), err
	}
	var choice [2]byte
	if _, err := io.ReadFull(conn, choice[:]); err != nil {
		return ioReason(err), err
	}
	switch {
	case choice[0] != socksVersion:
		return ProxyBadResponse, nil
	case choice[1] == socksNoMethod:
		return ProxyAuthRequired, nil
	case choice[1] == socksNoAuth:
		return 0, nil
	case choice[1] != socksUserPass || !pt.auth:
		return ProxyBadResponse, nil
	}
	if _, err := conn.Write(pt.socksAuth); err != nil {
		return ioReason(err), err
	}
	var status [2]byte
	if _, err := io.ReadFull(conn, status[:]); err != nil {
		return ioReason(err), err
	}
	// Only STATUS is checked (RFC 1929 section 2): VER is ignored as curl's
	// lib/socks.c does, since some servers echo 5 there.
	if status[1] != 0 {
		return ProxyAuthRequired, nil
	}
	return 0, nil
}

// socks5Request is the CONNECT request for target and port, with ATYP domain
// for a name and ATYP IPv4 or IPv6 for an address.
func socks5Request(target tunnelTarget, port uint16) []byte {
	req := []byte{socksVersion, socksConnect, 0}
	switch {
	case target.name != "":
		req = append(req, socksATypDomain, byte(len(target.name))) //nolint:gosec // fixedName returns names the address check holds to maxDNSName bytes
		req = append(req, target.name...)
	case target.ip.Is4():
		req = append(req, socksATypIPv4)
		req = append(req, target.ip.AsSlice()...)
	default:
		req = append(req, socksATypIPv6)
		req = append(req, target.ip.AsSlice()...)
	}
	return binary.BigEndian.AppendUint16(req, port)
}

// socks5AuthMessage is the RFC 1929 username/password request for a login
// proxyrule.CheckURL admitted, so within section 2's bounds: a username of 1
// to 255 bytes and a password of at most 255.
func socks5AuthMessage(user, pass string) []byte {
	msg := make([]byte, 0, 3+len(user)+len(pass))
	msg = append(msg, socksUserPassVer, byte(len(user))) //nolint:gosec // CheckURL holds it to 1-255
	msg = append(msg, user...)
	msg = append(msg, byte(len(pass))) //nolint:gosec // CheckURL holds it to 255
	return append(msg, pass...)
}
