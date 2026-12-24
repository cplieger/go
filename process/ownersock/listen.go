package ownersock

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/slogx"
)

// errBadPath and errLiveServer are Listen's refusals that need no detail.
var (
	errBadPath    = errors.New("ownersock: the socket path is not an absolute, clean file path")
	errLiveServer = errors.New("ownersock: a server is already listening on the socket path")
)

// errOverflowPeer refuses a peer whose uid is the kernel's overflow uid, the
// number user_namespaces(7) gives every uid with no mapping in this user
// namespace, so a peer of that uid cannot be told from an unmapped one.
var errOverflowPeer = errors.New("ownersock: the peer's uid is the kernel's overflow uid, which every unmapped uid also reads as")

// maxPathLen is the longest socket path that binds: unix(7) gives sun_path
// 108 bytes, and a pathname socket's path is NUL-terminated inside it.
const maxPathLen = 107

// probeTimeout bounds the dial that asks whether a socket left at the path
// still has a server behind it.
const probeTimeout = 2 * time.Second

// warnEvery is how long a refused uid's WARN line silences the next ones.
const warnEvery = time.Minute

// warnUIDs is how many refused uids keep a window of their own. Only the
// server's uid and root can connect to the 0600 socket, so a host refuses
// one or two; the cap bounds the map against a root peer that connects under
// uid after uid, whose refusals then share one overflow line.
const warnUIDs = 16

// Config describes the admin socket [Listen] binds.
type Config struct {
	// Logger receives the refusal warnings; nil is slog.Default().
	Logger *slog.Logger
	// Path is the socket's absolute, clean path, at most 107 bytes, in a
	// directory of its own. A missing directory is made at 0700, with those
	// above it.
	Path string
}

// Test seams, read by each Listen, Dial or Client.
var (
	peerUID       = socketPeerUID
	serverPeerUID = socketPeerUID
	now           = time.Now
	probeDial     = (&net.Dialer{}).DialContext
	clientDial    = (&net.Dialer{}).DialUnix
	chmod         = (*os.Root).Chmod
	// lockWait bounds the wait for the socket's lock, which a start holds only
	// across the probe (probeTimeout at most) and the bind.
	lockWait = 10 * time.Second
)

// Listen binds c.Path's socket at 0600 behind a peer-checking Accept; Close
// removes it. filesafe.Private makes the directory at 0700, or refuses one
// that is a link, another user's or writable by every user. On a path over 107
// bytes, not absolute or not clean, it fails before touching the directory. A
// live socket refuses start, a dead one is replaced, any other file stays.
// Starts take turns on a lock on c.Path+".lock".
func Listen(c Config) (net.Listener, error) {
	path := c.Path
	if err := checkPathLen(path); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return nil, errBadPath
	}
	logger := c.Logger
	if logger == nil {
		logger = slog.Default()
	}
	dir, err := filesafe.Private(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("ownersock: socket directory: %w", err)
	}
	defer dir.Close()
	// The chmod below goes through this root, opened before the bind, so a
	// name swapped since is never followed out of the directory.
	root, err := os.OpenRoot(dir.Path())
	if err != nil {
		return nil, fmt.Errorf("ownersock: socket directory: %w", err)
	}
	defer root.Close()
	// A holder that never lets go fails the start instead of hanging it.
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	lock, err := dir.Lock(ctx, filepath.Base(path)+".lock")
	if err != nil {
		return nil, fmt.Errorf("ownersock: socket lock: %w", err)
	}
	ul, err := bind(path)
	// The lock file holds no data, and closing it drops the lock whatever
	// Close reports, so its error says nothing about the bind.
	_ = lock.Close()
	if err != nil {
		return nil, err
	}
	// The socket is born with the umask's mode and set to 0600 only now, after
	// the bind. Accept refuses every uid but the server's, so the mode is a
	// second guard.
	if err := chmod(root, filepath.Base(path), 0o600); err != nil {
		// A listener bound a line earlier has nothing to report on Close.
		_ = ul.Close()
		return nil, fmt.Errorf("ownersock: setting the socket's mode: %w", err)
	}
	warns := slogx.NewLimited(warnEvery, warnUIDs)
	warns.Now = now
	return &listener{
		ul:      ul,
		uid:     os.Geteuid(),
		peerUID: peerUID,
		log:     logger,
		warns:   warns,
	}, nil
}

func checkPathLen(path string) error {
	if len(path) <= maxPathLen {
		return nil
	}
	return fmt.Errorf("ownersock: the socket path is %d bytes, over the %d a unix socket path holds",
		len(path), maxPathLen)
}

