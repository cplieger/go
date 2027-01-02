package trigger

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
)

// slowListener ends Accept at once when it is closed, and its Close only after finish.
type slowListener struct{ down, finish chan struct{} }

func (l *slowListener) Accept() (net.Conn, error) { <-l.down; return nil, net.ErrClosed }
func (*slowListener) Addr() net.Addr              { return &net.UnixAddr{} }
func (l *slowListener) Close() error              { close(l.down); <-l.finish; return nil }

// Whoever waits for Serve may open the same socket anew, so the Close of the old one is over.
func TestServe_returnsAfterTheCloseOfItsListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		ln := &slowListener{down: make(chan struct{}), finish: make(chan struct{})}
		var err error
		returned := false
		go func() {
			err = (&Server[string]{}).Serve(ctx, ln)
			returned = true
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if returned {
			t.Error("Serve returned while Close still ran")
		}
		close(ln.finish)
		synctest.Wait()
		if !returned || err != nil {
			t.Errorf("after Close: returned %v with %v, want true with nil", returned, err)
		}
	})
}
