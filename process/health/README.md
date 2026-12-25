# health

"Does the app work?", for Docker's `HEALTHCHECK` and for whatever watches or restarts a container.

```go
scans := health.NewPulse(3 * time.Hour) // scans.Beat() after each finished scan
handler := health.Handler(
	health.Check{Name: "starting", OK: ready.Load},
	health.Check{Name: "no scan has finished for three hours", OK: scans.OK},
)
mux.Handle("GET "+health.Path, handler)
```

It answers 200, or 503 with the names of what is wrong. The same program asks itself in the container:

```go
if len(os.Args) > 1 && os.Args[1] == "health" {
	os.Exit(health.Command(ctx, os.Stderr, listenAddress)) // ":9090", or the path of a socket
}
```

```dockerfile
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s CMD ["/app", "health"]
```

- `Command` asks at `health.Path`, which is `/healthz`: mount the handler there.
- **Only what a restart repairs** belongs in a check. A service that is away, a refused key or a full disk are problems to show in the app; restarting for them makes it worse.
- **An app without a port** serves the same handler with `command.Serve` on a socket only its own user can open, and `Command` takes the socket's path. An app that hangs does not answer, which a file somewhere could not tell.
- `Pulse` is for a loop that could hang. A background job of `process/job` rarely needs one: `Limit` ends its context, and its state is in `jobs.list`.
