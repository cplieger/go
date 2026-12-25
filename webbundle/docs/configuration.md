# Configuration

This page lists every field of `Config` and `Entry`, for a developer writing an app's bundle program. Every path below is a slash path under `Src` unless the row says otherwise.

## Config

| Field | Default | Description |
| --- | --- | --- |
| `Src` | required | The source folder: the shells, `package.json` and `node_modules` |
| `Out` | required | The output folder your UI package embeds. `Build` clears it but its `.gitignore`, so it sits beside `Src`, never inside it, and holds no `.go` file, `.git` folder or mount point. One build writes it at a time |
| `Shells` | `["index.html"]` | The shell files at the root of `Src`. The list must hold `index.html` |
| `Entries` | none | The entries to build, 32 at most |
| `Pages` | none | Your UI package's pages as `[]Page`: the table you pass to `SPA`, each converted with `webbundle.Page(p)` |
| `APIPrefix` | required | The API's path prefix, such as `/api`, as in `httpserver.SPAConfig` |
| `PagesFile` | `pages.gen.ts` | The committed TypeScript page table. An app with no `Pages` needs none |
| `PageCorpusFile` | `pages.corpus.gen.json` | The committed page corpus. An app with no `Pages` needs none |
| `Packages` | `["@cplieger/*"]` | The npm packages a bundle may include, as `path.Match` patterns |
| `Define` | none | esbuild defines, each value a JSON value. `BUNDLE_URLS` and `CP_BUILD` are reserved |
| `Brand` | required | The app's mark, an `.svg` file every icon is drawn from, its `Fill`, and optional `Tile`, `Maskable` and `Monochrome` overrides. See [Icons, the head block and the manifest](icons.md#the-brand-block) |
| `ThemeColor` | required | `@cplieger/ui`'s header (`Shell`) and page (`Page`) colours in the `Light` and `Dark` themes, each `#rrggbb`, decoded from the JSON file ui's `cp-shell-colours` writes |
| `Manifest` | required | The app's own manifest members: `Name`, `ShortName`, `Description` and up to 3 `Shortcuts`. See [The manifest](icons.md#the-manifest) |

`Src` and `Out` may be relative to the working directory. Symbolic links in them are resolved, and the folders compared by file identity, before `Build` checks that `Out` sits beside `Src`. An entry's path may run through a symbolic link, such as a pnpm package folder, as long as its target is under `Src`. `Build` runs `httpserver.NewPageMatcher` over `Pages` and `APIPrefix`, so an empty prefix or a page at or under it fails the build.

## Entry

