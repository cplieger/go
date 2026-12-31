# HTTP probe

This page covers the `probe` package and its binary. A service that always listens uses the package in its own `health` subcommand to ask its `/healthz`. An image whose main process is a server you did not write uses the binary against that server's endpoint. The page covers both, then timeouts, several URLs, what the probe checks, what a failure says and its exit codes.

## Your own service's health subcommand

Pass `probe.CheckSetting` the name of the setting that holds the listen address, the address itself and the route to ask for. It builds the URL, probes it and reports a failure under the setting's name:

```go
if len(os.Args) > 1 && os.Args[1] == "health" {
    log.SetOutput(io.Discard)
    os.Exit(probe.CheckSetting(os.Stderr, probe.Budget, "LISTEN_ADDR", listenAddr, "/healthz"))
}
```

The `log.SetOutput` line closes a second output. `net/http` writes the bytes it read on a connection with no request pending through the standard library's default logger. So a service that greets a connection can put its own bytes in the health log. The subcommand exits with the verdict, so it never restores the logger. [What the guarantee covers](#what-the-guarantee-covers) gives the detail.

Dispatch the subcommand first in `main` and return before any other start-up work, so a probe never contends with the running server. Such work includes loading the configuration, opening a store or taking a lock. Read the listen address from the same constant or parsed setting the server binds. In the image, call the binary by its absolute path: `HEALTHCHECK CMD ["/app", "health"]`.

The address is a `net.Listen` address such as `:8080`. `probe.CheckSetting` builds an `http://` URL from it, and a redirect to HTTPS changes the origin, which the probe refuses. A listener that terminates TLS in the container takes `probe.Check` with its own `https://` URL instead.

`probe.LocalURL` exports the same address mapping: give it a listen address and a path, and it returns the URL to probe. Its second argument is escaped whole as a path, so `/ready?full=1` reaches the listener as `/ready%3Ffull=1`. In contrast, `probe.CheckSetting`'s route keeps its own escaping and query.

- An empty or unspecified host (`0.0.0.0`, `::`) becomes `127.0.0.1`, which a listener on network `tcp` or `tcp4` answers on. For a `tcp6` listener, pass `[::1]:port`.
- Any other host is kept, because a listener bound to one address answers on no other. An IPv6 host is bracketed.
- A missing port, a port outside 1 to 65535 or a host that makes no valid URL is a failure, reported before any request. So is a route that does not start with a literal `/`. An escaped slash such as `%2Fready` does not count as the leading `/`. The reason names the part that failed and no value, and `LocalURL` returns the same text as an error.

The probe never uses `HTTP_PROXY`, `HTTPS_PROXY` or `NO_PROXY`. It opens a new connection for every URL, so its first request goes to the listener itself. It then follows up to nine redirects, each within the origin of the URL it started from, and the final response decides health.

The origin is the scheme, the host and the port. Any difference in any of the three is another origin, and a redirect there fails with `redirected to another origin` before the probe sends any request to it. Every hop is compared with the URL the probe started from, before the hop limit. So a chain cannot step away one hop at a time, and a tenth redirect to another origin still gets this reason.

Spellings of one origin count as the same:

- The scheme and a host name compare without regard to ASCII case.
- An IP address compares as an address, with its zone as written.
- The port compares as a number, the scheme's default when none is written.

So `http://Example.test:080/` and `http://example.test/` are one origin. A trailing dot makes another host name, and so does any other difference in the host's bytes. The comparison is of the URLs' origins, not of the addresses a name resolves to, so it does not establish which listener a request reaches.

The probe refuses rather than follows such a redirect, because a health check that leaves its own listener is a misconfiguration. It also refuses because the request it would send carries the path and query the listener chose.

On a same-origin hop the probe drops the fragment from the `Referer` the HTTP client generates. It drops the whole `Referer` when the host is an IPv6 address with a zone, since the zone names an interface of the probing machine. These guarantees hold for the native builds the container runs. A `js/wasm` build sends through the browser's Fetch API. Fetch follows redirects before the probe sees them, and passes on only the status code it parsed.

