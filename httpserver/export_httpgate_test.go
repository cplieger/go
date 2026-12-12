package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
)

// NewTrustedProxiesUnreadable is a TrustedProxies whose default gateways
// cannot be read, with no route watch.
func NewTrustedProxiesUnreadable(entries []string) *TrustedProxies {
	src := func() ([]netip.Addr, error) { return nil, errors.New("routes unreadable") }
	t, _ := newTrustedProxies(context.Background(), entries, trustOptions{src: src, logger: slog.New(slog.DiscardHandler)})
	return t
}
