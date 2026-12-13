package pushtest

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// listener counts connections and serves the raw failure modes itself;
// the others go on to the httptest server's TLS listener.
type listener struct {
	net.Listener
	srv   *Server
	conns map[*conn]struct{}
	n     int
	mu    sync.Mutex
}

type conn struct {
	net.Conn
	l    *listener
	once sync.Once
}

func (c *conn) Close() error {
	c.once.Do(func() {
		c.l.mu.Lock()
		delete(c.l.conns, c)
		c.l.mu.Unlock()
	})
	return c.Conn.Close()
}

func (l *listener) Accept() (net.Conn, error) {
	for {
		nc, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		c := &conn{Conn: nc, l: l}
		l.mu.Lock()
		l.conns[c] = struct{}{}
		l.n++
		l.mu.Unlock()
		switch m := l.srv.currentMode(); m {
		case ModeAnswer, ModeNeverAnswer:
			return c, nil
		case ModeStallHandshake:
		default:
			go l.srv.serveRaw(c, m)
		}
	}
}

func (l *listener) accepted() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n
}

func (l *listener) open() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.conns)
}

func (l *listener) closeAll() {
	l.mu.Lock()
	cs := make([]*conn, 0, len(l.conns))
	for c := range l.conns {
		cs = append(cs, c)
	}
	l.mu.Unlock()
	for _, c := range cs {
		_ = c.Close()
	}
}

// rawTimeout ends a raw-mode connection the client never closes.
const rawTimeout = 10 * time.Second

// serveRaw answers one connection in a failure mode, writing the bytes
// net/http's server would refuse to write.
func (s *Server) serveRaw(c *conn, m Mode) {
	defer c.Close()
	cert, proto := s.certs.leaf, alpnHTTP1
	switch m {
	case ModeWrongName:
		cert = s.certs.wrong
	case ModeGoAway:
		proto = alpnH2
	case ModeAnswer, ModeNeverAnswer, ModeCloseBeforeAnswer, ModeCloseMidAnswer,
		ModeMalformedStatus, ModeControlByteLocation, ModeBytesAfterAnswer, ModeStallHandshake:
		// The leaf certificate over HTTP/1.1.
	}
	tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{proto}, MinVersion: tls.VersionTLS12})
	ctx, cancel := context.WithTimeout(context.Background(), rawTimeout)
	defer cancel()
	_ = tc.SetDeadline(time.Now().Add(rawTimeout))
	if err := tc.HandshakeContext(ctx); err != nil {
		return
	}
	if m == ModeGoAway {
		goAway(tc)
		return
	}
	br := bufio.NewReader(tc)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, req.Body)
	switch m {
	case ModeCloseBeforeAnswer:
		return
	case ModeCloseMidAnswer:
		_, _ = io.WriteString(tc, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n")
		return
	case ModeMalformedStatus:
		_, _ = io.WriteString(tc, "HTTP/1.1 "+Marker+" OK\r\nContent-Length: 0\r\n\r\n")
	case ModeControlByteLocation:
		_, _ = io.WriteString(tc, "HTTP/1.1 302 Found\r\nLocation: https://fcm.googleapis.com/"+Marker+"\x01\r\nContent-Length: 0\r\n\r\n")
	case ModeBytesAfterAnswer:
		_, _ = io.WriteString(tc, "HTTP/1.1 202 Accepted\r\nContent-Length: 0\r\n\r\n"+Marker)
	case ModeAnswer, ModeNeverAnswer, ModeGoAway, ModeStallHandshake, ModeWrongName:
		// Write nothing.
	}
	// Wait for the client's close, so a test that reads Open() == 0 knows
	// the client has read everything the server sent.
	_, _ = io.Copy(io.Discard, br)
}

// goAway reads one HTTP/2 request, then sends SETTINGS and a GOAWAY that
// keeps the request's stream (last stream 1) with Marker as debug data,
// and closes: net/http's client then fails the request with an
// http2.GoAwayError carrying the debug data.
func goAway(tc *tls.Conn) {
	preface := make([]byte, len("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"))
	if _, err := io.ReadFull(tc, preface); err != nil {
		return
	}
	for {
		var h [9]byte
		if _, err := io.ReadFull(tc, h[:]); err != nil {
			return
		}
		n := int(h[0])<<16 | int(h[1])<<8 | int(h[2])
		if _, err := io.CopyN(io.Discard, tc, int64(n)); err != nil {
			return
		}
		const typeData, typeHeaders, flagEndStream = 0x0, 0x1, 0x1
		stream := binary.BigEndian.Uint32(h[5:]) & 0x7fffffff
		if stream == 1 && (h[3] == typeData || h[3] == typeHeaders) && h[4]&flagEndStream != 0 {
			break
		}
	}
	// A SETTINGS frame, then a GOAWAY: last stream 1, NO_ERROR, Marker.
	const goAwayLen byte = 8 + byte(len(Marker))
	out := make([]byte, 0, 9+9+int(goAwayLen))
	out = append(out,
		0, 0, 0, 0x4, 0, 0, 0, 0, 0,
		0, 0, goAwayLen, 0x7, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0)
	out = append(out, Marker...)
	if _, err := tc.Write(out); err != nil {
		return
	}
	_ = tc.CloseWrite()
	_, _ = io.Copy(io.Discard, tc)
}
