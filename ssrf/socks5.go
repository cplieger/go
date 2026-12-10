package ssrf

import (
	"encoding/binary"
	"io"
	"net"
	"net/netip"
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

// socks5Connect runs the SOCKS5 handshake on conn and asks for a tunnel to
// host, an IP literal or a fixed host name, and port. It reads exactly the
// reply's bytes, so the connection holds nothing of the proxy's after it.
func socks5Connect(conn net.Conn, pt *proxyTarget, host string, port uint16) (ProxyReason, error) {
	if reason, err := socks5Auth(conn, pt); reason != 0 {
		return reason, err
	}
	if _, err := conn.Write(socks5Request(host, port)); err != nil {
		return ioReason(err), err
	}
	var head [5]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return ioReason(err), err
	}
	if head[0] != socksVersion || head[2] != 0 {
		return ProxyBadResponse, nil
	}
	if head[1] != 0 {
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

// socks5Request is the CONNECT request for host and port, with ATYP IPv4 or
// IPv6 for an IP literal and ATYP domain for a name, which WithFixedHosts
// holds to 253 bytes.
func socks5Request(host string, port uint16) []byte {
	req := []byte{socksVersion, socksConnect, 0}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is4() {
			req = append(req, socksATypIPv4)
		} else {
			req = append(req, socksATypIPv6)
		}
		req = append(req, ip.AsSlice()...)
	} else {
		// A name is a WithFixedHosts entry, held to maxDNSName bytes by
		// canonicalFixedHosts (TestWithFixedHosts_refusesAnInvalidEntry).
		req = append(req, socksATypDomain, byte(len(host))) //nolint:gosec // bounded above

		req = append(req, host...)
	}
	return binary.BigEndian.AppendUint16(req, port)
}

// socks5AuthMessage is the RFC 1929 username/password request, or false when
// a field is out of the section 2 bounds: a username of 1 to 255 bytes and a
// password of at most 255.
func socks5AuthMessage(user, pass string) ([]byte, bool) {
	ulen, plen := len(user), len(pass)
	if ulen < 1 || ulen > 255 || plen > 255 {
		return nil, false
	}
	msg := make([]byte, 0, 3+ulen+plen)
	msg = append(msg, socksUserPassVer, byte(ulen))
	msg = append(msg, user...)
	msg = append(msg, byte(plen))
	return append(msg, pass...), true
}
