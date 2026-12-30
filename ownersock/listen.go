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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/slogx"
)

// Listen's refusals of a path. Ask with [errors.Is]; a refusal of the directory or
// of the lock file matches filesafe's errors. None names the path, which the caller
// passed.
var (
	// ErrBadPath means a path that is not absolute and clean, or holds a zero byte.
	ErrBadPath = errors.New("ownersock: the socket path is not an absolute, clean file path")
	// ErrPathTooLong means a path over the 107 bytes a unix socket path holds.
	ErrPathTooLong = errors.New("ownersock: the socket path is too long")
	// ErrServerRunning means that another server listens on the socket.
	ErrServerRunning = errors.New("ownersock: a server is already listening on the socket path")
	// ErrNotSocket means that something else stands at the path. It is left there.
	ErrNotSocket = errors.New("ownersock: the socket path holds something that is not a socket")
)

var errLockReached = fmt.Errorf("the lock file grants another user access in a directory they can reach, so they could hold it and no start would succeed: %w",
	filesafe.ErrNoCustody)

// errOverflowPeer refuses a peer whose uid is the kernel's overflow uid, the
// number user_namespaces(7) gives every uid with no mapping in this user
// namespace, so a peer of that uid cannot be told from an unmapped one.
var errOverflowPeer = errors.New("ownersock: the peer's uid is the kernel's overflow uid, which every unmapped uid also reads as")

// errOverflowUnknown refuses every peer while the overflow uid cannot be read, since
// any uid could then be the one that stands for an unmapped one.
var errOverflowUnknown = errors.New("ownersock: /proc/sys/kernel/overflowuid cannot be read, so no peer's uid can be told from an unmapped one")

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
	// Logger receives the refusal warnings and the socket directory's reach
	// warning; nil is slog.Default().
	Logger *slog.Logger
	// Path is the socket's absolute, clean path, at most 107 bytes, in a
	// directory of its own that only root and the server's user can modify.
	// A missing directory is created at 0700, so its parent must be writable
	// by the server's user.
	Path string
}

// Test seams, read by each Listen, Dial or Client.
var (
	peerCred      = socketPeerCred
	serverPeerUID = socketPeerUID
	now           = time.Now
	probeDial     = (&net.Dialer{}).DialContext
	clientDial    = (&net.Dialer{}).DialUnix
	chmod         = (*os.Root).Chmod
	// leaseWait bounds the wait for the socket's lease, which a start holds
	// only across its reach check, the probe (probeTimeout at most) and the bind.
	leaseWait = 10 * time.Second
)

// Listen binds c.Path's socket at 0600 behind a peer-checking Accept; Close
// removes it unless another server has taken its place. filesafe.OpenPrivateDir creates the directory at 0700 or
// judges it, and filesafe.Trust{}.CheckCustody refuses it if anyone but root
// and the server's user can modify it or a directory above. On a path over
// 107 bytes, not absolute or not clean, it fails before touching the
// directory. A live socket refuses start,
// a dead one is replaced, any other file stays. Starts take turns on a lease
// on c.Path+".lock"; directory and lock refusals match filesafe's sentinels.
func Listen(c Config) (net.Listener, error) {
	path := c.Path
	if err := checkPath(path); err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || dir == path {
		return nil, ErrBadPath
	}
	logger := c.Logger
	if logger == nil {
		logger = slog.Default()
	}
	// Judged before OpenPrivateDir makes anything: whoever can modify the
	// path above the directory could redirect where it is made.
	if err := (filesafe.Trust{}).CheckCustody(filepath.Dir(dir), false); err != nil {
		return nil, newFileError("socket directory", err)
	}
	// The chmod below goes through this root, so a swap of the directory's name
	// after the bind cannot redirect it.
	root, reach, err := filesafe.OpenPrivateDir(dir)
	if err != nil {
		return nil, newFileError("socket directory", err)
	}
	if reach != nil {
		logger.Warn("ownersock: others can reach the socket's directory", "reach", reach.String())
	}
	// A principal that can modify the directory can unlink the socket and bind
	// its own; one that can only read it cannot connect to the 0600 socket.
	if err = (filesafe.Trust{}).CheckCustody(dir, true); err != nil {
		_ = root.Close()
		return nil, newFileError("socket directory", err)
	}
	name := filepath.Base(path)
	ul, own, err := bindOwn(root, path, name, reach != nil)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	warns := slogx.NewLimited(warnEvery, warnUIDs)
	warns.Now = now
	return &listener{
		ul:       ul,
		uid:      os.Geteuid(),
		peerCred: peerCred,
		log:      logger,
		warns:    warns,
		root:     root,
		name:     name,
		own:      own,
	}, nil
}

