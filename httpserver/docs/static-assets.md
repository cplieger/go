# Static assets and CSP hashes

This page is for a developer serving an embedded web UI from a Go binary. It covers `StaticHandler`, its content types, its cache policy and entity-tags, and the helpers that hash inline scripts and styles for a Content-Security-Policy.

## StaticHandler

`StaticHandler(fsys, opts...)` serves a static tree from an `embed.FS` or any other `fs.FS`. An `embed.FS` reports a zero modification time, so a bare `http.FileServer` never revalidates its files.

The handler walks the tree once, when you build it. For each file it computes a SHA-256 content-hash ETag and a gzip copy at the best compression level, and it keeps the gzip copy only when it is smaller. Already-compressed formats such as woff2 and png, and tiny files, therefore stay uncompressed.

It serves a known asset with its content type, its ETag, the cache policy's `Cache-Control` and `Vary: Accept-Encoding`. A directory path such as `/docs/` is its `index.html` and carries that file's headers. A matching `If-None-Match` gets a 304. A client that accepts gzip on a `GET` or `HEAD` without a `Range` header gets the gzip copy. That copy has its own ETag, the identity tag plus `-gz`, and its own 304 handling. Anything else, including `Range` requests, unknown paths and 404s, falls through to the plain `http.FileServer`.

The error is non-nil when walking `fsys` fails or `WithStaticETags` is refused. A malformed embed is a build problem, so abort startup on it.

## Content types

Every file answers its `Content-Type` from one fixed table, keyed by extension, which `SPA` uses too. `ContentTypes()` returns a copy of it, for a bundler that must refuse an extension outside it.

| Extension | Content type |
| --- | --- |
| `.html` | `text/html; charset=utf-8` |
| `.js`, `.mjs` | `text/javascript; charset=utf-8` (RFC 9239) |
| `.css` | `text/css; charset=utf-8` |
| `.json` | `application/json` |
| `.webmanifest` | `application/manifest+json` |
| `.svg` | `image/svg+xml` |
| `.png`, `.jpg` and `.jpeg`, `.gif`, `.webp`, `.avif` | `image/png`, `image/jpeg`, `image/gif`, `image/webp`, `image/avif` |
| `.ico` | `image/vnd.microsoft.icon` |
| `.woff2`, `.woff` | `font/woff2`, `font/woff` |
| `.mp4`, `.webm` | `video/mp4`, `video/webm` |
| `.pdf` | `application/pdf` |
| `.txt` | `text/plain; charset=utf-8` |
| `.wasm` | `application/wasm` |

A file with any other extension answers `application/octet-stream`. The table never reads `mime.TypeByExtension`, which consults the host's registry and can answer `application/javascript` for `.js` on Windows, and never sniffs the body, which could answer `text/html` for a stray file.

From Go 1.27, `net/http` answers 404 instead of 301 where `http.FileServer` would redirect a path whose escaped form holds `%2F`, such as `/sub%2Fdir` or `/sub%2Findex.html`. `StaticHandler` inherits this. Serving a file through an escaped slash, as in `/sub%2Fdir/leaf.txt`, still answers 200. Behind the gates or [`CanonicalPaths`](requests-and-responses.md#canonicalpaths), a path holding `%2F` never reaches `StaticHandler`: it is answered 400 `non_canonical_path`.

## Cache policy

`WithStaticCacheControl(fn)` sets the `Cache-Control` value per asset. `fn` receives the normalized asset path and returns the header value, or an empty string to leave the header out.

The default is `no-cache` for every asset. With a content-hash ETag, revalidation is a cheap 304.

## Your own entity-tags

`WithStaticETags(tags)` gives each file its ETag by its path in the tree, with no leading slash, such as `assets/app-3f2a.js`. Use it when a build step already hashed every file, as a bundle manifest does. With it, `StaticHandler` hashes no file at start.

- A named file answers its tag, and its gzip copy the tag plus `-gz`.
- A file the map does not name is served with its content type only: no ETag, no `Cache-Control`, no `Vary` and no gzip copy.
- Each tag must be a quoted strong entity-tag, such as `"3f2a"` (RFC 9110 section 8.8.3). A malformed tag, or a path that names no file in the tree, is an error naming the entry by its place among the map's paths in sorted order, counted from 1, never its path or its tag.
- A nil map names no file.

The gzip and revalidation behaviour is not configurable.

## Inline script hashes

`InlineScriptHashes(html)` returns one CSP source token, `'sha256-<base64>'`, for each inline `<script>` element in a page, an `<svg>` `<script>` included. It reads the page through `html.Parse` from `golang.org/x/net/html`, as `CheckShell` does, and hashes each script's text as a browser hashes it, so a NUL byte is hashed as U+FFFD. It skips every script a browser never checks against the policy:

- a `<script>` with a `src` attribute, or an `<svg>` `<script>` with `href`, because `'self'` covers it
- a data block, whose `type` is not a script type, such as `application/json` or `text/template`
- a `<script>` the end of the page closed, which never runs

It returns nil for a page `CheckShell` refuses because `html.Parse` cannot read all of it: one nested deeper than 512 elements, or one holding a `<template>` inside an `<svg>` or `<math>` integration point such as `<foreignObject>` (a `<template>` in svg markup itself is read as usual). It also returns nil for a page past the check's own limit: more than 16 `<template` spellings after the first `<svg` or `<math` in its bytes, comments and attribute values included (see [the SPA policy](spa.md#the-content-security-policy)). Without those hashes the policy blocks every inline script on the page.

It extracts hashes from a page your app controls. It is not an HTML sanitizer.

Put the tokens into your own policy string and pass it with `WithCSP`:

```go
hashes := httpserver.InlineScriptHashes(indexHTML)
if len(hashes) == 0 {
	return errors.New("index.html has no inline script")
}
csp := "default-src 'self'; script-src 'self' " + strings.Join(hashes, " ")
mw := httpserver.SecurityHeaders(httpserver.WithCSP(csp))
```

If your page is known to carry inline scripts, treat an empty result as a malformed build and fail startup. Never fall back to `'unsafe-inline'`.

## Inline style hashes

`InlineStyleHashes(html)` does the same for inline `<style>` elements, so `style-src` can be hash-pinned instead of using `'unsafe-inline'`. The usual case is a loading overlay whose CSS must paint before the external stylesheet arrives.

It reads the page the same way, an `<svg>` `<style>` included. It has no rule to skip external sources, because a `<style>` element always carries its content inline. A `<style>` the end of the page closed is hashed, because a browser applies it. It returns nil for the same pages `InlineScriptHashes` does.

A `style-src` hash does not cover inline style attributes, `style="..."`. Those are governed by `style-src-attr` and need `'unsafe-hashes'`. An app whose markup or renderer sets style attributes cannot drop `'unsafe-inline'` on these tokens alone. A renderer that sets styles through CSSOM properties writes no attribute, so it is unaffected.