A host allowlist in front of `/healthz` sees the probe like any other client. When the listener binds every address, the probe's request has a loopback `Host` and a loopback peer. So an allowlist that exempts loopback requests admits it. When the listener binds one non-loopback address, the probe's `Host` and peer are that address, which no loopback exemption covers. So that address must be on the allowlist, or the service adds its own bind host to its policy.

## A server you did not write

Nothing in such an image records a verdict, so the endpoint's answer is the health signal. Build the static binary in a builder stage and copy it into the image:

```dockerfile
FROM golang:1.27-alpine AS probe
RUN CGO_ENABLED=0 GOBIN=/out go install github.com/cplieger/go/health/v2/probe/cmd/probe@latest

FROM gcr.io/distroless/static-debian12
COPY --from=probe /out/probe /probe
HEALTHCHECK --interval=30s --timeout=6s --retries=3 \
    CMD ["/probe", "http://127.0.0.1:2019/config/"]
```

No prebuilt binary is published, so `go install` in a builder stage is the way to get it. Pin a version in place of `@latest` to keep builds repeatable, written as `@vX.Y.Z`. The probe is a package of the health module, so it shares health's versions: pin the same `@vX.Y.Z` you use for `github.com/cplieger/go/health/v2`.

## Timeouts

The timeout is one budget shared by every URL in a run: `-timeout` for the binary, 5 seconds by default. It is the second argument of `probe.Check` and `probe.CheckSetting`, and the first of `probe.Run`. Keep it below Docker's `--timeout`: with the default, `--timeout=6s`. The probe needs that margin to give up, write its verdict to stderr and exit 1 before Docker stops the check. A zero or negative timeout fails at once.

A check Docker stops still counts as failed. The binary holds every failure line until the run ends. If Docker stops the binary before it writes the verdict, all buffered failure lines are lost, including the lines for URLs that already failed.

## Several URLs

Pass several URLs to check several surfaces in one run. Every URL must answer 2xx within the shared budget:

```dockerfile
CMD ["/probe", "-timeout", "4s", "http://127.0.0.1:80/health", "http://127.0.0.1:2019/config/"]
```

The probe checks every URL even after one fails, and writes one line for each failure. A run that reaches its end names every broken surface. The binary writes those lines to stderr together when the run is over. If Docker stops the binary before it writes the verdict, all buffered failure lines are lost. Docker keeps the first 4096 bytes of a check's output.

## What it checks

The probe sends a GET to exactly the URLs you pass, with its own HTTP client. It follows up to nine redirects within the URL's origin and stops when the shared deadline passes. It passes when the final response has a 2xx status.

