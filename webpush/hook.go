package webpush

import (
	"crypto/tls"
	"errors"

	"github.com/cplieger/go/webpush/internal/testhook"
)

func init() { testhook.NewSender = newHookedSender }

func newHookedSender(cfg any, h testhook.Hooks) (any, error) {
	c, ok := cfg.(Config)
	if !ok {
		return nil, errors.New("webpush: testhook.NewSender takes a webpush.Config")
	}
	s, err := New(c)
	if err != nil {
		return nil, err
	}
	tr := safeTransport(c.Proxy)
	if h.RootCAs != nil {
		tr.TLSClientConfig = &tls.Config{RootCAs: h.RootCAs, MinVersion: tls.VersionTLS12}
	}
	if h.DialTLS != nil {
		tr.DialTLSContext = h.DialTLS
	}
	s.transport = withConnectBudget(tr)
	if h.Now != nil {
		s.now = h.Now
	}
	if h.SendTimeout > 0 {
		s.sendTimeout = h.SendTimeout
	}
	return s, nil
}
