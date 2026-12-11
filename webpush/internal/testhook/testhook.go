// Package testhook lets webpush/pushtest build a Sender that reaches its
// test server. Being internal, code outside the module cannot import it.
package testhook

import (
	"context"
	"crypto/x509"
	"net"
	"time"
)

// Hooks are set on one Sender's own transport and fields. A zero field
// keeps New's value.
type Hooks struct {
	// DialTLS replaces the transport's TLS dial, under the connect budget.
	// It returns a *tls.Conn, so net/http reads the negotiated protocol.
	DialTLS     func(ctx context.Context, network, addr string) (net.Conn, error)
	RootCAs     *x509.CertPool
	Now         func() time.Time
	SendTimeout time.Duration
}

// NewSender runs webpush.New on cfg, a webpush.Config, and applies h to
// the *webpush.Sender it returns. webpush's init sets it; the types are
// any because this package cannot import webpush.
var NewSender func(cfg any, h Hooks) (any, error)
