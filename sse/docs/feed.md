# The change feed

This page describes the change feed's wire and how `@cplieger/sse/feed` keeps a tab's stores current with it, for anyone writing a server that emits the frames or a client that reads them. The Go encoders and decoders are in [feedwire](../feedwire/README.md), and the TypeScript client's API is in [web/README.md](../web/README.md#the-change-feed-cpliegerssefeed).

A server keeps one or more **sources**, each with its own epoch and its own revisions: a store with a change log, a settings file, or an in-memory set of parts with no log. Each **kind** belongs to one source. A commit announces only the kinds it touched, never its rows. A tab that holds a kind reads its rows through the server's catch-up endpoint (a source with a log) or reads it again in full (any other kind).

## The frames and the header

The feed rides on the hub's stream as two named events.

`changed` announces one commit of one source. `rev` is the source's revision after the commit, and `kinds` names the kinds it touched, sorted, with no repeat:

```text
event: changed
data: {"source":"store","epoch":"9f2c4e1a7b3d5f60819a2b3c4d5e6f70","rev":1234,"kinds":["budgets","runs"]}
```

`listening` is the first frame a server writes on every connection, fresh or resumed, after the hello and any replay. It carries no id, so it is never replayed. It names, for each source, its epoch and each kind's **floor**: a revision such that every later commit touching the kind reaches this connection as a `changed` frame. A kind no commit has touched yet is omitted. `feed` is the frame format and `wire` is the server's wire version:

```text
event: listening
data: {"feed":2,"wire":"3.4","sources":[{"source":"store","epoch":"9f2c4e1a7b3d5f60819a2b3c4d5e6f70","floors":{"budgets":1101,"runs":1230}}]}
```

When a source gets a new epoch inside one process (its file was replaced and reopened), the server publishes a `listening` frame naming only that source, with no `wire`, before any frame of the new epoch. That frame has an id, so a resume replays it.

`Feed-Position` is set on every read of a kind, as an RFC 9651 dictionary with one member per source. It is the position taken before the read, so it is never above what the read shows:

```text
Feed-Position: store=1234;epoch="9f2c4e1a7b3d5f60819a2b3c4d5e6f70", live=7;epoch="41ab0c9d8e7f6a5b4c3d2e1f00112233"
```