// bindOwn binds the socket, sets its mode and notes which file it is, all under the
// socket's lease.
func bindOwn(root *os.Root, path, name string, dirReached bool) (*net.UnixListener, os.FileInfo, error) {
	lease, err := lockSocket(root, name+".lock", dirReached)
	if err != nil {
		return nil, nil, err
	}
	// The lock file holds no data, and closing the descriptor drops the flock
	// whatever Close reports.
	defer lease.Close()
	ul, err := bind(path)
	if err != nil {
		return nil, nil, err
	}
	ul.SetUnlinkOnClose(false) // it would remove whatever has the name then
	// The socket is born with the umask's mode. Accept refuses every uid but the
	// server's, so the mode is a second guard. Through the root, a name swapped
	// since the bind is never followed out of the directory.
	op := "setting the socket's mode"
	var own os.FileInfo
	if err = chmod(root, name, 0o600); err == nil {
		op = "reading the socket path"
		own, err = root.Lstat(name)
	}
	if err != nil {
		_ = ul.Close()
		_ = root.Remove(name) // the lease keeps every other start away from the name
		return nil, nil, newOpError(op, err)
	}
	return ul, own, nil
}

// lockSocket takes the socket's lease within leaseWait, so a holder that never
// lets go fails the start instead of hanging it. In a directory others can
// reach, a lock file they can open is refused: flock(2) needs only a read
// descriptor, so any of them could hold the lease and no start would succeed.
func lockSocket(root *os.Root, name string, dirReached bool) (*filesafe.Lease, error) {
	ctx, cancel := context.WithTimeout(context.Background(), leaseWait)
	defer cancel()
	lease, err := filesafe.AcquireLeaseInRoot(ctx, root, name)
	if err != nil {
		return nil, newFileError("socket lock", err)
	}
	if !dirReached {
		return lease, nil
	}
	reach, err := lease.Reach()
	if err == nil && reach != nil {
		err = errLockReached
	}
	if err != nil {
		_ = lease.Close()
		return nil, newFileError("socket lock", err)
	}
	return lease, nil
}

// checkPath refuses what the kernel would cut short: it reads a path up to a zero
// byte or to its limit, and so another one than the caller named.
func checkPath(path string) error {
	switch {
	case strings.ContainsRune(path, 0):
		return ErrBadPath
	case len(path) <= maxPathLen:
		return nil
	}
	return fmt.Errorf("%w: it has %d bytes, and a unix socket path holds %d", ErrPathTooLong, len(path), maxPathLen)
}

// bind binds first, so nothing is removed while the path is free.
// EADDRINUSE asks what is at the path, and a dead socket's removal is
// followed by one more bind, never a loop. The caller holds the socket's
// lease, so no other start removes or binds between the probe and the second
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
		return nil, ErrServerRunning
	}
	return ul, err
}

func listenUnix(path string) (*net.UnixListener, error) {
	ul, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, newOpError("binding the socket", err)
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
		return newOpError("reading the socket path", err)
	}
	if fi.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%w but a %s, which is not replaced", ErrNotSocket, fileKind(fi.Mode()))
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	conn, err := probeDial(ctx, "unix", path)
	switch {
	case err == nil:
		_ = conn.Close()
		return ErrServerRunning
	case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EPROTOTYPE): // its queue is full, or it serves another kind of socket
		return ErrServerRunning
	case errors.Is(err, syscall.ENOENT):
		return nil
	case !errors.Is(err, syscall.ECONNREFUSED):
		return newOpError("probing the socket", err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return newOpError("removing a dead socket", err)
	}
	return nil
}