| Field | Default | Description |
| --- | --- | --- |
| `Name` | required | The logical name a shell uses, `/<Name>.js` or `/<Name>.css`. A lower-case letter, then lower-case letters, digits and `_`, such as `feed_worker`, so a module reads it as `BUNDLE_URLS.<Name>` |
| `Path` | required | The source file, such as `src/main.ts` |
| `Kind` | required | `Module`, `Classic` or `Style` |
| `URL` | hashed | For a classic entry, a root URL such as `/sw.js` to write it at unhashed. See [An entry at its own URL](#an-entry-at-its-own-url) |
| `Forbid` | none | Items the entry's imports may not reach |
| `Allow` | none | When set, the only items the entry's imports may reach |
| `Precache` | `false` | Marks the service worker entry, a classic entry at `URL` `/sw.js`. See [The service worker entry](#the-service-worker-entry) |

A script entry and a style entry may share a name, since one is `/app.js` and the other `/app.css`.

## Entry kinds

- `Module` is an ES module. Code that two module entries share, and every dynamic `import()`, goes into a chunk under `assets/chunks/`.
- `Classic` is a script with its own copy of everything it imports and no chunks, such as a script that sets the theme before the first paint, or the script a shared worker loads.
- `Style` is a stylesheet. Its `@import` rules are inlined in order, and the fonts and images its `url()` values name are written as hashed files. See [Stylesheets](stylesheets.md).

Classic entries build first. Every module entry then reads their URLs through the `BUNDLE_URLS` define, such as `new SharedWorker(BUNDLE_URLS.worker)` for an entry named `worker`. A classic entry read this way needs no shell to name it. The dotted read is the documented form: an entry named `feed_worker` is `BUNDLE_URLS.feed_worker`. esbuild resolves a bracket read with a quoted name, `BUNDLE_URLS["worker"]`, and an optional chain, `BUNDLE_URLS?.worker`, of a classic entry's name to the same one URL. `BUNDLE_URLS` is no object at run time, so any other read of it fails the build naming the module entry and the reads it may use: a computed key such as `BUNDLE_URLS[key]`, a whole-object read such as `Object.values(BUNDLE_URLS)`, a spread, or a name no classic entry has. A classic entry cannot read `BUNDLE_URLS` at all.

## An entry at its own URL

A classic entry with a `URL` is written at that path instead of under `assets/` with a hash, and keeps it in every build. A service worker needs one, because the browser looks for a worker's update at the URL it registered, and a hashed URL changes with every build. The scope is not the reason: a `Service-Worker-Allowed` header would let a worker under `/assets/` control `/`.

```go
webbundle.Entry{Name: "sw", Path: "src/sw.ts", Kind: webbundle.Classic, URL: "/sw.js"}
```

The URL is one file at the root ending in `.js`. Its name may differ from the entry's, though one rule still holds: a module entry reads it, or a shell names it. A module reads it as `BUNDLE_URLS.sw`, such as `navigator.serviceWorker.register(BUNDLE_URLS.sw)`, or by its URL as a quoted string, such as `register("/sw.js")`, since that URL never changes. `bundle.json` marks the entry `"stable": true`, and `SPA` serves it with `Cache-Control: no-cache`, so every load asks whether it changed.

## The service worker entry

`@cplieger/ui`'s controller registers the service worker at `/sw.js`, so every app has this entry:

```go
webbundle.Entry{Name: "sw", Path: "src/sw.ts", Kind: webbundle.Classic, URL: "/sw.js", Precache: true,
	Allow: []string{"@cplieger/ui/worker"}}
```

Its source is two statements and the declaration of `CP_BUILD`:

```ts
import { startWorker } from "@cplieger/ui/worker";
declare const CP_BUILD: import("@cplieger/ui/worker").Build;
startWorker(self, CP_BUILD);
```

After every other file of the tree is written, `Build` puts one statement defining `CP_BUILD` at the top of the entry's output, after a leading `"use strict"` directive: the build's id, the app's short name, the files to precache and the notification icons. [The output tree](output-tree.md#cp_build) lists its members. The `Allow` takes every file ui's worker reaches inside `@cplieger/ui` (see [Forbid and Allow](#forbid-and-allow)), and refuses your own files and any other package, so no DOM code reaches the worker. `Precache` is taken only on a classic entry whose `URL` is `/sw.js`, so a tree has at most one, and no shell may name it: a page loading it would run the worker's code in a window.

A build with no precache entry writes no `CP_BUILD`. `Build` allows that for a test fixture or a tool, but an app needs the entry: without it, ui's controller registers a `/sw.js` the server answers `404`, and the app has no service worker.

## Forbid and Allow

`Forbid` keeps code out of an entry that must not hold it. A shared worker's entry can forbid `@cplieger/ui` and your own `src/dom` folder, so no DOM code reaches the worker. `Allow` holds an entry to the files it names. A script that sets the theme before the first paint blocks rendering, so its entry can allow only `@cplieger/ui/theme`, and any other file it pulls in fails the build. The entry's own file never counts against either list, and neither does a file whose code the entry does not ship: an import of `@cplieger/ui/theme` that pulls in a module whose exports the script never uses stays within an `Allow` of `@cplieger/ui/theme`. [What a build refuses](checks.md#imports) says which files ship.

Both lists take the same items:

| Item | Matches |
| --- | --- |
| `@cplieger/ui`, `lit` | every file of that npm package |
| `@cplieger/ui/theme` | the file an import of `@cplieger/ui/theme` resolves to, through the package's `exports`, and every file of the same package on that file's import graph, in every installed copy of the package. A style entry resolves it as a CSS `@import` does, a script entry as an `import` statement does |
| `src/wire` | that file or folder under `Src` and everything under it, by whole path segments, so `src/wire` does not cover `src/wirelike.ts` |
| `./lit/core` | a path under `Src` whose first segment is also the name of an installed package |

An export item covers only files of its own package: a file of another package or of your app that the export's file imports is judged by its own item. So an entry allowing only `@cplieger/ui/worker` takes every file ui's worker imports, and fails on any file of your app or of another package. Forbidding an export forbids what that export's file reaches inside its package, too.

An item that exists under `Src` is a path. Any other item is a package or a file a package exports. An item that can match nothing fails the build before anything is built: an empty item or `.`, a path leaving `Src`, a path under `node_modules` (name the package instead), a package `Packages` does not match, a package file that resolves to no file or to another package's file, and a path that is also a package name, written without `./`.
