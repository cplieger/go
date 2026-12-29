# sse

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/sse/v3.svg)](https://pkg.go.dev/github.com/cplieger/go/sse/v3) [![npm](https://img.shields.io/npm/v/@cplieger/sse)](https://www.npmjs.com/package/@cplieger/sse) [![JSR](https://jsr.io/badges/@cplieger/sse)](https://jsr.io/@cplieger/sse)

This README may describe changes that are not released yet. For the newest stable release, follow the [README on the `main` branch](https://github.com/cplieger/go/blob/main/sse/README.md).

sse keeps browser tabs in step with your Go server's Server-Sent Events through sleep, reconnects and restarts, with a Go hub and a matching TypeScript browser client.

A native `EventSource` cannot tell a silent stream from a dead one, so a tab that slept can silently stop updating. The sse hub and client replace the cursors, heartbeats and resync code you would write around that. At run time the Go module depends directly on [errcode](https://github.com/cplieger/go/tree/main/core/errcode), [httpserver](https://github.com/cplieger/go/tree/main/httpserver), [jsonx](https://github.com/cplieger/go/tree/main/core/jsonx) and [textsafe](https://github.com/cplieger/go/tree/main/core/textsafe) from the same repository. errcode holds the error-code grammar and jsonx the largest integer a JSON reader keeps exactly; jsonx has no runtime dependencies, and errcode depends only on jsonx. httpserver brings more of that repository ([filesafe](https://github.com/cplieger/go/tree/main/core/filesafe), [health](https://github.com/cplieger/go/tree/main/health), [slogx](https://github.com/cplieger/go/tree/main/core/slogx), [ssrf](https://github.com/cplieger/go/tree/main/ssrf) and [urlform](https://github.com/cplieger/go/tree/main/core/urlform)), plus [golang.org/x/net](https://pkg.go.dev/golang.org/x/net) for HTML parsing; Its tests also use [rapid](https://pkg.go.dev/pgregory.net/rapid). go.mod lists every module the build reads. The TypeScript package has no runtime dependencies. Both are Apache-2.0.

## Why use it

sse is built for a Go backend that streams live state to browser tabs, where a missed event must never go unnoticed.

- Every published frame carries an `<epoch>:<offset>` cursor. A reconnecting client gets every frame it missed, in order, or none and is told to reconcile.
- `DigestHandler` tells a returning client which items changed or were removed, so it refetches only those, or everything after a server restart or a resolver failure.
- The browser client checks liveness on received bytes and closes a hidden tab's stream until it returns.
- One `SharedWorker` can carry one stream for all of a browser profile's tabs.
- `New` returns an error for unsafe settings, such as a replay buffer with no age limit.

Consider [Centrifugo](https://github.com/centrifugal/centrifugo) if you want a separate real-time server that any backend publishes to. It speaks WebSocket, SSE and gRPC, recovers channel history on reconnect, and scales across nodes with Redis, PostgreSQL or Nats.

## Install

```sh
go get github.com/cplieger/go/sse/v3@latest
npx jsr add @cplieger/sse  # or: npm i @cplieger/sse
```

The Go module and the npm package share one version number. npm gets a version only when the browser client changed, so take the newest npm version that is not above your Go version. JSR has the stable versions only.

| Version | [Feed format](docs/feed.md) (`FEED_VERSION`) | [Wire](docs/wire.md) (`Wire`) |
| --- | --- | --- |
| from v3.0.0-dev.46 | 2 | 1 |
| v3.0.0-dev.1 to v3.0.0-dev.45 | 1 | 1 |

Both sides of the feed need the same format, and `createFeed` refuses another one.

## Usage

```go
package main

import (
	"log"
	"net/http"
	"time"

	"github.com/cplieger/go/sse/v3"
)

func main() {
	hub := sse.MustNew(
		sse.WithReplay(1024),
		sse.WithReplayTTL(10*time.Minute),
		sse.WithReplyMaxEvents(256),
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		hub.Serve(w, r, sse.All())
	})

	ticker := time.NewTicker(time.Second)
	go func() {
		for t := range ticker.C {
			data := []byte(`{"at":"` + t.Format(time.RFC3339) + `"}`)
			if err := hub.Publish(sse.Event{Name: "tick", Data: data}); err != nil {
				log.Print(err)
			}
		}
	}()

	err := http.ListenAndServe(":8080", mux)
	ticker.Stop()
	log.Fatal(err)
}
```

This hub keeps the last 1024 frames for up to 10 minutes and sends at most 256 of them to one reconnecting client. `sse.All()` is the connection's grant, the topics its principal may read: here every one. `MustNew` panics on a refused setting. `New` takes the same options and returns an error that wraps `ErrConfig` instead. The browser side of the same endpoint is the `createStream` example in [web/README.md](web/README.md).

Three compiled examples in `example_test.go` cover the next steps, and `go test` keeps them true:

- `ExampleHub_Serve` writes initial state from a `WithOnConnect` hook, resumes a client from its cursor and shuts the hub down.
- `ExampleHub_DigestHandler` mounts `DigestHandler` behind `httpserver.RouteTimeout`, which bounds your resolver.
- `ExampleNew` shows a refused setting.

`Publish` refuses a frame over 1 MiB, sized with the widest legal id, with `ErrFrameTooLarge`, invalid UTF-8 with `ErrInvalidUTF8` and a reserved or line-breaking event name with `ErrEventName`, before any state changes. After `Shutdown` it drops a valid frame and returns nil. For a large payload, publish a small frame that tells the client to fetch it. With httpserver, call `Shutdown(ctx)` from the `WithPreDrain` hook of `httpserver.Run`, so streams end before the HTTP server drains.

## API

- `New`, `MustNew` and fourteen `With*` options build a hub. `ErrConfig` wraps every refusal. `WithErrors` sets the responder that writes every error the hub answers, and `CodeSpecs` lists those codes with their status and remediation, for your error catalog.
- `Serve`, which takes the connection's grant, with `WithRequestScope`, `WithOnConnect` and `WithClientTag`, streams one request. `Writer.Event` writes initial state from the hook. `Scope`, `All`, `Topics`, `ValidTopic`, `MaxScopeTopics` and `MaxScopeHeaderBytes` describe a grant and a connection's scope, and `ScopeHandler` lets a client narrow it within the grant.
- `NewWriter` starts a stream on one request with no hub, and refuses a `ResponseWriter` that cannot flush or bound its writes with `ErrStreamingUnsupported`. `NewReader` reads a stream from Go, one bounded `Frame` per `Next`.
- `Publish` sends a frame to every audience whose grant matches its topic, and returns nil, or `ErrEventName`, `ErrFrameTooLarge` or `ErrInvalidUTF8`.
- `DigestHandler`, which takes the caller's grant function, a `Resolver` and two `WithDigest*` options and returns an error wrapping `ErrConfig` for a refused one, answers a client that reconciles. A resolver receives `Held` subjects and answers one `State` each, with a `Subject`, a `Version` and a `Status` (`StatusCurrent`, `StatusGone` or `StatusForbidden`).
- `Position` and `Snapshot`, each for one grant, and `ClientCount`, `QueuedFrames` and `Shutdown` inspect and stop the hub.
- `Hello`, `Verdict`, `Cursor`, `ParseCursor`, `Wire`, `MaxOffset` and `MaxFrameBytes` describe the wire. `PresenceEvent`, with its `PresenceKind`, `PresenceCause` and `PresenceWrite` values, is what the presence hook receives.
- `feedwire` encodes and decodes the change feed's `changed` and `listening` frames and its `Feed-Position` header, with `Version`, `MaxRev` and the name checks.
- `ssetest` holds `Serve`, `ReadFrames`, `FrameReader`, `Recorder` and `RetryEvent` for your tests.
- The TypeScript package exports `createStream`, `createVersionMap`, `createDigestClient`, `createWorkerHost`, `attachToWorker`, `createVisibilityManager` and `createOnlineManager`, the wire helpers, `connectionOf`, and the types they take and return. Its parser, reducer and tab fold are internal. The `./feed` entry exports `createFeed`, `retainListening`, `FEED_VERSION`, `FeedVersionMismatch` and their types, and `./feed/worker` is a ready `SharedWorker` script that shares one feed stream between tabs.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/sse/v3) and [JSR](https://jsr.io/@cplieger/sse/doc). [Running the hub](docs/hub.md) covers every option and method.

## A client resumes exactly or reconciles

Every connection opens with an `sse:hello` frame. Its `resumed` field is true only when the hub still holds every frame the client missed and their number is within the `WithReplyMaxEvents` cap. Those frames then follow the hello in order. Otherwise the hub replays nothing, and the client asks your server what changed. The hello's `verdict` says why, for logs and counters.

With `WithBuild(id)`, the hello also carries `build`, the server's build. A page that reconnects to a redeployed server learns it from the hello, before its revalidation reads anything, and the TypeScript client hands it to `revalidate` as `ctx.build`.

The hub runs inside one Go process and keeps its replay buffers in memory, one per audience: the connections served under one grant. Each audience has its own epoch and offsets, so a frame on a topic outside a grant moves nothing that grant's connections read. Two processes never share a buffer. A client that falls too far behind gets an `sse:reset` frame and is dropped, so `Publish` never waits for it. An audience's epoch is minted when the audience is created. A client that reconnects after a restart, to another process, or under another grant presents a cursor from another epoch and reconciles.

To reconcile, the client posts the versions it holds to `DigestHandler`. Your `Resolver` answers each item's current version, and the handler replies with what changed or was removed. Mount it and the `Serve` route behind your own authentication and cross-origin checks, because the hub performs neither.

The TypeScript client treats a stream without a valid hello as a failed connection. A native `EventSource` can read the stream and send `Last-Event-ID`. Your code must then read the `sse:hello` frame and reconcile when `resumed` is false, and it gets none of the client's liveness checks.

[The wire contract](docs/wire.md) lists the hello's fields, every verdict, the digest JSON and its refusals.

## A change feed for stores

For a server whose state lives in stores with a change log, the [feedwire](feedwire) package and the `@cplieger/sse/feed` entry add a change feed on the same stream. A commit announces only its kinds in a `changed` frame, each connection opens with a `listening` frame giving the revision from which it hears every kind, and every read carries its position in a `Feed-Position` header. The tab compares each read's position with those revisions, so after any reconnect, worker restart or file restore only the stores that missed a commit read again: through a catch-up from their own position when the source keeps a log, in full otherwise. [The change feed](docs/feed.md) describes the frames, the header and every rule the client applies.

## The browser client follows the tab

`createStream` owns the connection over `fetch` and `ReadableStream`, so it can send headers and see the response status. It presents the cursor it holds and treats the stream as dead after `max(3 × keepalive, 15s)` with no bytes, 45 seconds at the default keepalive. It closes a hidden tab's stream after 60 seconds and reopens it when the tab is shown. It reconnects with full-jitter backoff, after a stream that ended early no sooner than the server's `retry` says, unless the page is shown again or the network comes back. While your `revalidate` callback runs, it holds incoming frames and then delivers them in order.

The client needs Chrome 98, Firefox 97 or Safari 15.4 or later. `SharedWorker` is optional, and each tab falls back to its own stream where it is missing. The DOM readers are injectable, so the same client runs in Node. [web/README.md](web/README.md) documents it in full.

## Documentation

- [Running the hub](docs/hub.md) covers every option, serving, a stream without a hub, publishing, presence and the test helpers, for anyone wiring the hub into a server.
- [The wire contract](docs/wire.md) describes the cursor, the stream, the hello and the digest, for anyone writing a client or reading a stream by hand.
- [The change feed](docs/feed.md) describes the `changed` and `listening` frames, the `Feed-Position` header and how the client applies them, for anyone emitting or reading the feed.
- [feedwire](feedwire/README.md) lists the feed's bounds, its frozen members and the lockstep rule.
- [web/README.md](web/README.md) documents the TypeScript client.
- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Credits

- The cursor, the hello's verdict and the rule that only `resumed: true` resumes follow the recovery handshake of [Centrifugo](https://github.com/centrifugal/centrifugo).
- The browser client's parse loop follows [eventsource-parser](https://github.com/rexxars/eventsource-parser).
- The silence watchdog's `max(3 × keepalive, 15s)` follows [Yaffle/EventSource](https://github.com/Yaffle/EventSource).
- The client's version map follows IMAP CONDSTORE, [RFC 7162](https://www.rfc-editor.org/rfc/rfc7162). A new epoch discards every cached version, as a `UIDVALIDITY` change does.
- The Go module's JSON error responses come from [httpserver](https://github.com/cplieger/go/tree/main/httpserver), a module by the same author.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE). Third-party attributions are in [web/THIRD_PARTY_NOTICES.md](web/THIRD_PARTY_NOTICES.md).
