package ssrf

import (
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"net/url"
	"strconv"
)

// The SOCKS5 client is our own because Go's gives the proxy whatever name it is
// asked for and returns its refusals as text.

const (
	socksVersion  = 5
	socksNoLogin  = 0
	socksPassword = 2
	socksNoMethod = 0xff
	socksIPv4     = 1
	socksName     = 3
	socksIPv6     = 4
)

// socksLogin agrees on a login with the proxy (RFC 1928 section 3, RFC 1929).
func socksLogin(conn net.Conn, user *url.Userinfo) *ProxyError {
	hello := []byte{socksVersion, 1, socksNoLogin}
	if user != nil {
		hello = []byte{socksVersion, 2, socksNoLogin, socksPassword}
	}
	choice, err := exchange(conn, hello, 2)
	switch {
	case err != nil:
		return closed(err)
	case choice[0] == socksVersion && choice[1] == socksNoLogin:
		return nil
	case choice[0] == socksVersion && choice[1] == socksNoMethod:
		return &ProxyError{Reason: ProxyAuthRequired}
	case choice[0] != socksVersion || choice[1] != socksPassword || user == nil:
		return &ProxyError{Reason: ProxyBadResponse}
	}
	name := user.Username()
	pass, _ := user.Password()
	login := append([]byte{1, byte(len(name))}, name...)    //nolint:gosec // G115: CheckURL holds it to 255
	login = append(append(login, byte(len(pass))), pass...) //nolint:gosec // G115: CheckURL holds it to 255
	status, err := exchange(conn, login, 2)
	switch {
	case err != nil:
		return closed(err)
	case status[1] != 0: // status[0] is a version that some servers get wrong
		return &ProxyError{Reason: ProxyAuthRequired}
	}
	return nil
}

// socksConnect asks for a tunnel to target, "address:port" or "name:port", and
// reads the reply to its last byte, so nothing of the proxy's is left before
// the server's first.
func socksConnect(conn net.Conn, target string) *ProxyError {
	host, portText, _ := net.SplitHostPort(target)
	port, _ := strconv.ParseUint(portText, 10, 16)
	req := []byte{socksVersion, 1, 0}
	switch ip, err := netip.ParseAddr(host); {
	case err != nil:
		req = append(append(req, socksName, byte(len(host))), host...) //nolint:gosec // G115: a checked name has at most 253 bytes
	case ip.Is4():
		req = append(append(req, socksIPv4), ip.AsSlice()...)
	default:
		req = append(append(req, socksIPv6), ip.AsSlice()...)
	}
	// The fifth byte begins the address: a name's length, or a first octet.
	head, err := exchange(conn, binary.BigEndian.AppendUint16(req, uint16(port)), 5)
	if err != nil {
		return closed(err)
	}
	if head[0] != socksVersion || head[2] != 0 {
		return &ProxyError{Reason: ProxyBadResponse}
	}
	switch head[1] {
	case 0:
	case 1, 3, 4, 5, 6: // general failure, no route, refused, TTL: RFC 1928 section 6
		return &ProxyError{Reason: ProxyUnavailable}
	default:
		return &ProxyError{Reason: ProxyRefused}
	}
	rest := map[byte]int{socksIPv4: 3 + 2, socksIPv6: 15 + 2, socksName: int(head[4]) + 2}[head[3]]
	if rest == 0 {
		return &ProxyError{Reason: ProxyBadResponse}
	}
	if _, err := io.ReadFull(conn, make([]byte, rest)); err != nil {
		return closed(err)
	}
	return nil
}

// exchange sends msg and reads n bytes of the answer.
func exchange(conn net.Conn, msg []byte, n int) ([]byte, error) {
	if _, err := conn.Write(msg); err != nil {
		return nil, err
	}
	answer := make([]byte, n)
	_, err := io.ReadFull(conn, answer)
	return answer, err
}
