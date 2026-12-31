# Upgrading

This page lists, newest first, each change of ownersock that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff ownersock/<old tag>..ownersock/<new tag> -- ownersock/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you.

## The message of a log line is a name

Each message was a sentence, or began with one. It is a name now, and what the sentence said beyond the name stands in the field `detail`. If a test, an alert or a log query of yours looks for an old message, look for the name. A test that wants an old message to be absent passes without proving anything, so change it too.

| Old message | Name |
| --- | --- |
| `ownersock: others can reach the socket's directory` | `ownersock.folder.reachable` |
| `ownersock: others can change the socket's directory, so they can take the socket away; no command goes to a server of theirs` | `ownersock.folder.writable` |
| `ownersock: refused a connection from another user` | `ownersock.peer.refused` |

## Listen warns of a socket directory others can change

`Listen` refused a socket directory that others can write, or that lies in a folder others can write, and a lock file that others can open. It serves there now and logs one warning, `ownersock: others can change the socket's directory`. Make this edit:

1. A test that makes `Listen` fail on purpose with such a directory uses a path that is a file, or one that is too long.

## A peer is refused while the overflow uid cannot be read

`ownersock` took 65534 for the kernel's overflow uid when it could not read `/proc/sys/kernel/overflowuid`. It now refuses every peer until it can, on both sides, and the server's log names the file.

1. If your app runs where `/proc/sys` is hidden or masked, make that one file readable for it. A normal container has it.

## ownersock builds for Linux only

ownersock supports Linux only: its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build needs no change.

## Listen fails off Linux, and no longer waits for ever

1. Off Linux, `Listen` fails before it touches the path, with an error that matches `errors.ErrUnsupported`. On macOS and the BSDs it used to bind a socket whose `Accept` refused every connection. An app that goes on without its admin socket when `Listen` fails now starts that way there, and one that stops on the error no longer starts off Linux.
2. A start that waits 10 seconds for the socket's lease, because another process holds it, fails with an error that matches `filesafe.ErrLeaseHeld`. It used to wait until the holder let go.
3. The warning about a directory others can read, `ownersock: others can reach the socket's directory`, goes to `Config.Logger` instead of `slog.Default()`, and names no path.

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