A redirect to another origin is a failure, as [your own service's health subcommand](#your-own-services-health-subcommand) describes. Any other status, a malformed status code, a connection error or the end of the budget is a failure too. It has no TCP mode and no setting for other status codes.

The probe speaks HTTP/1.1 only and makes one attempt per URL. It offers no HTTP/2 when it negotiates TLS and sends no cleartext HTTP/2, because it asks its own listener, where HTTP/2 gains it nothing. A server that answers only cleartext HTTP/2 with prior knowledge cannot be probed, while one behind TLS falls back to HTTP/1.1. A `js/wasm` build using the browser's Fetch API leaves the protocol to the browser.

The probe does not retry a failed attempt. The orchestrator owns retries, such as Docker's `--retries`, and a probe that retried on its own would hide a flapping service from it.

The probe refuses every informational response, a `1xx` status such as `103 Early Hints`, even when a valid `2xx` follows it, and reads it as `answered an informational status code`. A health check has no use for one, so a server that sends Early Hints, or answers `101 Switching Protocols`, on its health route fails the probe. Serve that route without them.

That reason applies when Go hands the probe an interim status or returns a final `101`. A response Go's own decoder rejects first reads as `the request failed` instead. Examples are a status code that is not exactly three bytes, or an interim response whose header has a malformed line. Both are failures, so the verdict is unhealthy either way.

An `https://` URL works too. The probe verifies the server's certificate against the image's system certificates and has no option to skip that check, so the image needs CA certificates. `gcr.io/distroless/static-debian12` includes them.

## What a failure says

Each failure is one line on the writer you pass, which is stderr for `probe.Run` and the binary. `probe.CheckSetting` names the setting and one reason:

```text
unhealthy: LISTEN_ADDR: connection refused
```

The binary and `probe.Check` name the URL's position in the command, counted from 1:

```text
unhealthy: URL 2: answered 502 Bad Gateway
```

The reason holds no part of the URL, the host, the port or the route, and no text derived from the listen address. Docker keeps a healthcheck's output in the container's health log, and a miswired setting holds whatever it was given, a password among the possibilities. To read the address, open the setting or the healthcheck command in your own configuration.

The name in front of the reason is the one you passed. `probe.Check` writes the URL's position in the command and never the URL itself. `probe.CheckSetting` writes your setting label as given when it is 1 to 64 ASCII bytes from `[A-Za-z0-9_.-]`. Otherwise it writes the fixed word `setting`, so a label cannot add a line to the health log.

The label is yours and is printed verbatim once it has that shape, so pass the setting's public name. A value of that shape in the label's place, such as a bare host name, is printed as given. The address argument is checked on its own, so a call with the two swapped fails on the address it got.

The reasons are fixed text, apart from the names in `Health-Failing` and the operating system's own message for a failed socket operation:

| Reason | What happened |
| --- | --- |
| `the listen address is not a host and a port` | The address has no port, or more than one colon outside brackets |
| `the port is not a number from 1 to 65535` | The port is a service name, a sign, a zero or out of range |
| `the path does not start with a slash` | The route is empty or relative |
| `the route is not a valid path` | The route given to `probe.CheckSetting` names another origin, or holds an escape the parser refuses |
| `the listen address gives no valid URL` | The host makes no URL, such as a host holding a space |
| `the URL is not valid` | A URL passed to `probe.Check` does not parse, or is not an absolute `http` or `https` URL with a host, so it names no listener. It is reported before any request |
| `no URLs to probe` | `probe.Check` was called with no URL. It is the one line written with no name in front of the reason |
| `no answer within 5s` | The shared budget ran out, named as you passed it |
| `the host lookup timed out` | The name lookup got no answer in time, the resolver's own budget included |
| `the host lookup failed temporarily` | The name lookup failed and may work later |
| `the host does not resolve` | The lookup reported that the name has no address, from a resolver's answer or because the name is not valid in DNS, such as `bad..name` |
| `the host lookup failed` | The name lookup failed for another reason, such as a resolver that refused the query |
| the operating system's message for a failed socket operation | A dial, read or write on the connection failed. The text is the operating system's own, such as `connection refused`, `no route to host` or `permission denied`, so it differs by platform. A message spanning several lines is joined into one |
| `the connection failed` | A socket operation failed with an empty message, or one holding a character that is not printable, such as a control byte or a zero-width space |
| `answered 503 Service Unavailable` | The endpoint answered with a status outside 2xx |
| `answered 503 Service Unavailable: store, scan` | The same, and the answer names the parts that failed |
| `answered an invalid status code` | The status code of the final response or of a redirect was outside 100 to 599. A status of another length than three bytes, such as `20` or `2000`, is Go's own parse failure and reads as `the request failed`, while `+20` is three bytes that parse as 20 and reads here |
| `answered an informational status code` | The server sent a `1xx` response before the final response, or ended the response at `101`. [What it checks](#what-it-checks) names when a malformed one reads as `the request failed` instead |
| `redirected to another origin` | A redirect named another scheme, host or port than the URL the probe started from. The origin is compared before the hop limit, so a tenth redirect to another origin reads here |
| `the request failed` | Any other failure, such as a TLS error, an unreadable certificate store, a redirect the probe cannot follow, a response Go's own decoder rejects, or a tenth redirect within the origin |

The answering server chooses two values of the line, and each reaches it only in a fixed shape. One is the list of the parts that failed. `health.CheckHandler` writes the `Name` of up to five failing checks into the header `Health-Failing`, with the number of the other failing checks, and the probe prints it. The probe accepts only `a-z`, `0-9`, `.`, `_`, `:`, `-`, commas and spaces, at most 700 of them, and ignores any other header. It never reads the body of the answer. The other is the status code, and only a validated one reaches the line. That is three digits from 300 to 599, since a `2xx` passes and a `1xx` is refused.

A redirect with an invalid code is not followed and reads as `answered an invalid status code`, whatever its `Location` holds. A `js/wasm` build gets only the number the browser parsed, so there the probe checks the range alone. The status text comes from this process's own table of HTTP codes.

The server writes its own reason phrase on the status line, and the probe never repeats it. So a server that puts a password or an escape byte there cannot reach the health log. A valid code the table does not know reads as its digits alone, such as `answered 599`.

## What the guarantee covers

The guarantee covers the bytes the probe writes as a verdict to the writer you pass. It holds when that writer is `os.Stderr` or `log.Writer()` too, but other code can write to the same destination, and those bytes are outside it. The standard library's default logger is one such output, which the package does not own.

`net/http` writes the bytes it read on a connection with no request pending through that logger. So a service that greets a connection before it reads a request can put its own bytes there. That can happen after the check returns, from a connection the deadline abandoned. A caller whose stderr is collected points that logger elsewhere with `log.SetOutput` and leaves it there until the process exits, as the subcommand above does.

The `probe` binary does that itself. It writes its verdict, or its fixed usage text for `-h` or an argument error, and nothing else.

Tracing you switch on is outside the guarantee. `GODEBUG=netdns=2` prints the names the probe looks up. It writes straight to file descriptor 2, past the default logger. So it reaches the health log whenever Docker captures that descriptor, whatever a caller does. It is output you asked for, and the probe does not switch it off.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Every URL answered 2xx, or the binary printed its usage for `-h` |
| 1 | At least one URL failed. Each failure is a line on stderr, which `docker inspect` shows up to the 4096 bytes Docker keeps |
| 2 | The binary's usage error, such as no URL given |

## Using the package directly

`probe.CheckSetting` takes a setting name, a listen address and a route, builds the `http://` URL itself and returns 0 or 1. It writes its failure line to the writer you pass. Use it wherever a setting decides the address, so the failure names the setting instead of its value. A process exits with `os.Exit(probe.CheckSetting(os.Stderr, timeout, setting, addr, route))`. For a listener that terminates TLS, pass its `https://` URL to `probe.Check`.

`probe.Check` checks every URL within one budget, writes one line per failure to the writer you pass and returns 0 or 1. It returns 1 for zero URLs, so an empty healthcheck cannot report healthy. `probe.Run` calls `probe.Check` with stderr and exits with its result. `probe.Budget` is the 5-second default budget.

`probe.LocalURL`'s errors are fixed text that wraps no cause. So `errors.As` into `*net.AddrError` for a missing port, and into `*url.Error` for a host it refuses, no longer match. A caller that branched on those types reports the returned text instead. `probe.Check`'s failure line names the URL's position in the call, where it used to name the URL.

On a native build, a redirect to another origin used to be followed and now fails with `redirected to another origin`. Examples are a redirect from HTTP to HTTPS on the same host or to a canonical host name. Probe the final URL directly. An informational response before the final one used to be skipped and now fails there too.

Both refusals are native-build behaviour. A `js/wasm` build using the browser's Fetch API follows a redirect and consumes an informational response before Go sees the final status. Go uses its regular transport when Fetch is absent or disabled, including under Node detection. A target that is not an absolute `http` or `https` URL with a host now fails with `the URL is not valid` on every platform, before any request.