The bounds both halves enforce are listed in [feedwire's README](../feedwire/README.md#bounds). The fixtures in [`testdata/feed/cases.json`](../testdata/feed/cases.json) hold valid and refused cases of each frame and of the header, and both the Go and the TypeScript tests read them.

## Listen first, read second

A tab treats a read's position as complete only once it knows the point from which it hears every frame of that source. For each source it keeps the current epoch and each kind's floor, from its connection's `listening` frame, and every `changed` frame naming a kind raises that kind's floor.

Each `watch` call is a **subscription**: a kind, a sink and its own watermark, the position of its newest read. Every read is the feed's, through the sink's `read`: the first, which `watch` starts, a re-read a frame calls for, and a screen's Retry through `reread()`. Each response of a read gives `read`'s `seed` callback its headers, every page's for a paged read, and the read's **position** is its lowest seed. A subscription is **covered** when its watermark is on the source's current epoch and at or above its kind's floor. One below its floor has missed a commit: a subscription of a logged source is caught up from its watermark, and any other is read again in full through its sink's `read`.

This is enough because each page's seed at revision R is taken before that page's read. A commit above the lowest seed is either at or below the kind's floor, so the subscription is below the floor and is caught up, or above the floor, so it arrives as a frame, which raises the floor and catches the subscription up. A page read later than the commit may already hold it, so a repeat delivery reaches the sink's keyed `upsert`. Two subscriptions of one kind, a list read at 100 and a detail at 200, each compare their own watermark.

## How the client applies frames

1. **Position.** A read's position before the source's first `listening` frame waits, and that frame checks it. A position on the current epoch is checked when its read settles. A read on another epoch, or one whose seeds span two, is read again at once, and from the second such read after a `listening` frame of the source on the stream's reconnect curve. A `listening` frame that names the epoch the read found ends that wait with no further read. A read in which any page carried no position for the source gives no watermark: when it heard a frame of its kind or source while in flight, one full read follows after `coalesceMs`, and when it heard none, none follows.
2. **Epoch.** Only a `listening` frame moves a source's epoch. When it changes, every subscription of that source on another epoch is read again. Another source's epoch never touches a subscription.
3. **Frames.** A `changed` or `listening` frame on the current epoch raises floors, never lowers them, and marks each subscription below its floor. A subscription with no watermark is marked by the next frame of its kind or source.
4. **One catch-up per source.** After `coalesceMs` (50 ms by default) the client sends one catch-up per source for its marked subscriptions, from the lowest of their watermarks, with the source's current epoch. Frames that arrive while it is in flight queue at most one more.
5. **Apply.** An answer upserts, then removes, then moves each subscription in its request to the answer's revision. A subscription the feed starts reading while the request is in flight leaves it: the answer applies none of its rows to that subscription, even when it arrives after the read completed, and the read's position decides it. A signal kind, a sink with no `upsert`, or a sink with no `remove` whose kind the answer removes keys of, is read again instead. A sink whose `upsert` or `remove` stops its own subscription keeps that outcome. A sink whose `upsert` or `remove` throws is reported through `reportError` and read again unless it was stopped, and the answer still applies to the rest of its request. A `full` answer reads again every subscription still in its request. A subscription whose own position is past the answer's revision takes none of this: it is compared with its floor alone. The whole answer is checked before any sink sees a row: its source, epoch, revision, `full`, signals, and the lists under `upserts` and `removed`. One that fails moves no position, is reported through `reportError` with the name of the member, and its subscriptions are read again in full, as after a refused catch-up. The form of a row is for your decoder to check.
6. **Sources with no log.** A burst of frames in one `coalesceMs` window gives each marked subscription one full read.
7. **Failure.** A catch-up that may succeed if sent again (`retry`) is sent again on the stream's reconnect curve, 500 ms doubling to 30 s with full jitter by default. Frames during that wait only mark the source's subscriptions, those with no watermark included, and a `listening` frame of the source ends it at once. A refused one reads its subscriptions again in full, at once.

    A server that lags answers from before a change that a frame already named. Asking it at once would give the same answer, so each of these waits on that curve until an answer is up to date: the next catch-up after such an answer, whose rows are applied; the next read of a source with no log after such a read; and, for a logged source, the next full read that a catch-up calls for (`full`, a signal, a refusal) after one that came back from before the change. A 401 is the stream's `auth_lost`, not the feed's.
8. **Untrusted frames.** Every feed frame is parsed strictly. A kind or source this build does not know is dropped and the rest applied, because a newer server build may name it. A `listening` frame of another feed format stops the client applying feed frames until a frame of its own format arrives. No frame then causes a read or a reconnect, and a read that failed is still tried again. A frame that fails the parse, or a `changed` frame on another epoch, is lost track: the client forgets its floors, calls `reconnect()` once, and the new connection's `listening` frame checks every subscription. That frame, which carries `wire`, ends the episode even when the new view no longer holds a source; a later bad frame calls `reconnect()` again.
9. **Wire version.** Every `listening` frame's `wire`, in any format, goes to `onWire`. It is the version of the server's API as `Wire-Version` carries it, so a page that only listens learns at its next connection whether the server still serves it.
10. **A source the view loses.** A connection's `listening` frame, the one that carries `wire`, names every source of that connection's view. Each declared source it omits loses its epoch and floors, its catch-up in flight is aborted and applies nothing, every read of its subscriptions is aborted through that read's signal, and each of its sinks is told to `clear()`. Its subscriptions then wait with no position, and the next `listening` frame that names the source reads each in full. A connection's frame that names a known source under a new epoch loses it the same way, also when track was lost in between, since the new view may withhold rows read under the old one. It then reads each of its subscriptions in full at once. A `listening` frame without `wire` changes only the sources it lists.

A subscription is **reading** from the call to its sink's `read` until the promise it returned settles, and nothing else ends it. Frames during the read only mark the subscription, so it never has two reads in flight, and `reread()` does nothing then. At the settling, the read's position is checked once against the floor. A `seed` call after the read settled or was aborted changes nothing. A read that rejects, throws or settles with no seed has failed, whatever it seeded. The feed reads again by itself on the stream's reconnect curve, for as long as the subscription stands and also when no frame arrives. One read runs at a time, except where the feed aborts one because its rows may not be shown any more, at a lost source or a `reset()`: the read that replaces it starts at once. A `listening` frame of its source or the screen's `reread()` retries it at once, and a read that settles with a seed resets the curve.

The feed paints nothing while a read is in flight. A sink that shows a loading skeleton while it reads wraps that read in `skeletonTiming` from `@cplieger/ui/skeleton` itself, so a fast read never flashes one.

## The sink

A sink's `read` reads the kind in full and passes its `signal` to its requests. Its third argument, `{ passive }`, is false for the first read of a `watch` and for `reread()`, the reads a view or a person asks for, and true for every read the feed starts on its own: a re-read a frame or a catch-up calls for, and a retry after a failed read. The sink sends a passive read with httpwire's `Wire-Passive: ?1` header, and the app's `catchUp` sends every catch-up with it, so a server counts these reads as polls, not as the person's activity. A paged read pages by keyset, each page starting after the previous page's last key, or over a stable snapshot, or it restarts an offset traversal when the collection changes during it: offset pages read A,B, then a deletion of A moves the unchanged C to offset one, the next page starts at offset two, and C is never read while the catch-up reports only A's deletion. The sink stages pages by key and replaces the rows it shows only after a successful read whose signal was not aborted, and commits no row once it aborted. Its keyed `upsert` and `remove` tolerate a repeat delivery of the same row. `clear()` drops every row it shows: its source left the connection's view. The feed cannot check any of this; convergence depends on it.

## Every path to a read's position and a stream position

| Path | Where the floors come from | What covers the read |
| --- | --- | --- |
| The first read, which `watch` starts, and the first connect | the connection's `listening` frame | a position before the frame waits for it; one after it is checked when its read settles |
| A tab attaching to a running `SharedWorker` | the frame the worker host retained, posted before any later frame | the retained floors hold every frame the host received before the attach |
| A tab that slept until the worker gave its line up | the same retained frame, posted when the tab answers again | as for a tab attaching, so a row deleted meanwhile leaves its list |
| A hello that resumed | the replayed frames, then the `listening` frame | nothing was lost; the frame catches a subscription up only when a commit landed while the server joined the connection |
| A hello that did not resume | the new connection's `listening` frame | every subscription below its kind's new floor is caught up or read again; a quiet kind costs nothing |
| A read in flight across a reconnect | the new connection's `listening` frame | answered before the frame, the frame checks it; answered after, its position is checked against the new floors |
| A screen's Retry, or a re-read during a catch-up | the source's floors | `reread()` starts a read unless one is in flight; the subscription leaves the catch-up, takes none of its answer, and its read's position decides it |
| A source the person's view loses | the connection's `listening` frame, which omits it | its reads abort, its catch-up applies nothing, its sinks `clear()`, and the next frame naming it reads each subscription in full |
| A worker the browser ended, and a tab that spawned a new one | the new worker's first `listening` frame | as a hello that did not resume |
| A server restart or a change of the person's view | the connection's `listening` frame naming each source's new epoch | the source's reads and catch-up abort, its sinks `clear()`, and each of its subscriptions reads in full |
| A source's file replaced inside one process | the `listening` frame published at the reopen | each subscription of that source reads in full once, and its rows stay until then |
| A read on another epoch than the current one, or seeds on two epochs | the next `listening` frame of that source | one full read at once, then one for each step of the reconnect curve until that frame arrives |
| A source started after the stream joined | the `listening` frame the start publishes | the source's subscriptions wait until it arrives |
| A tab with no `SharedWorker` | the tab's own connection's `listening` frame | every row above, with the tab's own stream in the worker's place |
| Frames held during a revalidation and then discarded | the next connection's `listening` frame | the stream ends the connection, so this is a hello that did not resume |
| A tab attaching between two connections | the resumed connection's `listening` frame | a replayed `changed` frame for a source with no current epoch is ignored; the frame's floors cover every replayed commit |
| A server running a newer build | the new connection's `listening` frame, its unknown kinds and sources dropped | the known kinds apply as on any connection, and `wire` reaches `onWire` |
| A server writing another feed format | none | no feed frame applies until a `listening` frame of the tab's own format, which checks every subscription |
| Churn on a source with no log | each `changed` frame | one full read per `coalesceMs` window, and one more only when its position is below the floor, or it has none and heard a frame while in flight |
| A full read in flight, or one that failed | the frames that arrive during the read | the re-reading state above |
| An account change, each tab calling `reset(change)` | the new connection's `listening` frame | every read and catch-up aborts and applies nothing, each sink `clear()`s, each subscription reads in full, and the stream reconnects without its cursor; tabs resetting for one change share one connection of the worker's stream, and a newer change supersedes it |
| A frame the tab could not read | none until the reconnect | lost track: one `reconnect()`, then the new `listening` frame checks every subscription |
| A catch-up answered `maintenance` while the server replaces a file | the reopen's `listening` frame | the catch-up is sent again on the curve; the reopen's frame ends the wait and reads each subscription of the source again once |

## Sharing one stream between tabs

`@cplieger/sse/feed/worker` is a ready `SharedWorker` script for an app whose stream carries only the feed, so such an app writes no worker. It opens one stream for every tab, at the root-relative path in its URL's `stream` query parameter, and throws a `RangeError` naming the parameter when it is missing or names no root-relative path, so no stream opens on a default. Its host takes no revalidation, because each connection's `listening` frame carries what a reconnect needs.

The app lists the entry as a `Classic` entry of `go/webbundle`, whose `Path` is the package's file under the static-src root:

```go
webbundle.Entry{Name: "feed_worker", Path: "node_modules/@cplieger/sse/src/feed/worker.ts", Kind: webbundle.Classic}
```

`createFeed`'s `stream` option, given in place of `reconnect`, takes the stream's path and the entry's served URL, `BUNDLE_URLS.feed_worker`. It opens the `SharedWorker` at that URL with the path set as its `stream` query parameter, and throws a `RangeError` for a URL that does not parse, has a fragment or has its own `stream` parameter. A tab with no `SharedWorker` opens its own stream at the path. Its `onLifecycle` receives the tab's lifecycle records either way, so the app hears `state` for its connection status, `tab_attached` with the state at the moment a tab joins a running stream, and `auth_lost` for a credential the server no longer takes.

An app whose stream also carries its own events, or whose `revalidate` has work outside the feed, writes its own worker script instead, and passes `retainListening` as `createWorkerHost`'s `retain` option. It folds every frame the host's stream delivers into one retained `listening` frame: a new epoch replaces its source's entry, the same epoch keeps each kind's higher floor, and a `changed` frame raises the floors it names, and a connection's frame, the one carrying `wire`, drops every source it does not name. The host posts the retained frame to each tab inside the attach, and to a tab that answers again after its line was given up, before any later frame. It clears the frame when the connection ends. A frame that fails the parse, or a `changed` frame on another epoch than its source's, marks the retained frame as lost track, so a tab that gets it reconnects once.

## The lockstep rule

A change to any frame member or to the header changes, in one pull request of this repository: `feedwire`, the fixtures, `feedwire.Version`, and the TypeScript parser with its `FEED_VERSION`. No member is added inside a version. In every format from 2 on, `listening` keeps a required top-level `feed` integer and an optional top-level `wire` holding the version of the server's API, such as `3.4`, so a client of one format can read the server's version from a frame of another.

An app pins the encoder through `go.mod` and the parser through `package.json`. `createFeed` throws `FeedVersionMismatch` when the app's generated `FEED_VERSION` is not the package's, so a build that pairs two formats fails its first test that creates a feed.
