// Package ownersock is a socket file only the app's own user can use, for
// commands to the running app. Three things guard it: the folder is the
// app's alone, the file is too, and each end asks the kernel who the other
// is before a byte is read or written. The last one holds where a disk does
// not keep rights, and against another user's program in the app's place.
package ownersock

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/slogx"
)

// ErrNotReached is a call that did not leave: no app is there, or the socket
// belongs to another user.
var ErrNotReached = errors.New("the app was not reached")

// longest is the longest path of a socket the system takes.
const longest = 107

// Listen opens the socket at path, in a folder of its own that it makes if
// needed. It fails while another app has it, after waiting ten seconds for
// one that is just ending. Close removes the file.
func Listen(path string, log *slog.Logger) (net.Listener, error) {
	return ListenFor(path, os.Geteuid(), log)
}

// ListenFor is Listen for a program of two halves, such as one with all rights
// and one with none: the user guest may connect too, by number and nobody else.
// The socket is given to guest if this user may do that, as root may, and the
// folder lets others through without showing them what is in it. Else everybody
// gets as far as the socket, and there the number alone decides.
func ListenFor(path string, guest int, log *slog.Logger) (net.Listener, error) {
	if len(path) > longest || !filepath.IsAbs(path) {
		return nil, fmt.Errorf("the path of a socket is absolute and at most %d bytes long, not %q", longest, path)
	}
	if nobody(os.Geteuid()) || nobody(guest) {
		return nil, errors.New("a socket needs users of their own: the system shows \"nobody\" for everybody it does not know")
	}
	dir, err := filesafe.Private(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	ctx, stop := context.WithTimeout(context.Background(), wait)
	defer stop()
	lock, err := dir.Lock(ctx, filepath.Base(path)+".lock")
	if err != nil {
		return nil, fmt.Errorf("another app has the socket: %w", err)
	}
	l, err := listen(dir.Root(), path)
	if err == nil && guest != os.Geteuid() {
		if err = letIn(dir.Root(), filepath.Base(path), guest); err != nil {
			l.Close()
		}
	}
	if err != nil {
		lock.Close()
		return nil, err
	}
	return &listener{UnixListener: l, guest: guest, lock: lock, log: log, refused: slogx.Rarely{Every: time.Minute}}, nil
}

// letIn opens the way to the socket for guest.
func letIn(folder *os.Root, name string, guest int) error {
	err := folder.Chmod(".", 0o711)
	if err == nil {
		err = folder.Lchown(name, guest, -1)
	}
	if errors.Is(err, fs.ErrPermission) {
		err = folder.Chmod(name, 0o666) // Accept asks everybody for their number
	}
	return err
}

// wait is how long Listen waits for an app that is ending.
var wait = 10 * time.Second

// listen is called with the lock held, so whatever socket is at path is dead.
// All but the socket itself goes through the opened folder, the right one even
// if somebody who can write to the one above puts another in its place.
func listen(folder *os.Root, path string) (*net.UnixListener, error) {
	name := filepath.Base(path)
	info, err := folder.Lstat(name)
	switch {
	case err == nil && info.Mode().Type() == fs.ModeSocket:
		err = folder.Remove(name)
	case err == nil:
		err = &fs.PathError{Op: "listen", Path: path, Err: errors.New("something else is there")}
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	}
	if err != nil {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := folder.Chmod(name, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

type listener struct {
	*net.UnixListener
	guest   int
	lock    *filesafe.Lock
	log     *slog.Logger
	refused slogx.Rarely
}

// AcceptUnix must not be a way around Accept.
func (l *listener) AcceptUnix() (*net.UnixConn, error) {
	for {
		c, err := l.UnixListener.AcceptUnix()
		if err != nil {
			return nil, err
		}
		user, err := peer(c)
		if err == nil && (user == os.Geteuid() || user == l.guest) {
			return c, nil
		}
		c.Close()
		l.refused.Do(func(skipped int) {
			l.log.Warn("a command from another user was refused", "user", user, "error", err, "skipped", skipped)
		})
	}
}

func (l *listener) Accept() (net.Conn, error) {
	c, err := l.AcceptUnix()
	if err != nil {
		return nil, err // not c, which would be an interface that is not nil
	}
	return c, nil
}

func (l *listener) Close() error {
	return errors.Join(l.UnixListener.Close(), l.lock.Close())
}

// Client sends every request to the app at path, whatever its address says,
// and follows no redirect. An error that is ErrNotReached means that nothing
// was sent.
func Client(path string) *http.Client { return ClientOf(path, os.Geteuid()) }

// ClientOf is Client for the guest of ListenFor: the app at path must run as the
// user app, 0 for root. That also holds where the other half can write to the
// folder: a link to a socket of this program's own leads to a user that is not
// app, so nothing is sent. The two must be different users.
func ClientOf(path string, app int) *http.Client {
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &http.Client{CheckRedirect: noRedirect, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := dial(ctx, path, app)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrNotReached, err)
			}
			return c, nil
		},
	}}
}

func dial(ctx context.Context, path string, app int) (net.Conn, error) {
	if nobody(os.Geteuid()) {
		return nil, errors.New("this command runs as \"nobody\"; run it as the app's own user")
	}
	c, err := (&net.Dialer{}).DialUnix(ctx, "unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	user, err := peer(c)
	switch {
	case err != nil:
	case nobody(app):
		err = errors.New("the app must not run as \"nobody\": the system shows that for everybody it does not know")
	case user != app:
		err = fmt.Errorf("it runs as user %d and not as %d; run this command as the app's own user", user, app)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// peer is the user of the other end: who connected, or who listens. It is a
// variable so that a test can be somebody else.
var peer = func(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	var who *syscall.Ucred
	var asked error
	if err := raw.Control(func(fd uintptr) {
		who, asked = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if asked != nil {
		return -1, asked
	}
	return int(who.Uid), nil
}

// nobody reports whether user is the number the system also shows for every
// user it cannot name, as from outside a container.
var nobody = func(user int) bool {
	text, err := os.ReadFile("/proc/sys/kernel/overflowuid")
	return user < 0 || user == 65534 || err == nil && strconv.Itoa(user) == strings.TrimSpace(string(text))
}
