# Trigger broker

This page covers the `trigger` package, for a daemon that runs every job itself. It is for developers whose triggers must each get their own run and their own result.

## How it works

`Exclusive` coordinates runs across processes. The `trigger` package is the alternative for a daemon that owns every run. One daemon owns every job execution, and triggers only submit requests. Triggers include the built-in ticker and each subcommand started with `docker exec`.

- One bounded FIFO `trigger.Queue` feeds one executor goroutine, and that single goroutine is what keeps runs from overlapping.
- A `trigger.Server` accepts requests on a unix socket inside the container and streams `queued`, `started` and `done` events back. Your daemon binds the socket with [ownersock](https://github.com/cplieger/go/tree/main/ownersock), so only processes running as its own user can trigger a run.
- `trigger.Submit` is the synchronous client a trigger subcommand wraps.

There is no coalescing. Every accepted request gets its own run, its own arguments and its own result, in arrival order.

The request payload is a type parameter. A daemon whose runs take arguments declares a struct, such as repository names plus a forwarded environment. A daemon without arguments uses `struct{}`, which is sent as `{}` on the wire.

```go
// Daemon side: one queue, one executor goroutine, one socket server.
// trigger.Execute owns the Start/Finish lifecycle, so every job gets exactly
// one result by construction: the callback just returns the outcome.
queue := trigger.NewQueue[payload](16)
executed := make(chan struct{})
go func() {
	defer close(executed)
	trigger.Execute(ctx, queue, func(ctx context.Context, trig string, p payload) trigger.Result {
		ok, elapsed := runPass(ctx, p) // the app's real work
		return trigger.Result{OK: ok, Duration: elapsed}
	})
}()
// ownersock creates /run/myapp at 0700 when this user can write /run, and admits
// only this process's own user.
ln, err := ownersock.Listen(ownersock.Config{Path: "/run/myapp/trigger.sock"})
srv := &trigger.Server[payload]{Queue: queue}
served := make(chan error, 1)
go func() { served <- srv.Serve(ctx, ln) }() // blocks until ctx ends, then closes ln and waits for the handlers
// shutdown: when ctx ends, queue.Close(); <-executed; then err := <-served (nil after ctx ended)

// Trigger subcommand: submit one run, wait for its own result.
// Pass signal.NotifyContext so Ctrl-C unwinds the wait instead of killing
// the process with the connection half-open.
ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
defer stop()
final, err := trigger.Submit(ctx, "/run/myapp/trigger.sock", payload{Repos: repos}, nil)
// map final.OK / errors.Is(err, trigger.ErrUnreachable) to the exit code
```

## Guarantees

- The queue rejects a request at once when it is full or closing, with `ErrFull` or `ErrClosed`. The last event the client gets then has a `Refusal`, `queue_full` or `shutting_down`, and says the same in words as its `Reason`. A request that cannot be read gets `undecodable_request`. Compare the `Refusal`, never the words. It is empty for a run that was accepted. A daemon from before this field leaves it empty for a refusal too. A request far over the limit can end in `ErrSend` instead, because the daemon stops reading it.
- An accepted job gets exactly one result. `Execute` finishes jobs received after shutdown with `CancelledReason` instead of dropping them. It also delivers a panicking run's failure result, `PanickedReason`, before it panics with a `*PanicError`, so a waiting client is never stranded. The `*PanicError` message is fixed, so crash output renders no part of a payload. A caller that recovers reads the run's own panic value with `PanicError.Value()`.
- `Execute` is optional. A daemon whose executor policy differs writes its own loop of about 7 lines. Examples are running jobs outside the shutdown context, halting admission on an app state, or using its own cancellation wording.
- The server never logs payload contents, because a forwarded environment can carry secrets. The `OnAccepted` and `OnRejected` hooks let your app log acceptance and rejection in its own words.
- What a job does, how its result maps to health and the wording of lifecycle log lines stay in your app.

## Log lines

The lines go to `Server.Logger`, and the client's one line to `slog.Default()`.

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `trigger.run.queued` | INFO | A request was accepted, and `OnAccepted` is not set | none |
| `trigger.request.rejected` | WARN | A request could not be read, or was refused and `OnRejected` is not set | `reason` |
| `trigger.socket.accept_failed` | WARN | The socket could not take a connection | `reason` |
| `trigger.connection.unused` | DEBUG | A connection ended without a request, as a check for a running daemon does | none |
| `trigger.event.write_failed` | DEBUG | An event could not be written to the client, most often because it had left | `event`, `reason` |
| `trigger.event.unknown` | DEBUG | The client got an event it does not know, from a newer daemon | none |

## The socket

Bind the socket with [ownersock](https://github.com/cplieger/go/tree/main/ownersock) and pass the listener to `Server.Serve`. `Serve` trusts every connection the listener accepts, so the listener decides who may trigger a run. `ownersock.Listen` checks each connection's peer credentials and closes one from any other user before reading it. It also refuses a second start beside a live daemon and replaces a socket a killed daemon left behind.

Give the socket a private directory of its own, such as `/run/myapp` for `/run/myapp/trigger.sock`. A daemon that does not run as root needs a parent directory it can write, or its image creates the socket directory at build time, owned by the daemon's user at mode 0700. ownersock refuses a path that breaks these rules:

- The path is absolute and clean, and at most 107 bytes, the length a Linux unix socket path holds.
- Its directory is owned by the server's user, and no one but root and that user can modify it or a directory above it ([ownersock's directory rule](https://github.com/cplieger/go/tree/main/ownersock#why-use-it)). `ownersock.Listen` creates a missing directory at mode 0700 and never changes an existing one's mode. It refuses a directory others can modify, one owned by another user and a symlink. A directory others can only read is served, with a warning on the server's logger.
- The directory is never `/tmp` itself, which every user can open.
- Starts racing on one path take turns through the lock file `<socket path>.lock` beside the socket. `Listen` creates it at mode 0600 and never removes it. One that is a symlink, is not a regular file or is owned by another user refuses start, and so does one others can open in a directory others can reach. A start that waits 10 seconds for the lock fails.

ownersock runs on Linux. A trigger subcommand must run as the daemon's user: `docker exec` runs as the container's user (the image's `USER`, or the `--user` the container was started with) unless you pass `--user`.

A request is one line holding one JSON value in valid UTF-8, at most 8 MiB with its newline. A client ends it with a newline, or closes its write side after the value, and has 30 seconds after connecting to send it. A line with anything but white space after the value, with invalid UTF-8 or over 8 MiB is refused as undecodable. The server ignores anything after the newline. A connection that closes without sending any bytes gets no event and is logged at DEBUG.

## Client errors

The daemon sends its first event, queued or refused, before the run waits in line, and `Submit` waits at most 10 seconds for it. After that it blocks for the whole queue wait plus the run, with no limit of its own. Cancel its context to stop waiting. A non-nil error is the context's own error, or an `*Error` that wraps one of these values. Its message names the operation and the operating system's reason, or ownersock's hint for a refused server, never the socket path. `errors.As` reaches the dial's `*ownersock.Error` and, for a failed connect, the `*net.OpError` below it, which names no address:

- `ErrUnreachable` means no daemon accepted within 5 seconds, or the server could not be shown to run as the client's user, and nothing was sent. The container may be down, the exec user cannot open the socket's private directory, or another user bound the socket.
- `ErrSend` means the request could not be written.
- `ErrConnectionLost` means the event stream ended before the final `done` event, because the daemon died or was stopped mid-run, or the daemon sent no event within 10 seconds. The request was sent, so the run may still happen.

A client running as a user other than the daemon's, root included, is refused: run `docker exec` (or the client) as the daemon's user. `Submit` dials with `ownersock.Dial` and the client's effective uid, so it sends the payload only to a server running as that uid. When root reaches the socket, since it can open the private directory, its `Submit` reports `ErrUnreachable` with ownersock's `admin_peer_refused`, having sent nothing.
