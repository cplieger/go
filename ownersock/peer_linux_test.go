package ownersock

import (
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
)

// SO_PEERCRED (unix(7)) reports the connecting process's credentials, which
// for this test's own client are this process's.
func TestAccept_servesItsOwnUser(t *testing.T) {
	_, path := sockPaths(t)
	s := serve(t, listens(t, path, nil))
	body, err := get(t, path)
	if err != nil {
		t.Fatalf("a same-uid request: %v", err)
	}
	if want := "uid=" + strconv.Itoa(os.Geteuid()) + " ok=true"; body != want {
		t.Errorf("the handler saw %q, want %q", body, want)
	}
	if n := s.hits.Load(); n != 1 {
		t.Errorf("%d requests reached the handler, want 1", n)
	}
}

// A uid with no mapping in the user namespace reads as the overflow uid
// (user_namespaces(7)). The test makes this process's own uid the overflow
// uid, so the real credential reader meets that number on both sides.
func TestPeerUID_refusesTheOverflowUID(t *testing.T) {
	old := overflowUID
	overflowUID = func() int64 { return int64(os.Geteuid()) }
	t.Cleanup(func() { overflowUID = old })
	logs := &syncBuffer{}
	_, path := sockPaths(t)
	s := serve(t, listens(t, path, slog.New(slog.NewTextHandler(logs, nil))))

	refusedBeforeAnyByte(t, path)
	if !strings.Contains(logs.String(), `reason="the peer's uid is the kernel's overflow uid, which every unmapped uid also reads as"`) {
		t.Errorf("the server's WARN line does not name the overflow uid; logs: %s", logs)
	}
	_, err := get(t, path)
	if oerr := asError(t, err); oerr.Code != CodePeerRefused || !errors.Is(err, errOverflowPeer) {
		t.Errorf("the Client: %v, want %s caused by the overflow uid", err, CodePeerRefused)
	}
	if n := s.hits.Load(); n != 0 {
		t.Errorf("%d requests reached the handler, want 0", n)
	}
}
