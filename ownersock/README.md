# ownersock

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/ownersock.svg)](https://pkg.go.dev/github.com/cplieger/go/ownersock) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=ownersock%2Fgo.mod)](https://github.com/cplieger/go/blob/main/ownersock/go.mod)

ownersock gives your Go app an admin socket that only processes running as the app's own user can reach. It serves HTTP over a unix socket, checked by the kernel's peer credentials on every connection.

It replaces the unix-socket listener, stale-socket cleanup and permission checks you would otherwise write for a local admin command such as `docker exec app app reset-password`. It runs on Linux, containers included, and supports Linux only. It uses the standard library plus this repository's `filesafe` and `slogx`, and is licensed under Apache-2.0.

## Why use it

ownersock is built for Go servers that take admin commands from a command-line tool on the same host or in the same container.

- Every accepted connection's peer uid, read with `SO_PEERCRED`, must equal the server's effective uid. A connection from another user is closed inside `Accept` before any byte is read or written, so no request from it reaches your HTTP handlers.
- A second start beside a live server at the same path is refused, and a socket left behind by a crashed process is replaced. A file at the path that is not a socket is refused and left alone. Starts racing on one path take turns through a lease on the lock file `<socket path>.lock`, so one of them wins; a start that waits 10 seconds for it fails with `filesafe.ErrLeaseHeld`. `Listen` creates that file at mode 0600 beside the socket and never removes it. A server that ends removes the socket only while it is still its own, so it never takes away the one of the server that followed it.
- `Client` checks the server on every connection before it writes a byte. The uid that `SO_PEERCRED` recorded when the server called `listen` must equal the caller's effective uid. A socket another user bound at the path, in a directory that user can write, gets no request, and a call that reaches it fails with `admin_peer_refused`.
- Both sides refuse a peer whose uid reads as the kernel's overflow uid (65534 by default), which also stands for every uid with no mapping in the user namespace. So the app must not run as that uid. While `/proc/sys/kernel/overflowuid` cannot be read, both sides refuse every peer, and the app's log names that file.
- `Listen` creates a missing directory for the socket at mode 0700 and never changes the mode of one that is there. It serves in a directory that others can change or read, such as one on a share, and says so in one warning on `Config.Logger` that names no path. Whoever can change the directory can take the socket away or keep a start waiting for the lock file, and then your commands stop working. They cannot read what a command sends or answer in the server's place, since both sides check the user of the other before the first byte. What they can do is lead a command to the socket of another app that runs as the same user. A folder that belongs to another user is refused, and so is one that is a link.
- Linux's `sun_path` holds a path of at most 107 bytes, since its 108 bytes end in a NUL. A longer path is refused before the directory is touched, instead of failing at bind with a bare `invalid argument`. The error names the path's length and the limit.
- `Client` reports a refused connection, a missing server, a permission error and any other failed dial as four stable codes. Each comes with a hint your command-line tool can print as it is.
- `Peer` marks a request that arrived on a peer-checked connection. No header or cookie can set the mark, so a handler can tell a socket request from a TCP one.

Consider a plain [`net.Listen("unix", path)`](https://pkg.go.dev/net#Listen) in a directory only your user can open if the directory's permissions are the only boundary you need.

## Install

```sh
go get github.com/cplieger/go/ownersock@latest
```

## Usage

The server binds the socket and serves an HTTP handler on it, here through this repository's `httpserver`. That module sets the timeouts and recovers a handler's panic as a response:

```go
ln, err := ownersock.Listen(ownersock.Config{Path: "/run/myapp-admin/admin.sock", Logger: logger})
if err != nil {
    logger.Error("the app's own commands do not work until its next start", "error", err)
    return nil // the app goes on without them
}
srv := httpserver.New(httpserver.Chain(adminMux, httpserver.Recoverer()))
srv.ConnContext = ownersock.ConnContext
return httpserver.Run(ctx, srv, ln)
```

Give the socket a directory of its own, such as `/data/admin/admin.sock` or `/run/myapp-admin/admin.sock`. Never give it the app's data directory or a shared folder such as `/tmp` itself. `Listen` creates a missing directory at mode 0700. Its parent must already exist and be writable by the server's user.

Only root can create a directory in `/run`. So a server that runs as any other user does one of two things:

- It keeps its socket under a directory it owns, such as `/data/admin/admin.sock`.
- Its image creates the socket's directory at build time, owned by the server's user at mode 0700.

`Listen` never runs chmod on an existing directory.

A handler checks the mark before it acts:

```go
if _, ok := ownersock.Peer(r.Context()); !ok {
    http.Error(w, "admin socket only", http.StatusForbidden)
    return
}
```

The command-line tool calls the server through `Client` and prints the hint on failure. The host part of the URL is ignored:

```go
resp, err := ownersock.Client("/run/myapp-admin/admin.sock").Get("http://admin/status")
var oerr *ownersock.Error
if errors.As(err, &oerr) {
    fmt.Fprintln(os.Stderr, oerr.Code+": "+oerr.Hint)
    os.Exit(1)
}
```

A client that speaks its own protocol over the socket dials it with `Dial`, naming the uid the server runs as. It gets the connection only once the server is shown to run as that uid. So it sends its token to no socket that another user bound at the path:

```go
conn, err := ownersock.Dial(ctx, "/run/myapp/control.sock", serverUID)
if err != nil {
    return err
}
defer conn.Close()
```

`Client` reports a connection the server closes before any answer as `admin_peer_refused`, so serve handlers that always answer, a panic included. It reports a server that runs as another user than the command, or whose user it cannot read, with the same code and a hint that says so.

Closing the listener removes the socket file and leaves the lock file in place. When another server starts at that very moment, the socket file can stay, and the next start replaces it.

## API

- `Listen` binds the socket described by a `Config`: the socket path and the `*slog.Logger` that receives the refusal warnings and the directory's reach warning (`slog.Default()` when nil).
- `ErrServerRunning`, `ErrBadPath`, `ErrPathTooLong` and `ErrNotSocket` are the refusals of a path, for `errors.Is`. A folder or a lock file that is refused matches filesafe's errors, and a fault of the disk its own.
- `ConnContext` is the `http.Server.ConnContext` that marks a peer-checked connection, and `Peer` reads the mark and the peer's uid. `PeerCred` returns a `Cred` with the numbers of process, user and group, so a log can say which program called. Give no rights by the number of a process: the kernel gives it again once the program has ended.
- `Client` returns an `*http.Client` that dials the socket. Its errors match `*Error`, but for a path that no socket can have, which is `ErrPathTooLong` or `ErrBadPath`. The `Code` is `CodePeerRefused` (`admin_peer_refused`, when the caller's uid is not the server's, whichever side found it), `CodeUnavailable` (`admin_unavailable`), `CodeDenied` (`admin_denied`) or `CodeDialFailed` (`admin_dial_failed`), and the `Hint` says what to do. The four codes are stable strings, so a command-line tool may map them to its own sentences instead of printing the hint.
- `Dial` returns a `net.Conn` to the socket once its server runs as the uid the caller names. Pass `os.Geteuid()` for a server of the caller's own user. Its errors match `*Error` with the same four codes, and its hints state the failure without advice for a command-line user.
- No error message or hint names the socket path, and `Error` holds no exported path or cause: the caller passed the path to `Client`, `Dial` or `Config.Path`.
- A `*net.OpError` from the listener or a connection keeps its type, `Op` and cause for `net/http`, and drops every address. So does the dial's below an `Error`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/ownersock).

## Log lines

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `ownersock.folder.writable` | Warn | Others can change the socket's folder | `path`, `error`, `detail` |
| `ownersock.folder.reachable` | Warn | Others can read the socket's folder | `path`, `reach` |
| `ownersock.peer.refused` | Warn | Somebody else than the app's user called, once a minute for each user | `uid`, `server_uid`, `reason` where the user could not be read, `suppressed` |

## Documentation

- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
