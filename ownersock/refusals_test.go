package ownersock

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A caller tells Listen's refusals of a path apart by name, and none shows the path.
func TestListenRefusals(t *testing.T) {
	dir, path := sockPaths(t)
	listens(t, path, nil)
	file := filepath.Join(dir, "file.sock")
	if err := os.WriteFile(file, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		path string
		want error
	}{
		"another server listens":  {path, ErrServerRunning},
		"a file stands there":     {file, ErrNotSocket},
		"over the kernel's limit": {"/" + strings.Repeat("d", maxPathLen), ErrPathTooLong},
		"not absolute":            {"run/app.sock", ErrBadPath},
		"not clean":               {dir + "/../x/s.sock", ErrBadPath},
		"a zero byte":             {dir + "/s\x00.sock", ErrBadPath},
		"no file name":            {"/", ErrBadPath},
	} {
		ln, err := Listen(Config{Path: c.path})
		if err == nil {
			_ = ln.Close()
		}
		if !errors.Is(err, c.want) || strings.Contains(err.Error(), dir) {
			t.Errorf("%s: Listen = %v, want %v and no path", name, err, c.want)
		}
		for _, other := range []error{ErrServerRunning, ErrNotSocket, ErrPathTooLong, ErrBadPath} {
			if other != c.want && errors.Is(err, other) { //nolint:errorlint // the two names themselves
				t.Errorf("%s: %v also matches %v", name, err, other)
			}
		}
	}
	// The kernel would read this one as the path of the running server.
	if c, err := Dial(t.Context(), path+"\x00x", os.Geteuid()); !errors.Is(err, ErrBadPath) {
		t.Errorf("Dial with a zero byte in the path = %v, %v, want ErrBadPath", c, err)
	}
	if b, err := os.ReadFile(file); string(b) != "kept" {
		t.Errorf("the file at the path = %q (%v), want it untouched", b, err)
	}
}

// A handler sees which program called: here the test itself.
func TestPeerCred(t *testing.T) {
	_, path := sockPaths(t)
	seen := make(chan Cred, 1)
	srv := &httptest.Server{Listener: listens(t, path, nil), Config: &http.Server{
		ConnContext: ConnContext,
		Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			cred, ok := PeerCred(r.Context())
			if uid, marked := Peer(r.Context()); !ok || !marked || uid != cred.UID {
				t.Errorf("PeerCred = %+v, %v and Peer = %d, %v, want the same peer", cred, ok, uid, marked)
			}
			seen <- cred
		}),
	}}
	srv.Start()
	defer srv.Close()
	resp, err := Client(path).Get("http://admin/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got, want := <-seen, (Cred{PID: os.Getpid(), UID: os.Geteuid(), GID: os.Getegid()}); got != want {
		t.Errorf("PeerCred = %+v, want %+v", got, want)
	}
	if cred, ok := PeerCred(context.Background()); ok || cred != (Cred{}) {
		t.Errorf("PeerCred without a mark = %+v, %v, want nothing", cred, ok)
	}
}
