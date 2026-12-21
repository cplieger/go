// Package ownersock is the listener and client of an admin socket: HTTP over
// a unix socket that only processes of the server's own user can reach.
//
// [Listen] binds the socket in a directory checked with
// filesafe.EnsurePrivateDir and filesafe.Trust{}.CheckCustody, and sets its
// mode to 0600 right after the bind. A missing directory is created at 0700 and
// an existing one is never chmodded. One that is a symlink, that another user
// owns, or that anyone but root and the server's user can modify, itself or
// through a directory on the way to it that is not sticky, is refused; one
// others can only read is served with a warning on Config.Logger. Give the
// socket a directory of its own (/data/admin/admin.sock,
// /run/myapp-admin/admin.sock), never the app's data directory or a shared one
// such as /tmp. A missing directory's parent must be writable by the server's
// user; only root can write /run, so a server running as another user has its
// image create that directory. A live socket at the path refuses start, a
// socket nothing answers is replaced, and any other file at the path is refused
// and left alone. Starts on one path take turns through a filesafe lease on the
// lock file <path>.lock, which Listen creates at 0600 beside the socket and
// never removes. A path longer than 107 bytes, the most Linux's 108-byte
// sun_path holds before its NUL (unix(7)), is refused before the directory is
// touched.
//
// Every connection the listener accepts is peer-checked: the peer's uid, read
// with SO_PEERCRED, must equal the server's effective uid. A refused connection
// is closed inside Accept before any byte is read or written, and Accept goes
// on to the next one, so no request from another user reaches an HTTP handler.
// The listener logs one WARN per refused uid a minute through slogx.Limited:
// the next line for that uid carries suppressed=<n>, and past 16 uids in a
// minute the others share one line, the next of which carries suppressed=<n>
// overflow=true. Off Linux, Listen fails before it touches the path, with an
// error that matches errors.ErrUnsupported.
//
// Set [ConnContext] as the http.Server's ConnContext, and [Peer] reports
// whether a request arrived on a connection this package's listener accepted
// and peer-checked. No header or cookie can set that mark.
//
// [Client] returns an *http.Client that dials the socket and peer-checks every
// connection before it writes a byte: on Linux the uid SO_PEERCRED recorded at
// the server's listen(2) must equal the caller's effective uid, and on every
// other OS every dialled connection is refused. So a socket another user bound
// at the path, in a directory that user can write, never receives a request.
// Both sides refuse a peer whose uid reads as the kernel's overflow uid (65534
// by default), which also stands for a uid with no mapping in the user
// namespace. Its dial and refusal errors are [*Error] values carrying one of
// [CodePeerRefused], [CodeUnavailable], [CodeDenied] or [CodeDialFailed] and a
// hint a command-line tool can print. The codes are stable strings a
// command-line tool may map to its own sentences. No message or hint names the
// socket path, which the caller passed.
package ownersock
