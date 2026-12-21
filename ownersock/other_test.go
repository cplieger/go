//go:build !linux

package ownersock

import (
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestListen_refusesToStartOffLinux(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	for _, path := range []string{filepath.Join(dir, "s.sock"), "relative/s.sock"} {
		ln, err := Listen(Config{Path: path})
		if err == nil {
			_ = ln.Close()
			t.Fatalf("Listen(%q) succeeded off Linux, want refused", path)
		}
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("Listen(%q): %v, want it to match errors.ErrUnsupported", path, err)
		}
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat of the socket directory: %v, want it never made", err)
	}
}

func TestClient_refusesEveryServerOffLinux(t *testing.T) {
	root, err := os.MkdirTemp("", "os")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	path := filepath.Join(root, "s.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Skipf("this host binds no unix socket: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if err := ln.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		c, err := ln.AcceptUnix()
		if err != nil {
			got <- err
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		if n, err := c.Read(make([]byte, 512)); n != 0 || !errors.Is(err, io.EOF) {
			got <- errors.New("the server read a byte or no close")
			return
		}
		got <- nil
	}()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://admin/peer", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Client(path).Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("a request off Linux succeeded, want refused")
	}
	if oerr, ok := errors.AsType[*Error](err); !ok || oerr.Code != CodePeerRefused || !errors.Is(err, errPeerCredLinuxOnly) {
		t.Errorf("Client: %v, want %s with the Linux-only cause", err, CodePeerRefused)
	}
	if err := <-got; err != nil {
		t.Errorf("the planted server: %v, want the client's close with no byte", err)
	}
}