// opError is a failed operation on the socket path. Its message renders the
// operation and the operating system's reason; the cause stays matchable
// with errors.Is.
type opError struct {
	err error
	op  string
}

func (e *opError) Error() string {
	if reason := slogx.Reason(e.err); reason != "" {
		return "ownersock: " + e.op + ": " + reason
	}
	return "ownersock: " + e.op + " failed"
}

func (e *opError) Unwrap() error { return e.err }

// newOpError drops the path from a *fs.PathError or *net.OpError cause, so
// the error errors.As reaches renders no path either.
func newOpError(op string, err error) *opError {
	if pe, ok := err.(*fs.PathError); ok { //nolint:errorlint // os returns the *fs.PathError itself, and only that shape names the path
		return &opError{op: op, err: &fs.PathError{Op: pe.Op, Err: pe.Err}}
	}
	return &opError{op: op, err: withoutAddr(err)}
}

// withoutAddr returns a *net.OpError with its addresses dropped, so its
// text names the operation and the cause but not the socket path. It stays
// a *net.OpError with the same Op, because net/http reads one directly to
// tell a peer's reset from a malformed request and to retry a temporary
// Accept; every other error, io.EOF included, is returned as it is.
func withoutAddr(err error) error {
	oe, ok := err.(*net.OpError) //nolint:errorlint // net returns the *net.OpError itself, and only that shape names an address
	if !ok {
		return err
	}
	return &net.OpError{Op: oe.Op, Net: oe.Net, Err: oe.Err}
}

// fileError is a filesafe refusal of the socket directory or its lock file.
// Its message is filesafe's own, which TestListenRefusalsRenderNoPath holds
// path-free, and it unwraps to filesafe's tree with the paths dropped, so
// errors.Is still matches filesafe's sentinels and the errno.
type fileError struct {
	msg  string
	errs []error
}

func newFileError(op string, err error) *fileError {
	return &fileError{msg: "ownersock: " + op + ": " + err.Error(), errs: dropPaths(err)}
}

func (e *fileError) Error() string { return e.msg }

func (e *fileError) Unwrap() []error { return e.errs }

// dropPaths returns err with each path-naming error in its tree replaced by
// a copy without the path, and each error that wraps one by what it wraps.
// A filesafe *NameError renders no path but unwraps to the *fs.PathError
// that names it, so errors.As would reach it.
func dropPaths(err error) []error {
	switch e := err.(type) { //nolint:errorlint // each case is the one node that names the path, rebuilt without it
	case *fs.PathError:
		return []error{&fs.PathError{Op: e.Op, Err: e.Err}}
	case *os.LinkError:
		return []error{&os.LinkError{Op: e.Op, Err: e.Err}}
	}
	if !namesPath(err) {
		return []error{err}
	}
	var errs []error
	switch u := err.(type) { //nolint:errorlint // descends one node at a time, as errors.As does
	case interface{ Unwrap() error }:
		errs = dropPaths(u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			errs = append(errs, dropPaths(e)...)
		}
	}
	return errs
}

// namesPath reports whether err's tree holds one of the two shapes filesafe
// wraps whose own text names a path: an *fs.PathError or an *os.LinkError.
func namesPath(err error) bool {
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return true
	}
	_, ok := errors.AsType[*os.LinkError](err)
	return ok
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
	ul       *net.UnixListener
	peerCred func(*net.UnixConn) (Cred, error)
	log      *slog.Logger
	warns    *slogx.Limited
	root     *os.Root    // the socket's directory
	own      os.FileInfo // the socket Listen bound
	name     string
	uid      int
	closed   sync.Once
}

// Accept returns the next connection whose peer is the server's uid. A
// refused connection is closed before any byte is read or written.
func (l *listener) Accept() (net.Conn, error) {
	for {
		c, err := l.ul.AcceptUnix()
		if err != nil {
			return nil, withoutAddr(err)
		}
		cred, err := l.peerCred(c)
		uid := cred.UID
		if err == nil && uid == l.uid {
			return &conn{unixConn: unixConn{c}, cred: cred}, nil
		}
		if err != nil {
			uid = -1
		}
		// Logged before the close, so the line exists once the peer sees it.
		l.warn(uid, err)
		_ = c.Close()
	}
}

