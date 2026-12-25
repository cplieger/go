# What a build refuses

This page lists every case `Build` refuses, for a developer reading one of its errors. Each error starts with `webbundle:` and names the field, entry, shell, file or package at fault. A page-table or `bundle.json` refusal that `httpserver` gives names its entry by place, not by value: a page by its place in `Pages`, a manifest file by its place among the manifest's files in path order, and a manifest entry by its place in its entries, each counted from 1. An error may quote a value of the configuration, such as a brand path or an icon name, but never one that can carry a credential, so it never quotes an entry's or a shortcut's `URL`. A refusal under [The configuration](#the-configuration), [Pages](#pages), [Icons](#icons) or [Manifest](#manifest), or of a shell as it is read, leaves `Out` as it was, but for the draw-time failures [Icons](#icons) names. `Build` then clears `Out` and writes into it, so a later refusal leaves `Out` partly written and without `bundle.json`, which `httpserver.SPA` needs: fix the cause and build again.

## The configuration

`Build` checks these before it bundles anything:

- an empty `Src` or `Out`, a `Src` that does not exist, cannot be read or is not a folder, an `Out` that exists and is not a folder, an `Out` that is the root of a volume, an `Out` and a `Src` that overlap, by path or as one folder under two names, an `Out` holding at any depth a `.go` file, a `.git` folder or gitfile, or, on Linux and macOS, a folder on another device (a mount point), or an `Out/.gitignore` that is not a regular file
- more than 32 entries, or two entries with one logical path, such as two module entries named `app`
- an entry with no name, or a name that is not a lower-case letter followed by lower-case letters, digits and `_`, the identifier form `BUNDLE_URLS.<name>` reads
- an entry whose file is not a regular file under `Src`, or is a symbolic link to a file outside `Src`, a style entry that is not a `.css` file, a module or classic entry that is, or an unknown kind
- a `URL` on an entry that is not classic, a `URL` that is not `/<file>.js` with a file name of ASCII letters, digits, `-`, `.`, `_` and `~` not starting with `.`, or a `URL` that is, ignoring case, another entry's `URL` or logical path. The errors name the entry and the rule
- a `Forbid` or `Allow` item that can match nothing, as [Forbid and Allow](configuration.md#forbid-and-allow) lists
- `Precache` on an entry that is not classic or whose `URL` is not `/sw.js`
- a `Define` value that is not JSON, or a `Define` of `BUNDLE_URLS` or `CP_BUILD`, or under either
- `Shells` without `index.html`, a shell that is not an `.html` file at the root of `Src`, a shell listed twice, or a page whose `Shell` is not in `Shells`
- a `PagesFile` or `PageCorpusFile` outside `Src`, or a `Packages` pattern `path.Match` rejects
- the brand, theme colours and manifest fields [Icons](#icons) and [Manifest](#manifest) list

## Pages

- a page table `httpserver.NewPageMatcher` refuses, or a page named `__proto__`
- a page table or page corpus under `Src` that is missing while `Pages` is set, or differs from what `Pages` and `APIPrefix` render

Run `go generate` to write both files again. [Pages](pages.md) describes them.

## Shells

`Build` reads each shell once, with `html.Parse` from `golang.org/x/net/html`, which follows the HTML parsing rules a browser does. Only the HTML `<script>`, `<link>` and `<meta>` elements of that tree are read, and only the first two rewritten: a tag inside a comment, inside an attribute value, or inside the text of a `<title>`, `<textarea>`, `<noscript>` or `<script>` element is text, and a tag inside `<svg>` or `<math>` is an element of that markup, unless the parser returns to HTML there (an svg `<title>` or `<desc>`, or an end tag such as `</p>` that closes the foreign content). `Build` edits the tree's elements, inserts the [head block](icons.md#the-head-block) into its head, and writes the shell with `html.Render`, then parses the written shell again. It refuses a shell that `httpserver.SPA`'s Content-Security-Policy would block, that names entries wrongly, or that does not read back as written:

- what `httpserver.CheckShell` refuses, the check `SPA` runs at start: an inline `<script>` or `<style>` element, a `style` attribute, an event handler attribute such as `onclick`, which the policy blocks as it blocks an inline script, and a shell `html.Parse` cannot read whole. A `<script>` of a type that is no script, such as `text/template`, never runs and passes
- a root path ending in `.js` or `.css`, such as `/main.js`, that is no entry's logical path
- one logical path named twice in the shell
- a logical path in a tag that does not load its entry's kind: a module entry needs `<script type="module" src>`, a classic entry a `<script src>` with no type or a JavaScript one, and a style entry a `<link rel="stylesheet" href>` that is not an alternate stylesheet
- a module or style entry no shell names, or a classic entry that no shell names and no module entry reads, through `BUNDLE_URLS.<name>` or by holding the entry's served URL as a quoted string, such as a stable entry's `"/sw.js"`
- a shell that names the precache entry, since a page loading it would run the service worker's code in a window
- a shell that carries an element of the head block, anywhere in the document: a `<link>` whose `rel` holds `icon`, `apple-touch-icon`, `apple-touch-icon-precomposed` or `manifest`, which `Build` writes from `Config.Brand` and `Config.Manifest`, or a `<meta>` whose `name` is `theme-color`, which it writes from `Config.ThemeColor`, `viewport` or `apple-mobile-web-app-status-bar-style`, each compared ASCII case-insensitively
- a written shell whose `<script>`, `<link>` and `<meta>` elements, read again, are not the edited tree's, with the same attributes in the same order, or that `httpserver.CheckShell` refuses. `html.Render` does not promise that every tree reads back as itself: a `<plaintext>` start tag inside a table, which the parser moves before the table, makes every element after it text

## Imports

`Build` reads esbuild's record of every file each entry pulls in, and refuses the following. Each of these errors ends with the chain of imports from the entry to the refused file.

- a file outside `Src`, reached by an import, an `@import` or a `url()`, or through a symbolic link whose target leaves `Src`; a link that stays inside `Src`, such as a pnpm package folder linked into `node_modules/.pnpm`, is followed. This holds for every file an entry imports, used or not
- a file from an npm package that `Packages` does not match
- a file an entry's `Forbid` names, or, when the entry has an `Allow`, a file its `Allow` does not name; the items are those of [Forbid and Allow](configuration.md#forbid-and-allow), where an export item names the export's file and every file of its package that file imports

It also refuses:

- a script entry that imports CSS. The error names the build, a classic entry's or the module entries', and the CSS file it emitted
- a chunk or an asset whose name holds a `|` or `^`, such as the chunk of `import("./a|b")` or the image of `url("./a^b.svg")`. esbuild writes its URL as is in the import or `url()`, a browser sends it so, and `httpserver.CanonicalPaths` refuses it. The error names the build and the file it would be
- a module entry, or a chunk it loads, that reads `BUNDLE_URLS` other than by a classic entry's name, and a classic entry that reads `BUNDLE_URLS` at all. `BUNDLE_URLS.<name>` is the documented read, and esbuild resolves `BUNDLE_URLS["<name>"]` and `BUNDLE_URLS?.<name>` to the same one URL. A computed key, a whole-object read such as `Object.values(BUNDLE_URLS)`, a spread and a name no classic entry has fail. The error names the entry and the reads it may use

`Packages`, `Forbid` and `Allow` judge only the files whose code an entry ships: those that put a byte in the entry's built file or in a file it loads, such as a shared chunk or the chunk of a dynamic `import()`, and the fonts and images its `url()` and imports write as assets. A file the entry imports but whose code esbuild drops, such as a module whose exports go unused or one that only passes another's exports on, counts for nothing, and its notice is not copied.

## Files

- a file esbuild cannot load, such as a `url()` or an import of a `.ttf` font, named with its place in the source
- syntax a pinned browser lacks that esbuild cannot lower, named with the feature and the browser
- an entry whose built file holds no code: empty or only whitespace, such as a stylesheet of comments or a module of types, or a classic script whose files put nothing in it, which esbuild still wraps; a module entry that only loads a shared chunk is not empty
- a written file whose extension `httpserver` does not serve, outside `licenses/`
- more than 64 MiB of output
- a built tree that `httpserver.ReadBundle` refuses, such as a notice under a package folder whose name starts with a dot, which `SPA` never serves

## Licence notices

- a bundled package whose `package.json` is missing, does not parse, has no version, or has a version that is not semver
- a bundled package whose root holds no notice file; a `LICENSE.go` is code, not a notice
- two installed copies of one package version whose notice files differ
- a bundled font under `Src` with no notice file in its folder or a folder above it up to `Src`
- a notice under `Src` whose path under `licenses/` is also a package's notice, such as one in a folder named `@scope/name@1.0.0`

[The output tree](output-tree.md) describes which files are notices.

## Icons

Before `Out` is cleared, `Build` refuses:

- an empty `Brand.Mark`, or a `Brand.Mark`, `Brand.Tile`, `Brand.Maskable` or `Brand.Monochrome` that is not a regular file under `Src`, does not end in `.svg`, or is over 256 KiB
- one of those SVGs that is not XML, whose root is not `svg` in the SVG namespace, whose `viewBox` is not four numbers with a positive width and height, or that has no `viewBox` and no positive unitless `width` and `height`
- one holding a `text`, `filter`, `mask`, `clipPath`, `image`, `foreignObject` or `style` element in any namespace, an `href` or `xlink:href` that is not a same-document `#id`, or `currentColor` spelled in another case
- one with a `display` of `none`, or a `visibility` of `hidden` or `collapse`, as an attribute or a `style` declaration, in any case
- a `Brand.Mark` with a `fill`, `stroke`, `color` or `stop-color`, as an attribute or a `style` declaration, that is not `currentColor` or `none`; the error names the element, the attribute or declaration, and its value
- a shortcut `Icon` with no file `node_modules/@cplieger/ui/icons/svg/<Icon>.svg` under `Src`, or whose file breaks one of the SVG rules above but the single colour
- a `Brand.Fill` that is not `#rrggbb`
- a `ThemeColor.Light.Shell`, `ThemeColor.Light.Page`, `ThemeColor.Dark.Shell` or `ThemeColor.Dark.Page` that is not `#rrggbb`; ui's `cp-shell-colours` writes the four for the app's seeds

After `Out` is cleared, while drawing, `Build` fails on:

- a mark, override or shortcut icon that draws nothing, with no pixel of any alpha at 192 px, or a path or colour the drawing library cannot parse

[Icons, the head block and the manifest](icons.md) gives each rule's reason.

## Manifest

- a `Manifest.Name` or a shortcut `Name` that is empty or over 45 runes, a `Manifest.ShortName` empty or over 12, or a `Manifest.Description` empty or over 300
- one of those that is not valid UTF-8, holds a control character (U+0000 to U+001F, U+007F to U+009F), or starts or ends with white space
- more than 3 `Manifest.Shortcuts`
- a shortcut `URL` that is empty, is not valid UTF-8, holds a control character, is over 512 bytes as written to the manifest, is not root-relative (such as `//host`, `/\host` or `library`), holds a `%` that two hex digits do not follow, in its path, query or fragment (such as `/a?q=%zz`), or holds a dot segment in its path, encoded or not. The error names the field and the reason
- a shortcut `Icon` that is not lower-case letters and digits in words joined by single hyphens, such as `library` or `arrow-left`
