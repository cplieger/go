# Requests and responses

This page is for a developer writing handlers on httpserver. It covers the JSON writers, the error envelope, body limits and decoding, method checks and the path `http.ServeMux` will route.

## JSON responses

- `JSONHeaders(w)` sets `Content-Type: application/json` and `X-Content-Type-Options: nosniff`.
- `WriteJSON(w, v)` writes `v` with status 200.
- `WriteJSONStatus(w, status, v)` sets the headers, writes the status and encodes `v`. An encode failure is logged at `Warn` and not returned.
- `OK(w)` writes 200 with `{"ok":true}`.

## Errors

`WriteError(w, r, status, code, msg)` writes an `ErrorResponse`. It is safe to call with a nil `r`. It is `WriteErrorBody(w, status, NewErrorResponse(r, code, msg))`, the two pieces [an envelope of your own](#an-envelope-of-your-own) builds on.

`ErrorResponse` has four fields, `Code`, `Message`, `Remediation` and `RequestID`, and every one is always present:

```json
{"code":"bad_request","message":"invalid payload","remediation":"Fix the request as the message describes, then resend it.","request_id":"0f6c..."}
```

- `code` is the machine-readable token a client branches on.
- `message` is the human sentence the caller passed.
- `remediation` is the code's default from `CodeSpecs()`, or the empty string for a code outside it, such as your app's own.
- `request_id` is the id `Logging` gave the request, so a client can match a failure to the access log. When the context has none, `WriteError` makes a fresh one, so the field is never empty. It also sets the `X-Request-ID` response header to the same id when the response has none.

`WriteError` sets `Content-Type` and keeps every other header the caller set, such as `Allow` or `Retry-After`. Every error body the library writes goes through it, or through an `ErrorResponder` you pass in its place.

`errcode.Code`, from [`errcode`](https://pkg.go.dev/github.com/cplieger/go/errcode), is the type of the `code` field. It is a separate type from the human message, so a typed `errcode.Code` variable and a `string` message cannot be swapped by mistake; two untyped string literals still compile in either order, because Go assigns an untyped constant to both parameters. A code uses only lowercase letters, digits and `_`, as in `host_not_allowed`, and has at least one of them. `errcode` owns that grammar, so every service that answers a code agrees on which tokens are codes.

A code that breaks that grammar, the empty code included, is neither sent nor repaired, and it never panics. The encoder sends `InvalidErrorCode`, `invalid_error_code`, in its place and logs the bad code once per process, because this runs on an error path for every request.

`ErrorResponder` is the signature of `WriteError`: `func(w, r, status, code, msg)`. `WriteError` is its default. Every middleware that writes an error body takes one through an option or an argument, and so do `SPA`, `OutagePage`, `NotFound`, `MethodNotAllowed`, `RequireMethod`, `MuxRefusals`, `CrossOrigin` and `ListenOps`. Nil means `WriteError`. Your app's catalog can then write its own remediation, and an endpoint that does not speak JSON can render its error on its own content type. `DecodeBody` writes through `WriteError` itself.

### An envelope of your own

`NewErrorResponse(r, code, msg)` returns the envelope `WriteError` would write: the code checked against the grammar, its `CodeSpecs()` remediation, and the request id from `r`'s context, else a fresh one. `WriteErrorBody(w, status, body)` writes it, sets `Content-Type`, and sets `X-Request-ID` to the body's own `request_id` when the response has none, so the header and the body never carry two different ids. Replace `Remediation` between the two calls to answer with your own advice:

```go
resp := httpserver.NewErrorResponse(r, "host_not_allowed", "this host name is not served")
resp.Remediation = "Open the app at its configured address."
httpserver.WriteErrorBody(w, http.StatusForbidden, resp)
```

Build the envelope with `NewErrorResponse` and change at most its `Message` or `Remediation`. `WriteErrorBody` writes the body it is given as it is, so an `ErrorResponse{…}` literal goes out with its code unchecked and no request id filled.

`body` is an `ErrorBody`: an `ErrorResponse`, or a struct of yours that embeds one by value as its first field. The embedder's own fields are written after the four standard keys, in one flat object:

```go
httpserver.WriteErrorBody(w, http.StatusConflict, struct {
	httpserver.ErrorResponse
	Dependents []string `json:"dependents"`
}{httpserver.NewErrorResponse(r, "has_dependents", "the item is still in use"), []string{"a", "b"}})
```

```json
{"code":"has_dependents","message":"the item is still in use","remediation":"","request_id":"0f6c...","dependents":["a","b"]}
```

The remediation is empty here because `has_dependents` is the app's own code, outside `CodeSpecs()`; set it as above.

### The package's codes

`CodeSpecs()` returns every code a writer in this package answers, each as an `errcode.Spec`: the `Status` it is answered with, the default `Remediation`, and `NoEffect`, which is true when the refused request changed nothing, so resending it is safe. The map is a copy, so a caller can add its own codes to it.

| Code | Status | `NoEffect` | Answered by |
| --- | --- | --- | --- |
| `internal_error` | 500 | no | `Recoverer`, with the message `internal error` |
| `not_found` | 404 | yes | `NotFound`, `SPA`, `OutagePage`, the ops listener |
| `method_not_allowed` | 405 | no | `MethodNotAllowed`, `RequireMethod`, `SPA`, `OutagePage`, the ops listener; the helpers run inside a handler that may already have acted |
| `bad_request` | 400 | no | `DecodeBody`, inside a handler that may already have acted |
| `loopback_only` | 403 | yes | `LoopbackOnly` |
| `too_many_auth_failures` | 429 | yes | `FailedAuthRateLimit`, `FailureLimiter.Middleware` |
| `rate_limited` | 429 | yes | `RateLimiter`, `KeyedRateLimiter` |
| `host_not_allowed` | 403 | yes | `HostPolicy`, the ops listener, the gates |
| `timeout` | 503 | no | `RouteTimeout`, whose handler may still commit after the 503 |
| `ui_unbuilt` | 503 | no | `SPA` with no bundle |
| `cross_origin_refused` | 403 | yes | `CrossOrigin`, the gates |
| `precondition_failed` | 412 | yes | `SPA`, `OutagePage`, for an `If-Match` the file does not hold |
| `auth_https_required` | 403 | yes | the gates |
| `forwarded_proto_required` | 400 | yes | the gates |
| `non_canonical_path` | 400 | yes | `CanonicalPaths`, the gates |

`invalid_error_code` is not in the map, because no writer in the package passes a malformed code.

`PreRouteCodes()` returns the codes the whole-listener gates write before any handler runs: `host_not_allowed`, `loopback_only`, `non_canonical_path`, `auth_https_required`, `forwarded_proto_required` and `cross_origin_refused`. They are what `HTTPSGate`, `HTTPGate`, `HostPolicy`, the ops listener's host check, `LoopbackOnly` and `CanonicalPaths` answer at their defaults, the gates' cross-origin check included. Which of them a request can meet depends on the request and the listener: `cross_origin_refused` answers only a write, and `auth_https_required` only plain HTTP. A wire layer declares the whole list on every route it serves behind these gates. A code set with `WithLoopbackError` is your own and not listed, and neither is a code written inside a handler, such as `MethodNotAllowed`'s, or by middleware you mount on some routes only, such as `RateLimiter`. The slice is a copy.

`HostRefusalSpecs(setting)` returns `host_not_allowed` in the same shape, with the remediation that names the app's host setting, `Add this request's host name to ALLOWED_HOSTS, or use a host name it lists.`, for a catalog that writes the refusal itself. A `HostPolicy` from `ParseHostSetting`, and the ops listener with `HostsSetting`, answer that sentence when they write the refusal through `WriteError`.

`httpservertest.CheckCodeSpecs(t, dir, specs)` holds a package's spec map to its source. It type-checks the package in `dir`, reading the non-test files `go build` selects for the running platform and its imports through `go list -export`, so the package must compile and the `go` command must be on `PATH`, as it is under `go test`. It fails naming each code written but missing from `specs` and each key nothing writes. A code is any constant expression of string value: a literal, a constant of this package or another, a concatenation or a conversion. It is written when it is passed as an `errcode.Code` argument of `WriteError` or `NewErrorResponse`, of a function or method the package declares, or of a func value such as an `ErrorResponder`, or when it fills an `errcode.Code` field of any struct literal, such as `httpserver.ErrorResponse` or another library's error type, or is listed in an `errcode.Code` slice or array that a struct field holds. The exception is an `errcode.Field` literal. Its `Code`, one of errcode's shared field codes or a code of the app's own error row, travels inside an envelope's `fields`, so the check does not count it as written. An own-row code a field carries counts only where the package also writes it as an envelope's code. Another package's functions do not count, so registering a code in a catalog is not answering it, and neither does a map key or a slice no struct holds, since an app's own spec map or code list would otherwise count as writing every code it holds. A code held in a variable is counted where its constant enters. A constant passed to any function or method the package declares that takes an `errcode.Code` counts as written, a predicate or log helper included, so pass such a helper a variable or type its parameter as a plain string.

It also holds each written code's status to its `errcode.Spec.Status`, since a code is answered with one status. For each call that writes a constant code, the status is the argument for the callee's `int` parameter right before the `errcode.Code` parameter, as in `WriteError(w, r, status, code, msg)` and any wrapper shaped like it. When that status is a constant too and differs from the spec's `Status`, the check fails naming the file and line, so writing one code at two statuses fails, as does writing a code whose spec gives no status. A status held in a variable, a callee shaped otherwise and a code set in a struct literal are not status-checked.

The `errcode.Code` and httpserver types it looks for are the ones your test binary links, so a code reaching `dir` through another major of either module is a different type and is not seen as written. The failure for a key no writer answers names that cause as well, since such a code looks exactly like a code nothing writes.

httpserver's own test runs it over the package with `CodeSpecs()`, and a library with its own codes runs it over its own directory.

## Request bodies

`MaxJSONBody` is the default body cap, 1 MiB.

`LimitBody(w, r, maxBytes)` wraps the body in `http.MaxBytesReader`. A read past the cap fails with a `*http.MaxBytesError`, which you test with `errors.AsType`, and nothing is written, so the status is yours. Detect an over-limit body on the read error, never on the close.

`LimitBody` also asks `net/http` to close the connection instead of reading the rest of an oversized body. It reaches the server's own writer through the `Unwrap` chain, so this is best effort. A middleware that does not unwrap blocks it, and so does `RouteTimeout`, whose buffering writer cannot be unwrapped, or a writer `net/http` did not make, such as an `httptest.ResponseRecorder`. The read still fails in each case, which is why the read error is the signal to act on. Apart from this, `net/http` closes the connection anyway when more than 256 KiB of the body is left unread.

| Function | Cap | On failure |
| --- | --- | --- |
| `DecodeBody(w, r, v, errMsg)` | `MaxJSONBody` | writes 400 with `errMsg` and returns false |
| `DecodeJSONInto(w, r, v, maxBytes)` | `maxBytes` | writes nothing and returns the error |

Each decodes a single JSON value with [`jsonx.Unmarshal`](https://pkg.go.dev/github.com/cplieger/go/jsonx/v2#Unmarshal). A number decoded into an `any` is a `json.Number`. A body that passes replaces the value you pass a pointer to, so set defaults after the call, not before. A refused body leaves that value untouched. For a body that may be absent, use `DecodeJSONInto`, check for a `*DecodeRefusalError` first (below), then treat `errors.Is(err, io.EOF)` as the absent case, which an empty or whitespace-only body returns, and so does a body of only `null` decoded into a struct or a pointer to one. A `null` inside the body decodes as `encoding/json` decodes it, and a top-level `null` into a map, a slice or an `any` decodes to its zero value.

`encoding/json` would replace invalid UTF-8 and lone surrogates with U+FFFD and hand the handler text the client never sent, so these helpers refuse such a body, along with the others in this table. `DecodeJSONInto` returns each refusal as a `*DecodeRefusalError`. Read it with `errors.AsType[*httpserver.DecodeRefusalError](err)` and switch on `Reason()`, whose `String()` is a snake_case name for a log field. `Offset()` is the refusal's byte offset in the body as it was sent, or -1 where it has none.

| The body holds | `Reason()` | `Offset()` |
| --- | --- | --- |
| Invalid UTF-8 in a string, or an escaped lone surrogate such as `"\ud800"` (RFC 8259 §8.1, §8.2) | `DecodeInvalidText` | the string's opening quote |
| A repeated object member, as jsonx judges a repeat for the type it decodes into (below) | `DecodeRepeatedMember` | the repeated name's opening quote |
| An object member that names no field of the struct it decodes into, at any depth | `DecodeUnknownMember` | the name's opening quote |
| More than 100,000 array elements and object members, counted across the whole body | `DecodeOverLimit` | where the bound was crossed |
| Objects and arrays nested more than 64 deep | `DecodeOverLimit` | where the bound was crossed |
| Anything but whitespace after the value | `DecodeTrailingData` | the first byte after the value that is not whitespace |
| Anything else that is not JSON | `DecodeMalformed` | where the last complete token ends, at or before the fault |
| A value its Go type refuses: a JSON kind that does not fit, a number past the type's range, or an error from the type's own decode method, such as `UnmarshalJSON`, `UnmarshalJSONFrom` or `UnmarshalText` | `DecodeValueRefused` | the byte after the refused token where the decoder placed it (for an object or an array, its opening bracket), else -1 |

Check for a `*DecodeRefusalError` before the other errors. For `DecodeValueRefused`, `Unwrap` returns `encoding/json`'s own error, such as a `*json.UnmarshalTypeError`, or the one your decode method returned, and that error can itself match `io.EOF`, `*http.MaxBytesError` or a jsonx value. It can also quote the body, so keep it out of answers and logs. A `v` that is not a non-nil pointer is `DecodeNoDestination`, a bug in the calling code rather than in the body. The refusal's own text is httpserver's fixed text for the reason, with the offset where there is one, and holds no byte of the body at any `fmt` verb. Apart from an error your own decode method returned, no jsonx value or type matches it, so your code reads it the same whichever jsonx major it pins. A new reason can come with a release, so keep a `default` arm that logs `String()`.

A Unicode noncharacter, such as U+FFFE or U+FDD0, is valid Unicode that `encoding/json` writes as it is, so these helpers decode it as sent, raw or escaped, in a member name or a value. A field whose stored text must hold no noncharacter checks that itself.

A repeated key is judged by the type it decodes into. Into a struct, keys that differ only in case are a repeat, because `encoding/json` matches struct fields without regard to case. Into a `map[string]T`, only an exact repeat counts, so `http_proxy` and `HTTP_PROXY` stay two keys. A map with numeric keys refuses two spellings of one number, such as `"1"` and `"01"`, and inside a type that decodes itself, such as `json.RawMessage`, names that differ only in case are a repeat too. A member is matched to a struct field as `encoding/json` matches it, by its exact name and then without regard to case, so `{"NAME":"a"}` fills a field named `name`; promoted fields of embedded structs count. A `map` or `any` destination has no unknown members, and neither does a type with its own `UnmarshalJSON`, such as `json.RawMessage`. A `DecodeUnknownMember` refusal names no member, so you can log it as it is. A value of the wrong type for its field is `DecodeValueRefused`, with encoding/json's `*json.UnmarshalTypeError` inside.

`DecodeJSONInto` is the mechanism behind `DecodeBody`, for an app with its own error envelope or a cap per endpoint. It returns `io.EOF` for an absent body, a `*http.MaxBytesError` for an oversized one, the read error when the body cannot be read, and a `*DecodeRefusalError` for a body it refuses. Map the result to your own status and envelope, for example 400 for a refusal, 500 for `DecodeNoDestination`, 413 for the size error, and a failed request rather than a refused body for a read error. A document whose structure is larger than these bounds allow needs its own decode: call `LimitBody`, read the body, and call `jsonx.Unmarshal` with raised `jsonx.Limits`.

### Files that are sent in

`MultipartParts(w, r, limits)` reads a `multipart/form-data` request part by part, as the parts arrive. It keeps none of them, in memory or on the disk, so a large file goes straight to where you write it:

```go
limits := httpserver.MultipartLimits{Fields: []string{"files"}, MaxBytes: 256 << 20, MaxParts: 25}
for part, err := range httpserver.MultipartParts(w, r, limits) {
	if err == nil {
		err = save(part) // reads part to its end
	}
	if err != nil {
		refuse(w, r, err)
		return
	}
}
```

| `MultipartLimits` | Bounds | Default |
| --- | --- | --- |
| `MaxBytes` | the whole body | 32 MiB |
| `MaxParts` | files and form values together | 1000 |
| `Fields` | the form names a part may have | any name |
| `StallTimeout` | how long the client may send nothing | one minute |

The time counts only while a read waits for the client. A slow connection and a slow disk pass, and a client that falls silent does not. From the first read on it takes the place of the server's `ReadTimeout`.

The headers of one part are held in memory while it is read, at most 10 MB of them. A form value that a file needs, such as the folder it goes to, has to stand before the file in the form, since the parts come in that order.

A refusal is a `*MultipartError`, from the sequence or from a part's `Read`. Take it with `errors.AsType[*httpserver.MultipartError](err)` and answer by its `Reason`. Look at it before you look at the request's context, which has ended after a stall on HTTP/1 although the client still gets your answer:

| `Reason` | The upload | A fitting status |
| --- | --- | --- |
| `MultipartNotMultipart` | is no multipart request with a boundary, or was read before | 400 |
| `MultipartTooLarge` | is over `MaxBytes`, what follows the last part included | 413 |
| `MultipartTooManyParts` | has one part more than `MaxParts` | 400 |
| `MultipartUnexpectedField` | has a part whose name is not in `Fields` | 400 |
| `MultipartStalled` | sent nothing for `StallTimeout` | 408 |
| `MultipartCutOff` | lost its connection | none, since nobody is there to read it |
| `MultipartMalformed` | breaks the format | 400 |

A body that ends inside a part, without a closing boundary, gives `io.ErrUnexpectedEOF` from that part's `Read`. Answer it with 400 too. No text of these errors holds anything the client sent.

An upload whose `Content-Length` is over `MaxBytes` is refused before its first part. Every other refusal can come after parts you have saved already, so remove them if a part of an upload is of no use to you.

Which file names are allowed is yours to decide. `part.FileName()` returns the last element of the client's path, so `../a.png` reads as `a.png`. To refuse such a name instead, read it from `part.Header`. Write the file with [`filesafe.WriteReaderInRoot`](https://pkg.go.dev/github.com/cplieger/go/filesafe#WriteReaderInRoot), which stays inside one folder.

## Methods

- `MuxRefusals(mux, errs)` serves your `http.ServeMux` and answers its own refusals in your app's form: `not_found` where no route fits, and `method_not_allowed` with the `Allow` header the mux worked out. Without it, `ServeMux` answers both as plain text. Your routes, the mux's redirects and a `*` request go through untouched.
- `RequireMethod(w, r, errs, method)` writes a 405 through `errs` and returns false when `r.Method` differs.
- `MethodNotAllowed(errs, allowed...)` is a handler that writes the 405 for every request, for a route that permits several methods. The `Allow` header names the whole set, such as `GET, POST`. Register it without a method beside the routes that name theirs, where a mux with a `/` route would hand the wrong method to that one: `mux.Handle("/healthz", httpserver.MethodNotAllowed(errs, http.MethodGet, http.MethodHead))`.
- `SetAllow(w, allowed...)` sets only the `Allow` header, for an `OPTIONS` responder or any other place outside a 405.

RFC 9110 makes `Allow` mandatory on a 405, as a comma-separated list. The value is your set joined with `", "`. Entries are kept as written, because a method token is case-sensitive. Blank entries are dropped and exact duplicates collapse. An empty set renders the empty value, which the RFC defines as "this resource allows no methods".

`HEAD` is never implied by `GET`. `http.ServeMux` serves `HEAD` from a `GET` pattern, so a route whose `GET` has a side effect registers `HEAD` separately to reject it and does not advertise it. Pass `http.MethodHead` when the route really serves it.

## Conditional requests

`IfMatchFails(h, etag)` reports whether a request's `If-Match` states a condition that `etag`, a strong entity-tag such as `"v3"`, fails (RFC 9110 section 13.1.1): the field lists neither that tag, by strong comparison, nor `*` alone. A request with no `If-Match` fails nothing. Answer 412 when it returns true.

`IfNoneMatch(h, etag)` reports whether `If-None-Match` is `*` alone or lists `etag` by weak comparison (section 13.1.2), the case where a `GET` answers 304. There `etag` may be strong or weak, such as `W/"v3"`.

Both read every field line as one list and keep a comma inside a quoted tag. `SPA`, `OutagePage`, `StaticHandler` and `imagecache` use them, so an API library that answers conditional requests calls the same two functions.

## Canonical request path

`CanonicalRequestPath(p)` returns the path `http.ServeMux` will route `p` as, and whether `p` already is that path. The cleaning is `path.Clean` with a non-root trailing slash put back, which is `net/http`'s own `cleanPath`.

`ServeMux` cleans the escaped path before it picks a pattern, and answers 307 when the result differs. No registered route can intercept that redirect. A browser follows it without the user noticing.

A machine sender that does not follow redirects sees it differently. To `curl -fsS` without `-L`, a 307 is success, so the caller exits 0 having never reached the handler. Nothing is recorded, no job runs, and nothing says the URL was malformed. [`CanonicalPaths`](#canonicalpaths) refuses the non-canonical spelling for every route instead.

The verdict decides whether to refuse. The cleaned path tells you whether the request cleans into the namespace you guard, as `//beat/api` does.

Pass `r.URL.EscapedPath()` to reproduce the mux's decision exactly. The decoded `r.URL.Path` gives a stricter verdict, because `%2e%2e` decodes to `..`. An encoded dot segment then reads as non-canonical, while the mux draws no redirect for it. Both are legitimate, so choose on purpose.

`canonical` is the verdict of the cleaning step alone. Two other redirects are outside it. The trailing-slash redirect, from `/tree` to `/tree/` when a `/tree/` subtree is registered, fires on an already-canonical path and depends on the route table. A `CONNECT` request is not cleaned at all.

An empty `p` returns `/` and false. A `p` with no leading slash is rooted before cleaning, so it can never be canonical. The function only reads a string.

### CanonicalPaths

`CanonicalPaths(errs)` is the middleware that refuses a non-canonical path on every route, so an app writes no guard of its own. For every request but an authority-form `CONNECT`, which carries no path, it refuses a request when `CanonicalRequestPath(r.URL.EscapedPath())` reports false. That covers every spelling the cleaning redirect of `ServeMux` would rewrite and a target that is no path. It also refuses a segment holding a percent escape that decodes to `.` or `..`, such as `%2e%2e` or `.%2E`. It refuses a segment that decodes to a string holding `/` or `\` too, such as `a%2Fb`, `..%2F..%2Fx` or `a%5cb`. It judges the path as the request line spells it. When that path holds a byte Go would escape, such as `{`, `|`, `^`, `"` or a non-ASCII byte, `r.URL.EscapedPath()` does not return it: Go rebuilds the escaped path from the decoded one, where `/library/a%2Fb{` becomes `/library/a/b%7B`, and `ServeMux` routes that rebuilt path. So such a path is refused too, with or without an escape beside the byte. A raw `[` or `]` is the exception, since Go keeps the spelling and routes it as sent. A client percent-encodes the byte, as browsers do for most of them. The check reads the URL as this server parsed it, so mount it above any middleware that rewrites `r.URL`. `http.StripPrefix` keeps the spelling but hands on only the suffix to judge. Go answers `OPTIONS *` itself, before any handler. `ServeMux` matches either kind as one literal segment. `/api/sessions/%2e%2e` would reach `/api/sessions/{id}` with `id` = `..`, while a proxy or a browser resolves it as a dot segment (RFC 3986 section 5.2.4). `/files/..%2F..%2Fx` would reach `/files/{name}` with `name` = `../../x`. The answer is 400 `non_canonical_path` with the fixed message `request path is not canonical`, written through `errs` (nil means `WriteError`) and recorded as `RequestMetric.Refusal` under `Logging`. It never echoes the path, which can be as long as the request line.

So a single-segment wildcard's value, read with `r.PathValue`, is one segment: never `.` or `..`, and never holding `/` or `\`. A `{rest...}` wildcard's value spans only the request's real slashes, so `/raw/a/b/c` reaches `/raw/{rest...}` with `rest` = `a/b/c`, while `/raw/a/b%2Fc` is refused. The check decodes once, as `ServeMux` does. A double-encoded `%252F` decodes to `%2F`, which is no separator, so it passes and the handler reads `%2F`. A handler that decodes the value again owns what the second decode yields.

It refuses nothing else. An escaped alias of a canonical path, such as `/heal%74hz`, is the same URI (RFC 3986 section 6.2.2.2) and reaches its route. A check that keys a decision on the path decides after routing, on `r.Pattern`, because before routing `r.URL.EscapedPath()` spells an escaped alias such as `/heal%74hz` differently from its route.

Mount it directly below the `Host` check and above anything that matches on the path, such as a list of exempt paths, so an encoded dot cannot carry a request past that match. The gates run it themselves, so an app on the [two-port listener](listener.md) mounts none. A hand-typed non-canonical path on an SPA or static route, such as `//settings`, gets the 400 too, where `ServeMux` would have redirected to the cleaned path. No link an app emits produces one, and the 400 points at a broken link a redirect would hide. A handler behind it never writes `non_canonical_path`, so the handler's own `CodeSpecs` holds no entry for it.
