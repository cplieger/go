package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
)

// ListenTLS binds s as Listen does and serves TLS on it from c's TLSConfig,
// so the listener negotiates HTTP/2 and sends c's live serving certificate
// on every handshake. A nil store is refused; every other error is Listen's.
func ListenTLS(ctx context.Context, s ListenSetting, c *Certs) (net.Listener, error) {
	if c == nil {
		return nil, errors.New("httpserver: ListenTLS needs a certificate store")
	}
	ln, err := Listen(ctx, s)
	if err != nil {
		return nil, err
	}
	return tls.NewListener(ln, c.TLSConfig()), nil
}