// bind binds first, so nothing is removed while the path is free.
// EADDRINUSE asks what is at the path, and a dead socket's removal is
// followed by one more bind, never a loop. The caller holds the socket's
// lock, so no other start removes or binds between the probe and the second
// bind.
func bind(path string) (*net.UnixListener, error) {
	ul, err := listenUnix(path)
	if !errors.Is(err, syscall.EADDRINUSE) {
		return ul, err
	}
	if rmErr := removeDeadSocket(path); rmErr != nil {
		return nil, rmErr
	}
	ul, err = listenUnix(path)
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, errLiveServer
	}
	return ul, err
}

func listenUnix(path string) (*net.UnixListener, error) {
	ul, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("ownersock: binding the socket: %w", err)
	}
	return ul, nil
}

// removeDeadSocket removes the socket at path when a dial finds no server
// behind it, and reports a path emptied since the bind (a server closing) as
// free. A live socket, a file that is not a socket (a symlink included) and
// a probe that fails any other way are refused and nothing is removed.
func removeDeadSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ownersock: reading the socket path: %w", err)
	}
	if fi.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("ownersock: the socket path is a %s, not a socket; refusing to replace it", fileKind(fi.Mode()))
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	conn, err := probeDial(ctx, "unix", path)
	switch {
	case err == nil:
		_ = conn.Close()
		return errLiveServer
	case errors.Is(err, syscall.ENOENT):
		return nil
	case !errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("ownersock: probing the socket: %w", err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("ownersock: removing a dead socket: %w", err)
	}
	return nil
}

func fileKind(m fs.FileMode) string {
	switch m.Type() {
	case 0:
		return "regular file"
	case fs.ModeDir:
		return "directory"
	case fs.ModeSymlink:
		return "symlink"
	default:
		return "special file"
	}
}

// listener holds the *net.UnixListener unexported so no caller reaches its
// AcceptUnix, which would skip the peer check.
type listener struct {
	ul      *net.UnixListener
	peerUID func(*net.UnixConn) (int, error)
	log     *slog.Logger
	warns   *slogx.Limited
	uid     int
}

// Accept returns the next connection whose peer is the server's uid. A
// refused connection is closed before any byte is read or written.
func (l *listener) Accept() (net.Conn, error) {
	for {
		c, err := l.ul.AcceptUnix()
		if err != nil {
			return nil, err
		}
		uid, err := l.peerUID(c)
		if err == nil && uid == l.uid {
			return &conn{UnixConn: c, uid: uid}, nil
		}
		if err != nil {
			uid = -1
		}
		// Logged before the close, so the line exists once the peer sees it.
		l.warn(uid, err)
		_ = c.Close()
	}
}

// Close stops the listener and removes the socket file.
func (l *listener) Close() error { return l.ul.Close() }

// Addr is the socket's address.
func (l *listener) Addr() net.Addr { return l.ul.Addr() }

// warn logs a refusal through warns, at most once per uid a minute (see
// warnUIDs for the cap).
func (l *listener) warn(uid int, cause error) {
	args := []any{"uid", uid, "server_uid", l.uid}
	if cause != nil {
		reason := slogx.Reason(cause)
		switch {
		case errors.Is(cause, errOverflowPeer):
			reason = "the peer's uid is the kernel's overflow uid, which every unmapped uid also reads as"
		case reason == "":
			reason = "the peer's uid could not be read"
		}
		args = append(args, "reason", reason)
	}
	l.warns.Log(context.Background(), l.log, slog.LevelWarn, strconv.Itoa(uid),
		"ownersock: refused a connection from another user", args...)
}

// conn is a connection Accept peer-checked, which ConnContext recognises; a
// connection [Dial] returns is not one.
type conn struct {
	*net.UnixConn
	uid int
}

type peerKey struct{}

// ConnContext is an http.Server ConnContext: it marks a connection this
// package's listener accepted and peer-checked, so [Peer] reports it on
// each request. Any other connection leaves ctx unmarked.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	if pc, ok := c.(*conn); ok {
		return context.WithValue(ctx, peerKey{}, pc.uid)
	}
	return ctx
}

// Peer returns the peer's uid and true when ctx carries [ConnContext]'s
// mark, and -1 and false otherwise.
func Peer(ctx context.Context) (uid int, ok bool) {
	uid, ok = ctx.Value(peerKey{}).(int)
	if !ok {
		return -1, false
	}
	return uid, true
}
