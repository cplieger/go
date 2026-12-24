# Upgrading

This page lists, newest first, each change of ownersock that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff ownersock/<old tag>..ownersock/<new tag> -- ownersock/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you.

## Listen uses the small filesafe

`Listen` makes its directory with `filesafe.Private` and its lock with `Dir.Lock`. Make these edits:

1. Replace a match on `filesafe.ErrLeaseHeld` with `filesafe.ErrLocked`, `ErrSymlinkTarget` with `ErrLink`, `ErrNotDirectory` with `ErrNotFolder` and `ErrNotOwned` with `ErrNotOurs`. `filesafe.ErrNoCustody` and `*filesafe.CustodyError` are gone: a directory every user can write to is `filesafe.ErrOpenToWrite`.
2. A directory a group can write to is served, and so is one below a directory others can write to. Missing directories above the socket's own are made too. Neither lets another user connect.
3. A directory others can read logs no warning any more.
4. Errors of `Listen`, of connections and below an `*Error` may name the socket path.

## ownersock builds for Linux only

ownersock supports Linux only: its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build needs no change.

## Listen refuses a socket directory others can modify, and fails off Linux

`Listen` now judges the socket's directory by who can modify it, with `filesafe.Trust{}.CheckCustody`, and no longer by who can read it. Off Linux it fails at start. Make these edits:

1. Give the socket a directory that the server's user owns, that is not a symlink, and that only root and that user can modify, by mode and by access-control list, inside directories others cannot modify. A sticky directory such as `/tmp` may let others create entries when root or the server's user owns it, its access-control list lets no one else take it, and no link on the way is another user's. `Listen` refuses a directory of mode 0707 or 0770, one whose access-control list lets another user or a group write it, and one inside a directory that is not sticky and that others can write. Such a user could unlink the socket and bind their own, or hold the lock file's lease so the app never starts. A missing directory is not created under a path others can modify. The refusal matches `filesafe.ErrNoCustody` with `errors.Is`, and `errors.As` gives a `*filesafe.CustodyError` whose `Kind` is `filesafe.CustodyWriter` for a writer. Replace a match on `filesafe.ErrModeTooOpen` for the socket directory with one on `filesafe.ErrNoCustody`.
2. A directory others can only read and search, such as one of mode 0750 or 0755, is served. `Listen` logs one warning for it, `filesafe: private directory is not shown owner-only`, on `Config.Logger` instead of `slog.Default()`, and the warning names no path. Update a test that expects such a directory refused: one that makes `Listen` fail on purpose, for example to show that the app starts without its admin socket, uses a directory others can write, such as one of mode 0770. In such a directory a lock file that grants others access, such as a `<socket path>.lock` of mode 0644, is refused with `filesafe.ErrNoCustody` once `Listen` takes its lease, or fails with `filesafe.ErrLeaseHeld` while another process holds it: narrow it in place (`chmod 0600` and drop its access-control entries), or remove it while no start of the app runs, and `Listen` creates it again at 0600.
3. Off Linux, `Listen` fails before it touches the path, with an error that matches `errors.ErrUnsupported`. On macOS and the BSDs it used to bind a socket whose `Accept` refused every connection. An app that goes on without its admin socket when `Listen` fails now starts that way there, and one that stops on the error no longer starts off Linux. Match `errors.ErrUnsupported` to word it as an unsupported platform rather than a path refusal.
4. A start that waits 10 seconds for the socket's lease, because another process holds it, fails with an error that matches `filesafe.ErrLeaseHeld`. It used to wait until the holder let go.

## The client checks the server's user

`Client` now reads the server's uid with `SO_PEERCRED` on every connection, before it writes a byte. It refuses a server that runs as another user than the caller, or whose uid it cannot read, with `admin_peer_refused` and a hint of its own. The code is unchanged, so a switch over `Code` needs no edit. Make this edit:

1. Update a test or a monitor that matches the hint of a command run as another user than the server's, or of a call off Linux that reaches a listening socket. The client's own check now answers it with the new hint, before the server's refusal can.
2. Run the app as a uid other than the kernel's overflow uid, 65534 unless `/proc/sys/kernel/overflowuid` says otherwise. That number also stands for every uid with no mapping in the user namespace, so a peer whose uid reads as it is refused on both sides, and an app running as it can no longer use its admin socket.

## Error no longer exports Path or Err

`Error` no longer exports `Path` or `Err`, so `encoding/json`, `fmt`'s verbs and `slog`'s handlers show no socket path in an `*Error`. Make these edits:

1. Delete every read of `Error.Path`. Use the path you passed to `Client`.
2. Replace a read of `Error.Err` with `errors.Is` or `errors.As` on the error, which still reach the cause through `Unwrap`.
3. Replace an `&ownersock.Error{...}` literal that sets `Err` or `Path` with a real `Client` failure, since the cause field is unexported. A literal that sets only `Code` and `Hint` still compiles.

## Listener and connection errors drop the socket path

These changes ship first in `ownersock/v1.1.0-dev.7`, the next dev tag above `ownersock/v1.1.0-dev.6`. None of them names the socket path any more. Match each cause with `errors.Is`, and update a test or a log query that matches the old text.

1. A failed bind, socket mode change, read of the socket path or removal of a dead socket reads `ownersock: <operation>: <operating system reason>`. For example, `ownersock: binding the socket: permission denied` replaces `ownersock: listen unix <path>: bind: permission denied`.
2. An error from the listener's `Accept` or `Close`, or from a method of an accepted or dialled connection, that was a `*net.OpError` is still one, with the same `Op` and cause. It carries no address that names the path. For example, an `Accept` on a closed listener reads `accept unix: use of closed network connection`.
3. An accepted connection keeps `net.Conn`'s methods and `CloseWrite`, and no longer has the other methods of `*net.UnixConn`, such as `CloseRead`, `File` and `ReadMsgUnix`. Code that reached one through an interface assertion stops finding it.

## Client failures carry a code and name no path

These changes ship first in `ownersock/v1.1.0-dev.2`, the next dev tag above `ownersock/v1.1.0-dev.1`.

1. A `Client` dial can fail for a reason other than a denied, missing or refused socket. It now returns an `*Error` with the new code `CodeDialFailed` (`admin_dial_failed`) and a hint. It used to return a wrapped error with no code. Give a switch over `Code` a fourth arm.
2. No `*Error` message or hint names the socket path. The message is `ownersock: <code>: <hint>`, followed by the operating system's reason when the cause holds one, and no longer renders the cause's own text. Match the cause with `errors.Is`, and update a test or a monitor that matches the old text.
3. `Listen`'s refusals no longer name the path. Each of these reads as fixed text:
   - A path that is not absolute and clean.
   - A live server at the path.
   - A file at the path that is not a socket.
   - A failed probe of a left-over socket.

   A probe failure adds the operating system's reason when it has one. An over-long path, from `Listen` or from `Client`, names the path's length and the 107-byte limit. Update a test that matches the old text.
4. The refusal warning `ownersock: refused a connection from another user` no longer carries `path` or `err`. When the peer's uid could not be read it carries `reason`, the operating system's reason or `the peer's uid could not be read`. Update a log query on those attributes.
