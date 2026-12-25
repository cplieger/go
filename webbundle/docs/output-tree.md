# The output tree

This page describes what `Build` writes to `Out`, for a developer serving it with `httpserver.SPA` or shipping it in an image.

## Layout

| Path | What it holds |
| --- | --- |
| `<shell>.html` | Each shell, with its logical paths replaced by hashed ones and the [head block](icons.md#the-head-block) after its `<meta charset>`, written by `html.Render`: implied tags such as `<head>` are written out, attributes are double-quoted and void elements end in `/>` |
| `<file>.js` | Each classic entry with a `URL`, such as `sw.js`, unhashed. The precache entry's opens with [`CP_BUILD`](#cp_build), after a leading `"use strict"` directive |
| `assets/<name>-<hash>.<ext>` | Each other entry's output, the fonts and images it uses, and the icon files |
| `assets/chunks/<name>-<hash>.js` | The code module entries share, and each dynamic `import()` |
| `licenses/` | The licence notices of the bundled npm packages and of the bundled files under `Src` |
| `bundle.json` | Every file above with its SHA-256, and every entry |
| `.gitignore` | Your committed file, kept byte for byte, when `Out` had one |

Every file under `assets/` carries a content hash in its name, so `SPA` can cache it for a year. A classic entry with a `URL` keeps its name in every build, so `SPA` serves it `no-cache`. Built scripts, stylesheets and their files take esbuild's hash. The icon files and `manifest.webmanifest` take the first 16 hex digits of their SHA-256. Every URL the tree writes is a root path, such as `/assets/logo-KQ3W7N2X.svg`, so a page at `/library/a` loads the same files as `/`.

## Scripts and stylesheets

The output is minified UTF-8 with no sourcemap. A sourcemap would publish your sources to anyone who reaches the port, because `SPA` serves every file in the tree.

The browser versions `Engines` returns are pinned in webbundle's source. They are the newest long-term version of an engine where its maker has one, else its newest version. In this release they are Chrome 150 (ChromeOS LTS), Firefox 153 (ESR) and Safari 27.3. For syntax one of them lacks, such as a `using` declaration for Safari, esbuild writes older syntax or fails the build naming the feature and the browser. Lowering adds no runtime code, so an API a browser lacks still fails in that browser. An app cannot set its own versions.

## bundle.json

`bundle.json` is the manifest `SPA` reads at start. It lists every file in the tree, except itself and `.gitignore`, with its SHA-256 in lowercase hex, and every entry with its logical name, kind and path. An entry with a `URL` is marked `"stable": true`, and the key is left out for the others:

```json
{
  "files": {
    "assets/app-DMFFLALO.css": "dcfc11b5ef9a11de...",
    "assets/app-XHG7BGA7.js": "8aba6dbacb27b943...",
    "assets/prepaint-FWXNCLNH.js": "0f3c41d0a6e2b7a9...",
    "index.html": "5be0c7e43f1d92a8...",
    "licenses/@cplieger/ui@1.3.0/LICENSE": "9a1e6f20c4d3b857...",
    "licenses/index.txt": "e2c4a7f9013b6d58...",
    "sw.js": "96568d665ef6b61a..."
  },
  "entries": [
    {"name": "sw", "kind": "classic", "path": "sw.js", "stable": true},
    {"name": "prepaint", "kind": "classic", "path": "assets/prepaint-FWXNCLNH.js"},
    {"name": "app", "kind": "module", "path": "assets/app-XHG7BGA7.js"},
    {"name": "app", "kind": "style", "path": "assets/app-DMFFLALO.css"}
  ]
}
```

The hashes above are cut short, and the file holds all 64 digits. Its Go types are `httpserver.Bundle` and `httpserver.BundleEntry`, so a test can read it with `httpserver.ReadBundle`. To find the built stylesheet of the entry named `app`, take the `path` of the entry whose `name` is `app` and whose `kind` is `style`.

## CP_BUILD

The [service worker entry](configuration.md#the-service-worker-entry)'s file opens with one statement, written after every other file of the tree but `bundle.json`. When esbuild opens the file with a `"use strict"` directive, as it does under a `strict` or `alwaysStrict` tsconfig, the statement follows the directive, which stays a directive only as the script's first statement:

```js
const CP_BUILD={"id":"3f9c0a71d2e84b65","name":"Reading","precache":["/assets/app-DMFFLALO.css","/assets/app-XHG7BGA7.js","/assets/icon-any-192-6b1e0f3a9c2d4e57.png"],"icon":"/assets/icon-any-192-6b1e0f3a9c2d4e57.png","badge":"/assets/icon-monochrome-96-0d4f7a2c9e1b3a68.png"};
```

| Member | What it holds |
| --- | --- |
| `id` | The first 16 hex digits of the SHA-256 of the sorted lines `<path> <SHA-256 of the file>\n`, one for every file in the tree but `bundle.json`, `.gitignore`, the worker's own file and `licenses/`. A change to any script, style, icon, the manifest or a shell gives a new id, so every new build changes the worker's bytes and the browser installs it |
| `name` | `Manifest.ShortName`, the name the worker shows for a notification it cannot read |
| `precache` | The URL of every file under `assets/`, sorted: every script, chunk, style, style file, icon and the manifest, the prepaint script included. The shells and the worker's own file are not in it |
| `icon` | The 192 px `any` icon |
| `badge` | The 96 px monochrome icon |

The `precache` list above is cut short.

The JSON escapes `<`, `>`, `&`, U+2028 and U+2029 as `\u` escapes, so the statement is a valid script whatever a value holds. `bundle.json` lists the worker's file with the SHA-256 of these rewritten bytes. `CP_BUILD` is a global the worker reads: esbuild keeps the name of an identifier the source declares but never defines.

## What each script holds

`Result.Outputs` maps every script in the tree, entries and chunks, by its path under `Out`, to an `Output`: `Packages`, the sorted npm packages whose code it holds, and `Own`, whether it holds code from a file under `Src` outside `node_modules`. A file that puts no code in a script, such as a module of types, does not count. `Own` tells a chunk built only from packages from one that also holds the app's code, though both list the same packages. An app's bundle program can read it, for example to choose which chunks a service worker caches ahead. `bundle.json` does not record it, because `SPA` has no use for it.

## Licence notices

For each npm package version whose code or files the bundle ships, `Build` copies its notice files to `licenses/<package>@<version>/` and writes one `<package> <version>` line per directory to `licenses/index.txt`, sorted:

```text
@cplieger/reactive 1.4.0
@cplieger/ui 1.3.0
```

A notice file is a regular file whose name, upper-cased, starts with `LICENSE`, `LICENCE`, `COPYING`, `NOTICE` or `THIRD_PARTY_NOTICES`. A file of a type the bundle reads, such as `license.js`, `NOTICE.css` or `license.json`, and a Go file such as `LICENSE.go`, is code and is left out. So `LICENSE.md`, `NOTICE`, `COPYING.LESSER` and `LICENSE-OFL-1.1` are copied, and `README.md` is not.

`Build` reads the package root and every folder between the root and a file whose code it ships. A package or file an entry imports but whose code esbuild drops as unused ships nothing, so its notices are not copied. A notice in such a folder covers the files beside it, so it keeps its path inside the package, such as `licenses/@cplieger/ui@1.3.0/fonts/LICENSE-atkinson-hyperlegible-next`. Only the root must hold one, and a package whose root holds none fails the build.

The version comes from the package's `package.json`. A package with no version, or a version that is not semver, fails the build. A package bundled at two versions gets two directories. Two installed copies of one version, such as pnpm's copies for two sets of peers, share a directory, and fail the build when their notices differ.

A file the manifest names from an npm package, such as a shortcut icon under `node_modules`, counts as a file of that package, so the package's notices ship with it and a package whose root holds none fails the build.

Your own files under `Src`, outside `node_modules`, follow the same folder rule. For each file whose code the bundle ships, including the icon, its committed PNGs, the manifest and the files the manifest names, `Build` copies the notice files in its folder and in every folder above it up to `Src` to `licenses/<path under Src>`. Each gets one `./<path under Src>` line in `licenses/index.txt`, sorted with the package lines:

```text
./fonts/LICENSE-monaspace
@cplieger/ui 1.3.0
```

To ship the licence of a font or a script you vendored, put its file beside it under a notice name, such as `fonts/LICENSE-monaspace`. Only a font must have one: a bundled font file under `Src` (a type `httpserver` serves as `font/`, today `.woff2`) with no notice file in its folder or a folder above it fails the build, as a package with none does, because a font licence such as the OFL requires its text with every copy.

The runtime stage of your Dockerfile copies the folder beside the notices of your Go modules:

```dockerfile
COPY --from=build /src/internal/webui/dist/licenses/ /usr/share/licenses/example-web/
```

## How a build writes the tree

`Build` checks the configuration and the icons and reads every shell first. It then removes everything in `Out` but `Out/.gitignore`, which it leaves untouched, `bundle.json` first, and writes the new tree into `Out`, `bundle.json` last. A build can end three ways short of success:

- A refusal before the clear leaves `Out` as it was, the last build's `bundle.json` included.
- A failure `Build` returns once it has cleared `Out` leaves `Out` partly written and without `bundle.json`.
- A build that is killed, or cut short by a power loss, can leave `Out` partly written, with no `bundle.json` or a partly written one.

`httpserver.SPA` reads `bundle.json` once, when it starts. Started on an `Out` without one, it answers every page `ui_unbuilt`, and started on a partly written one, it refuses to start. A server already running keeps serving the files it loaded at start. Run the build again to recover from each case.

Before it removes anything, `Build` refuses an `Out` that is the root of a volume, that overlaps `Src`, or that holds at any depth a `.go` file, a `.git` folder or gitfile, or, on Linux and macOS, a folder on another device, a mount point. Such a folder is not a tree of its own. `Out` and `Src` are compared by path and by file identity, so `Web` for `web` on a case-insensitive volume overlaps. A bind mount from the same device looks like any folder, so `Out` must hold no mount point. `Out/.gitignore` is the file the volume opens by that name: on a case-insensitive volume a `.GITIGNORE` is kept.

`Build` writes `Out` by path, as any build tool does, so `Out` and its parent must be writable only by the user running the build. Run one build per `Out` at a time: two builds into one `Out` clear and write over each other, and running the build again repairs the tree. The tree holds at most 64 MiB.
