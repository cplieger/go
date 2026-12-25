package ownersock

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

var quiet = slog.New(slog.DiscardHandler)

// place is a path that is short enough, also on machines with long ones.
func place(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "os")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "run", "app.sock")
}

// serve answers "hello" at path until stop or the end of the test.
func serve(t *testing.T, path string, log *slog.Logger) (asked *atomic.Int64, stop func()) {
	t.Helper()
	l, err := Listen(path, log)
	if err != nil {
		t.Fatal(err)
	}
	asked = new(atomic.Int64)
	s := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = io.WriteString(w, "hello")
	})}
	over := make(chan struct{})
	go func() { _ = s.Serve(l); close(over) }()
	stop = func() {
		s.Close()
		<-over
	}
	t.Cleanup(stop)
	return asked, stop
}

func get(path string) (string, error) {
	resp, err := Client(path).Get("http://app/")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// other makes the app's end, or the caller's, see another user at the other
// end until the test ends. Call it before serve.
func other(t *testing.T, path string, app bool) {
	was := peer
	peer = func(c *net.UnixConn) (int, error) {
		u, err := was(c)
		if (c.LocalAddr().String() == path) == app {
			u++
		}
		return u, err
	}
	t.Cleanup(func() { peer = was })
}

func TestCall(t *testing.T) {
	path := place(t)
	if _, err := get(path); !errors.Is(err, ErrNotReached) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no app: %v", err)
	}
	serve(t, path, quiet)
	if got, err := get(path); got != "hello" || err != nil {
		t.Errorf("Get = %q, %v", got, err)
	}
	for name, want := range map[string]fs.FileMode{filepath.Dir(path): fs.ModeDir | 0o700, path: fs.ModeSocket | 0o600} {
		if info, err := os.Stat(name); err != nil || info.Mode() != want {
			t.Errorf("%s has the rights %v, %v; want %v", name, info.Mode(), err, want)
		}
	}
}

// Another user's call is cut before the app hears of it, and told once.
func TestAnotherUserCalls(t *testing.T) {
	path := place(t)
	var out bytes.Buffer
	other(t, path, true)
	asked, stop := serve(t, path, slog.New(slog.NewTextHandler(&out, nil)))
	for range 3 {
		if _, err := get(path); err == nil || errors.Is(err, ErrNotReached) {
			t.Errorf("Get = %v, want no answer, and no promise that nothing was sent", err)
		}
	}
	stop() // it may still be writing its log
	if asked.Load() != 0 {
		t.Error("the app heard another user")
	}
	if lines := strings.Count(out.String(), "another user was refused"); lines != 1 {
		t.Errorf("told %d times, want once: %s", lines, out.String())
	}
}

// A program of another user in the app's place gets nothing.
func TestAnotherUserListens(t *testing.T) {
	path := place(t)
	other(t, path, false)
	asked, _ := serve(t, path, quiet)
	if _, err := get(path); !errors.Is(err, ErrNotReached) || !strings.Contains(err.Error(), "as the app's own user") {
		t.Errorf("Get = %v", err)
	}
	if asked.Load() != 0 {
		t.Error("something was sent")
	}
}

