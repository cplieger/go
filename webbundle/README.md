# webbundle

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/webbundle.svg)](https://pkg.go.dev/github.com/cplieger/go/webbundle) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=webbundle%2Fgo.mod)](https://github.com/cplieger/go/blob/main/webbundle/go.mod)

webbundle builds your single-page app's web bundle with esbuild at build time. It writes content-hashed scripts and stylesheets, the shells that name them, every icon drawn from one SVG mark, licence notices and the web app manifest this repository's `httpserver.SPA` serves.

It replaces the bundle program each app writes around esbuild's Go API. It runs from your Dockerfile's builder stage and from `go generate`, never in your app binary, and needs no Node process once your npm packages are installed. It depends on esbuild, `go/httpserver`, `golang.org/x/net` (its HTML parser reads the shells), and oksvg and rasterx (they draw the icons), and is licensed under Apache-2.0.

## Why use it

webbundle is built for a Go server that serves a TypeScript front end through `httpserver.SPA`.

- Every built file has a content-hashed name, except a classic entry you give a URL of its own, such as a service worker at `/sw.js`. Two builds of the same inputs write the same bytes on one CPU architecture; the drawn icons can differ between amd64 and arm64 ([Icons](docs/icons.md#the-icon-set)).
- Syntax newer than the pinned browser versions is lowered, or the build fails naming the feature.
- A shell with an inline script, an inline style or an event handler fails the build, so the strict Content-Security-Policy of `SPA` never blocks your page.
- An import of a package you did not allow fails the build with the chain of imports that reached it.
- Each bundled package's licence files, and those beside your own vendored files, ship in the tree; a package or a vendored font with none fails the build.
- One committed SVG mark gives every icon: the tab icon, the touch icon, and the manifest's maskable and monochrome icons, drawn at build time. Your manifest is four Go fields, and `Build` writes the rest.
- A refused build leaves `Out` as it was, and one that fails after clearing it leaves no `bundle.json`, so `SPA` started on that tree serves none of it.

Consider [Vite](https://vite.dev) if you want a dev server with hot module replacement, which webbundle does not have.

## Install

```sh
go get github.com/cplieger/go/webbundle@latest
```

## Usage

Your bundle program fills one `Config` and calls `Build`. The shells name each entry by its logical path, such as `<script type="module" src="/app.js">`, and `Build` writes the hashed path in its place.

```go
// cmd/bundle/main.go
package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"log"
	"os"
	"path/filepath"

	"github.com/cplieger/go/webbundle"

	"example.com/app/internal/webui"
)

// themeColour is the file @cplieger/ui's cp-shell-colours writes for the
// app's seeds.
//
//go:embed theme-color.gen.json
var themeColour []byte

func main() {
	pages := flag.Bool("pages", false, "write the page table and corpus, then stop")
	flag.Parse()
	if *pages {
		writePages()
		return
	}
	var theme webbundle.ThemeColor
	if err := json.Unmarshal(themeColour, &theme); err != nil {
		log.Fatal(err)
	}
	_, err := webbundle.Build(webbundle.Config{
		Src:       "web",
		Out:       "internal/webui/dist",
		Pages:     webPages(),
		APIPrefix: "/api",
		Entries: []webbundle.Entry{
			{Name: "prepaint", Path: "src/prepaint.ts", Kind: webbundle.Classic, Allow: []string{"@cplieger/ui/theme"}},
			{Name: "app", Path: "src/main.ts", Kind: webbundle.Module},
			{Name: "app", Path: "src/app.css", Kind: webbundle.Style},
			{Name: "sw", Path: "src/sw.ts", Kind: webbundle.Classic, URL: "/sw.js", Precache: true, Allow: []string{"@cplieger/ui/worker"}},
		},
		Brand:      webbundle.Brand{Mark: "brand/mark.svg", Fill: "#3372bf"},
		ThemeColor: theme,
		Manifest: webbundle.Manifest{
			Name:        "Example Library",
			ShortName:   "Library",
			Description: "Browse and search your library.",
			Shortcuts:   []webbundle.Shortcut{{Name: "Search", URL: "/search", Icon: "search"}},
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}

// webPages is the UI package's []httpserver.Page as webbundle reads it.
func webPages() []webbundle.Page {
	pages := make([]webbundle.Page, len(webui.Pages))
	for i, p := range webui.Pages {
		pages[i] = webbundle.Page(p)
	}
	return pages
}

func writePages() {
	table, err := webbundle.RenderPages(webPages(), "/api")
	if err != nil {
		log.Fatal(err)
	}
	corpus, err := webbundle.RenderPageCorpus(webPages(), "/api")
	if err != nil {
		log.Fatal(err)
	}
	for name, body := range map[string][]byte{"pages.gen.ts": table, "pages.corpus.gen.json": corpus} {
		if err := os.WriteFile(filepath.Join("web", name), body, 0o644); err != nil {
			log.Fatal(err)
		}
	}
}
```

Run both steps from `go generate` and commit the two page files. `Build` refuses a page file that no longer matches `Pages`, so the browser router and the server always agree on the pages:

```go
//go:generate go run ./cmd/bundle -pages
//go:generate go run ./cmd/bundle
```

Commit an `Out/.gitignore` that ignores everything else in the folder, so `//go:embed` compiles in a clean clone. `Build` clears `Out` but leaves that file untouched, and refuses an `Out` that holds a `.go` file, a `.git` folder or, on Linux and macOS, a folder on another device, so point `Out` at a folder of its own, not at your UI package, and mount nothing under it. Run one build per `Out` at a time, and keep `Out` and its parent writable only by you, as with any build output.

## API

- Building: `Build` with `Config`, `Brand`, `ThemeColor` (`Colours`), `Manifest` (`Shortcut`), `Entry`, `EntryKind` (`Module`, `Classic`, `Style`) and `Result` (with `Output`, what each built script holds), and `Engines` (`Engine`) for the pinned browser versions.
- Page files: `RenderPages` and `RenderPageCorpus`, which read `Page`.
- One stylesheet: `BuildStyle` (`Stylesheet`) and the `cmd/style` command.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/webbundle).

## Licence notices

`Build` copies the licence and notice files of each bundled npm package version to `licenses/<package>@<version>/`, and those beside your own bundled files under `Src` (a vendored font's `fonts/LICENSE-monaspace`) to `licenses/<path under Src>`, and lists them in `licenses/index.txt`. A package or file an entry imports but whose code esbuild drops as unused ships nothing and gets no notice. Ship them with one line in your Dockerfile's runtime stage:

```dockerfile
COPY --from=build /src/internal/webui/dist/licenses/ /usr/share/licenses/example-web/
```

A bundled package whose root folder holds no `LICENSE`, `LICENCE`, `COPYING`, `NOTICE` or `THIRD_PARTY_NOTICES` file fails the build, because shipping its code without its licence would breach it. So does a font under `Src` with no such file in its folder or a folder above it. [The output tree](docs/output-tree.md) lists which files count.

## What a build refuses

`Build` checks the configuration, the page files, the icons and the shells before it clears `Out`, and each error names the entry, file or package at fault, by its place for a page-table or `bundle.json` refusal `httpserver` gives. It refuses a shell `SPA` would refuse, an import outside the allowed packages, a file type `SPA` does not serve, a stale page file, a brand mark that is not a single-colour SVG, and a theme colour, manifest member or service worker entry outside its rules. [What a build refuses](docs/checks.md) lists every case.

## Documentation

- [Configuration](docs/configuration.md) lists every field with its default.
- [The output tree](docs/output-tree.md) covers file names, `bundle.json`, `CP_BUILD`, the notices and how a build writes the tree.
- [Pages](docs/pages.md) covers the page table and the page corpus.
- [Icons, the head block and the manifest](docs/icons.md) covers the icon files, the elements `Build` puts in each shell's head and the web app manifest.
- [Stylesheets](docs/stylesheets.md) covers style entries, their fonts and images, and `cmd/style`.
- [What a build refuses](docs/checks.md) lists every refusal.
- [Upgrading](docs/migrating.md) lists, newest first, what each breaking release asks you to change.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