// Close stops the listener and removes the socket file if it is still its own.
func (l *listener) Close() error {
	err := withoutAddr(l.ul.Close())
	l.closed.Do(l.removeOwn)
	return err
}

// removeOwn removes the socket under its lease, so that no start puts another one there
// between the look and the removal. When a start holds the lease, the socket is left to
// it, or to the next start where that one still saw this server alive. The time tells a
// new socket that got the inode number of this one.
func (l *listener) removeOwn() {
	defer l.root.Close()
	lease, err := filesafe.TryLeaseInRoot(l.root, l.name+".lock")
	if err != nil {
		return
	}
	defer lease.Close()
	if fi, err := l.root.Lstat(l.name); err == nil && os.SameFile(fi, l.own) && fi.ModTime().Equal(l.own.ModTime()) {
		_ = l.root.Remove(l.name)
	}
}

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
		case errors.Is(cause, errOverflowUnknown):
			reason = "/proc/sys/kernel/overflowuid cannot be read, so no peer's uid can be told from an unmapped one"
		case reason == "":
			reason = "the peer's uid could not be read"
		}
		args = append(args, "reason", reason)
	}
	l.warns.Log(context.Background(), l.log, slog.LevelWarn, strconv.Itoa(uid),
		"ownersock: refused a connection from another user", args...)
}

// unixConn is a *net.UnixConn as a net.Conn and the closeWriter net/http
// asserts, and no more: a *net.UnixConn method it promoted would return an
// error naming the path. Every method that returns an error drops its
// addresses. [Dial] returns one.
type unixConn struct{ c *net.UnixConn }

func (c unixConn) Read(p []byte) (int, error) {
	n, err := c.c.Read(p)
	return n, withoutAddr(err)
}

func (c unixConn) Write(p []byte) (int, error) {
	n, err := c.c.Write(p)
	return n, withoutAddr(err)
}

func (c unixConn) Close() error                       { return withoutAddr(c.c.Close()) }
func (c unixConn) CloseWrite() error                  { return withoutAddr(c.c.CloseWrite()) }
func (c unixConn) SetDeadline(t time.Time) error      { return withoutAddr(c.c.SetDeadline(t)) }
func (c unixConn) SetReadDeadline(t time.Time) error  { return withoutAddr(c.c.SetReadDeadline(t)) }
func (c unixConn) SetWriteDeadline(t time.Time) error { return withoutAddr(c.c.SetWriteDeadline(t)) }
func (c unixConn) LocalAddr() net.Addr                { return c.c.LocalAddr() }
func (c unixConn) RemoteAddr() net.Addr               { return c.c.RemoteAddr() }

// conn is a connection Accept peer-checked, which ConnContext recognises; a
// connection [Dial] returns is not one.
type conn struct {
	unixConn
	cred Cred
}

type peerKey struct{}

// ConnContext is an http.Server ConnContext: it marks a connection this
// package's listener accepted and peer-checked, so [Peer] and [PeerCred] report
// it on each request. Any other connection leaves ctx unmarked.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	if pc, ok := c.(*conn); ok {
		return context.WithValue(ctx, peerKey{}, pc.cred)
	}
	return ctx
}

// Peer returns the peer's uid and true when ctx carries [ConnContext]'s
// mark, and -1 and false otherwise.
func Peer(ctx context.Context) (uid int, ok bool) {
	cred, ok := PeerCred(ctx)
	if !ok {
		return -1, false
	}
	return cred.UID, true
}

// Cred is what the kernel says of the program at the other end: its numbers of
// process, user and group, as they were when it connected.
type Cred struct{ PID, UID, GID int }

// PeerCred returns the peer's numbers and true when ctx carries [ConnContext]'s
// mark. Use them to say in a log or on a page which program called, and give no
// rights by PID: the kernel gives a number again once its program has ended, and a
// program outside this container's processes has the number 0. GID is the effective
// group, and one that is unknown here reads as the kernel's overflow number.
func PeerCred(ctx context.Context) (Cred, bool) {
	cred, ok := ctx.Value(peerKey{}).(Cred)
	return cred, ok
}
