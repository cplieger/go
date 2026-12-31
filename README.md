# go

This README may describe changes that are not released yet. For the newest stable release, follow the [README on the `main` branch](https://github.com/cplieger/go/blob/main/README.md).

These are the general-purpose Go libraries the cplieger projects build on, one Go module per directory. Each module has its own version, its own tags (`<module>/vX.Y.Z`) and its own README, and you import it by its directory, with `/vN` added from major 2 (each module's README gives its exact `go get` line):

```sh
go get github.com/cplieger/go/<module>@latest
```

`@latest` installs the newest stable release of a module, or its newest test version while the module has no stable release.

A module with a TypeScript half keeps it in `<module>/web` and publishes it to npm and JSR as `@cplieger/<module>`, at the module's version.

Nothing here imports a cplieger repository outside this one.

## Modules

### Untrusted input

| Module | What it does |
| --- | --- |
| [`textsafe`](core/textsafe) | Keeps untrusted text from forging your Go log lines, starting terminal escapes or reordering what a reader sees in a JSON document or report, and reads an HTTP request's bearer credential. |
| [`urlform`](core/urlform) | Tells your Go code which host a browser opens for an untrusted URL, or that it cannot vouch for one, before you publish or match the link. |
| [`ssrf`](ssrf) | Keeps your Go service's outbound requests off private networks and cloud metadata endpoints, by checking URLs before you fetch and every address at connect time. |
| [`jsonx`](core/jsonx) | Decodes the integer fields of someone else's JSON in Go, whether a value arrives as `14`, `"14"`, `null`, `"unknown"` or `9.0`, under one policy you choose, and caps how many elements an untrusted JSON body may decode before it allocates them. |
| [`xmlx`](core/xmlx) | Caps the memory and work an untrusted XML document can cost your Go program, before and during an `encoding/xml` decode. |
| [`unpack`](unpack) | Opens a tar, zip or RAR archive, or a gzip, bzip2, xz or zstd file, that came from someone else, under byte, entry and memory limits you set. |
| [`pathinside`](core/pathinside) | Catches path traversal in Go by checking that an untrusted path stays inside its root, and that a path from a config file was written without `..`. |
| [`textfold`](textfold) | Writes a text without case and accents, so that a search in your Go app finds "Pokémon" for "pokemon", and leaves alone what would make another word in Japanese or Russian. |
| [`keyenc`](keyenc) | Joins untrusted strings into one cache, dedupe or map key with no separator collisions, and builds the same key byte for byte in Go and TypeScript. |
| [`secretscan`](core/secretscan) | Tells your Go code whether a string someone is about to post or send looks like a credential, and names the gitleaks rule that matched, with a cost that grows with the string's length up to a 64 KiB bound. |
| [`ratelimit`](core/ratelimit) | Gives one loop of your Go app a token bucket, such as the loop that reads a WebSocket, so that a client that sends too fast is stopped. |

### HTTP

| Module | What it does |
| --- | --- |
| [`httpclient`](httpclient) | Makes your Go HTTP calls survive flaky servers, with retries, backoff and Retry-After built in. |
| [`proxyrule`](proxyrule) | Checks a forward proxy URL from a setting against what `net/http` can dial, and tells which 5xx answer to `CONNECT` a retry may change. |
| [`callgate`](callgate) | Sends every call your Go app makes to an upstream service through one gate that refuses calls while a rate limit holds, stops sending a refused credential, caps your writes and tells you whether a failed write may have run, and answers its refusals to your API's clients through httpwire, from its callwire package. |
| [`httpcache`](httpcache) | Makes your Go client's repeated GET requests cost less: when the server answers `304 Not Modified`, the answer comes from memory. |
| [`httpserver`](httpserver) | Hardens your Go `net/http` server with access logging, security headers, a client IP that cannot be spoofed and graceful shutdown, and serves a single-page app under a strict Content-Security-Policy. |
| [`httpwire`](httpwire) | Declares your Go app's JSON API once, as a table of rows that binds typed handlers, answers one error envelope and replays idempotent writes, with a matching TypeScript decoder for the browser. |
| [`ownersock`](ownersock) | Gives your Go app an admin socket that only processes running as the app's own user can reach, serving HTTP over a unix socket with a client whose errors tell the command-line user what to do. |
| [`sse`](sse) | Keeps browser tabs in step with your Go server's Server-Sent Events through sleep, reconnects and restarts, with a Go hub and a matching TypeScript browser client. |
| [`webhook`](webhook) | Sends a message from your Go app to a chat, a phone service or a program of your user's own, as one web request that a JSON template file describes, so a new service is a new file. |
| [`webpush`](webpush) | Sends Web Push notifications from your Go server to your users' browsers: encrypts and signs each message, posts it only to the browser vendors' push services, and tells you whether to retry, wait or drop the subscription. |

### Service runtime

| Module | What it does |
| --- | --- |
| [`errcode`](core/errcode) | Gives your Go services one machine error-code vocabulary: the grammar a code must match and what a code means to a client, with no HTTP dependency so a worker or a chart reader can hold one too. |
| [`slogx`](core/slogx) | Gives every Go service the same `log/slog` setup in one call, with text or JSON output, UTC timestamps, a level you can change at run time and `LOG_LEVEL` parsing. |
| [`lifecycle`](core/lifecycle) | Runs the parts of your Go app side by side, such as its ports and a nightly backup, and stops them in one order within the ten seconds Docker gives a container. |
| [`masked`](core/masked) | Holds passwords, tokens and API keys in memory so that no log line, error message, JSON body or debug dump shows them, with test checks that find a field or printer that would. |
| [`sealed`](core/sealed) | Keeps your Go app's key file and seals its cookies, cursors and stored secrets under it with AES-256-GCM, with key rotation that tells you which values to seal again. |
| [`envx`](core/envx) | Configures your Go app from environment variables and Docker secrets, with typed getters that fall back to your defaults and log a typo instead of hiding it, and secrets that come back masked. |
| [`yamlenv`](yamlenv) | Loads a YAML config file and fills `${VAR}` references from the environment after parsing, so a value cannot change the file's structure. |
| [`health`](health) | Gives a Go service one health verdict, kept in memory, served at `GET /healthz` and checked by the same binary when Docker asks, with no shell, curl or wget. |
| [`measure`](measure) | Gives your Go service a Prometheus `/metrics` endpoint with counters, gauges, histograms, state sets and process metrics, declaring each series' unit once for the page and your charts, using only the standard library. |
| [`chartdata`](chartdata) | Turns those series into the data your charts draw: typed frames the `@cplieger/ui` chart elements take as they are, built from your store or sampled from the registry, and live events that change a chart already drawn. |
| [`scheduler`](scheduler) | Lets your Go container run its job on an interval or an outside trigger, with no overlapping runs and a clean shutdown. |
| [`toast`](toast) | Decides what a person using your Go app gets told, in the app and as a browser push, from a table of kinds your app raises inside its own store transactions. |
| [`sqlitestore`](sqlitestore) | Keeps your Go app's data in SQLite files that survive power cuts, failing disks and updates, with backups made while the app runs. |
| [`storewire`](storewire) | Joins your Go app's SQLite files to its HTTP API, so that a request sent twice takes effect once, also when the app was killed in between. |
| [`filesafe`](core/filesafe) | Writes files from Go so that a crash or a power loss leaves the complete old content or the complete new content, never a partial file. |
| [`keylock`](core/keylock) | Gives your Go code one lock per key, so work on one file, user or record waits for itself while work on other keys runs. |
| [`memlimit`](core/memlimit) | Tells Go how much memory your app's container has, so that Go cleans up before the kernel stops the app, and says in the log when the container needs more. |
| [`kirocli`](kirocli) | Lets your Go app read kiro-cli's session store, find kiro-cli's data and runtime directories, and start kiro-cli's engine with faster Node.js flags. |
| [`systembin`](core/systembin) | Runs the binaries baked into your Go app's container image from `/usr/bin` or `/bin`, never from a writable directory earlier on `PATH`. |

### Code generation

| Module | What it does |
| --- | --- |
| [`wiregen`](wiregen) | Generates TypeScript types, validating JSON decoders, a typed HTTP client and an OpenAPI 3.1 document from your Go structs and endpoint table, so your TypeScript front end checks every payload your Go server sends. |
| [`webbundle`](webbundle) | Builds your single-page app's web bundle at build time with esbuild: content-hashed scripts and stylesheets, shells that name them, licence notices, icons drawn from one SVG mark and the manifest `httpserver` serves. |

### Testing

| Module | What it does |
| --- | --- |
| [`apptest`](apptest) | Checks from your Go app's own tests that its packages import only what your import rules allow, and that its shipped Prometheus and Loki alert rules still read the metrics, condition codes and log lines the app writes, and holds recorded upstream answers for client tests. |

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