func TestListenRefuses(t *testing.T) {
	path := place(t)
	for _, bad := range []string{"app.sock", "", "/" + strings.Repeat("x", 107)} {
		if _, err := Listen(bad, quiet); err == nil {
			t.Errorf("Listen took %q", bad)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(path, quiet); err == nil || !strings.Contains(err.Error(), "something else is there") {
		t.Errorf("a file at the path: %v", err)
	}
	if text, err := os.ReadFile(path); string(text) != "notes" {
		t.Errorf("the file was touched: %q, %v", text, err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(path, quiet); !errors.Is(err, filesafe.ErrOpenToWrite) {
		t.Errorf("a folder everybody can change: %v", err)
	}
	was := nobody
	nobody = func(int) bool { return true }
	defer func() { nobody = was }()
	if _, err := Listen(place(t), quiet); err == nil {
		t.Error("it listens as nobody")
	}
}

// Of many starts at once one gets the socket, and the next one gets it when
// that one ends, or when it was killed.
func TestOneAtATime(t *testing.T) {
	path := place(t)
	wait = 50 * time.Millisecond
	defer func() { wait = 10 * time.Second }()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var got []net.Listener
	for range 10 {
		wg.Go(func() {
			l, err := Listen(path, quiet)
			if err != nil {
				if !errors.Is(err, filesafe.ErrLocked) {
					t.Error(err)
				}
				return
			}
			mu.Lock()
			got = append(got, l)
			mu.Unlock()
		})
	}
	wg.Wait()
	if len(got) != 1 {
		t.Fatalf("%d have the socket, want 1", len(got))
	}
	got[0].Close()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Close left the socket: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestKilledApp$")
	cmd.Env = append(os.Environ(), "OWNERSOCK_TEST="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = out.Read(make([]byte, 1)) // it listens now
	if _, err := Listen(path, quiet); !errors.Is(err, filesafe.ErrLocked) {
		t.Errorf("beside a running app: %v", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the killed app left no socket, so this shows nothing: %v", err)
	}
	if _, err := get(path); !errors.Is(err, ErrNotReached) {
		t.Errorf("at a dead socket: %v", err)
	}
	serve(t, path, quiet)
	if got, err := get(path); got != "hello" {
		t.Errorf("after a killed app: %q, %v", got, err)
	}
}

func TestKilledApp(t *testing.T) {
	path := os.Getenv("OWNERSOCK_TEST")
	if path == "" {
		t.Skip("part of TestOneAtATime")
	}
	if _, err := Listen(path, quiet); err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("x")
	select {}
}

// A guest may connect, whoever is neither guest nor the app's own user may not.
func TestGuest(t *testing.T) {
	path := place(t)
	other(t, path, true) // every caller is me+1 to the app
	for guest, want := range map[int]string{os.Geteuid() + 1: "hello", os.Geteuid() + 2: ""} {
		l, err := Listen(path, quiet)
		if err != nil {
			t.Fatal(err)
		}
		l.(*listener).guest = guest
		s := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") })}
		over := make(chan struct{})
		go func() { _ = s.Serve(l); close(over) }()
		if got, _ := get(path); got != want {
			t.Errorf("guest %d, caller %d: %q, want %q", guest, os.Geteuid()+1, got, want)
		}
		s.Close()
		<-over
	}
	if _, err := ListenFor(place(t), 65534, quiet); err == nil {
		t.Error("nobody is a guest")
	}
}

// The system shows "nobody" for every user it does not know, so an app that
// runs as that could be anybody.
func TestNobodyIsNotTheApp(t *testing.T) {
	path, was := place(t), peer
	t.Cleanup(func() { peer = was })
	peer = func(c *net.UnixConn) (int, error) {
		if c.RemoteAddr().String() == path {
			return 65534, nil
		}
		return was(c)
	}
	serve(t, path, quiet)
	resp, err := ClientOf(path, 65534).Get("http://app/")
	if err == nil {
		resp.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "nobody") {
		t.Errorf("somebody the system does not know passes for the app: %v", err)
	}
}

// The real thing, with a process of another user: it reaches the app and
// demands that the app is root; a third user does not get that far.
func TestGuestProcess(t *testing.T) {
	if path := os.Getenv("OWNERSOCK_GUEST"); path != "" {
		resp, err := ClientOf(path, 0).Get("http://app/")
		if err != nil {
			_, _ = os.Stdout.WriteString("error: " + err.Error())
			os.Exit(0)
		}
		_, _ = io.Copy(os.Stdout, resp.Body)
		resp.Body.Close()
		os.Exit(0)
	}
	if path := os.Getenv("OWNERSOCK_LISTEN"); path != "" {
		l, err := ListenFor(path, 0, quiet)
		if err != nil {
			_, _ = os.Stdout.WriteString("error: " + err.Error())
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString("ready")
		_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") })) //nolint:gosec // G114: killed by the test
	}
	if os.Geteuid() != 0 {
		t.Skip("only root can start a process of another user")
	}
	path := place(t)
	base := filepath.Dir(filepath.Dir(path))
	program, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(base, 0o755), os.WriteFile(filepath.Join(base, "guest"), program, 0o755)); err != nil {
		t.Fatal(err)
	}
	l, err := ListenFor(path, 65532, quiet)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") })}
	go func() { _ = s.Serve(l) }()
	defer s.Close()
	for user, want := range map[uint32]string{65532: "hello", 65533: "permission denied"} {
		cmd := exec.Command(filepath.Join(base, "guest"), "-test.run=^TestGuestProcess$")
		cmd.Dir, cmd.Env = "/", []string{"OWNERSOCK_GUEST=" + path}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: user, Gid: user}}
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), want) {
			t.Errorf("user %d: %q, %v; want %q", user, out, err, want)
		}
	}
	if got, err := get(path); got != "hello" {
		t.Errorf("the app's own user beside the guest: %q, %v", got, err)
	}

	// The other way round: the half that listens may not give files away.
	theirs := filepath.Join(base, "theirs")
	if err := errors.Join(os.Mkdir(theirs, 0o700), os.Chown(theirs, 65532, 65532)); err != nil {
		t.Fatal(err)
	}
	weak := filepath.Join(theirs, "app.sock")
	cmd := exec.Command(filepath.Join(base, "guest"), "-test.run=^TestGuestProcess$")
	cmd.Dir, cmd.Env = "/", []string{"OWNERSOCK_LISTEN=" + weak}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65532, Gid: 65532}}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	word := make([]byte, 100)
	if n, _ := out.Read(word); string(word[:n]) != "ready" {
		t.Fatalf("a listener that is not root: %s", word[:n])
	}
	resp, err := ClientOf(weak, 65532).Get("http://app/")
	if err != nil {
		t.Fatalf("root as the guest of another user: %v", err)
	}
	resp.Body.Close()

	// That half puts a link to root's own socket in the place of its own.
	link := filepath.Join(theirs, "link.sock")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if resp, err := ClientOf(link, 65532).Get("http://app/"); !errors.Is(err, ErrNotReached) {
		t.Errorf("a link to this program's own socket = %v, want nothing sent", err)
		if err == nil {
			resp.Body.Close()
		}
	}
}
