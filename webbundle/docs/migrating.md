# Upgrading

This page lists, newest first, what each breaking release of webbundle asks you to change. Do the edits of every release between your version and the new one, oldest first. To see the sections added between your tag and a newer one, run `git diff webbundle/<your tag>..webbundle/<new tag> -- webbundle/docs/migrating.md`.

## A `|` or `^` in a served path is escaped or refused

`httpserver.CanonicalPaths` refuses a request path holding a raw `|` or `^`, which a browser sends as written. `Build` now writes a shortcut URL's `|` and `^` as `%7C` and `%5E` in its path, leaving its escapes, query and fragment as given, and counts the 512-byte limit on that written form. It refuses a chunk or an asset whose name holds either character, since esbuild links it unescaped. It also refuses a shortcut URL that is not valid UTF-8 or holds a `%` that two hex digits do not follow, in its query or fragment too. No error quotes an entry's or a shortcut's URL any more: it names the field or entry and a fixed reason.

1. If `Build` fails with `whose name holds a '|' or '^'`, rename the source file it names the chunk or asset of, and its imports or `url()`s.
2. If `Build` fails with `is not valid UTF-8` or `holds a "%" that two hex digits do not follow` on a shortcut URL, write the URL in UTF-8 and write a literal `%` as `%25`.
3. Search your bundle program's tests for a match on a shortcut or entry URL error that holds the URL, such as `Shortcuts[0].URL "`, `has URL "` or `at URL "/worker.js"`, and match the field and reason instead, such as `has a URL that is not` or `has a URL that is, ignoring case,`.

## A refused source folder names its reason

`Build` and `BuildStyle` say why `Config.Src` or `Stylesheet.Src` is refused, where every refusal read `is not a directory`. A folder that does not exist reads `webbundle: Config.Src does not exist`. One that cannot be read gives the operating-system reason, such as `webbundle: Config.Src: permission denied`, and `errors.Is` matches the `fs` sentinel and the `syscall` errno. `is not a directory` now means the path is a file. A `Forbid` or `Allow` item that is a path under `Src` also fails the build when `node_modules/<its first segment>` cannot be read, naming that path and the reason, where `Build` took it as no package.

1. Search your bundle program and its tests for a match on `Src is not a directory`. Where it means a missing folder, match `Src does not exist` instead; where it means one that cannot be read, use `errors.Is` against the `fs` sentinel or `syscall` errno you need.

## `Build` and `BuildStyle` errors name no absolute path

`Build` and `BuildStyle` errors no longer hold an absolute path. A file is named by its path under `Src` or `Out`, a link leaving `Src` by its path from `Src` (`../outside.css`), and an operating-system failure by its reason alone, such as `webbundle: Config.Brand.Mark brand/mark.svg: permission denied`. `Config.Src`, `Config.Out` and `Stylesheet.Src` are named by field, without their value. `errors.As` no longer reaches an `*fs.PathError`, `*os.LinkError` or `*os.SyscallError`; `errors.Is` still matches `fs.ErrNotExist`, `fs.ErrPermission` and the `syscall` errno.

1. Search your bundle program and its tests for `errors.As` on a `Build` or `BuildStyle` error and for a match on an error's text that holds a path, such as `Config.Out "`, `is a link to /` or `open /`. Replace an `errors.As` for a `*fs.PathError` with `errors.Is` against the `fs` sentinel or `syscall` errno you need, and match a path under `Src` or `Out` instead of an absolute one.

## `Build` refuses an SVG element that sets one property as an attribute and in `style`

`Build` refuses an element of the mark, a tile, the maskable or monochrome art, or a shortcut's icon that sets one property both as an attribute and inside its `style` attribute, such as `fill="currentColor"` beside `style="fill:none"`. The PNGs and the SVG tab icon could draw such an element differently.

1. If `Build` fails with `sets <property> both as an attribute and in its style`, open the named file and element, keep the `style` declaration (the value a browser shows), and delete the matching attribute.

## The tab icon is the `any` tile in vector form

The tab's SVG icon is now the `any` tile in vector form, `assets/icon-any-<hash>.svg`, so it reads on a dark tab strip; the mark no longer ships as `assets/<mark name>-<hash>.svg`.

1. Search your app's code, tests and service worker for the mark's served file name, such as `/assets/mark-`, and drop each use: `Build` writes the tab SVG's URL into every shell's head. A test that reads the tab icon reads the `rel="icon"` `type="image/svg+xml"` link instead.

## `Build` writes the icons, the manifest and the shell head block itself

`Build` now draws every icon from one SVG mark, writes the manifest from Go fields, writes the head block into every shell and can open the service worker entry with `CP_BUILD`. `Config.Brand`, `Config.ThemeColor` and `Config.Manifest` are required on every build. `Config.Icon`, `Config.IconPNGs`, `IconPNG`, `IconPurpose`, `PurposeAny`, `PurposeMaskable` and `PurposeMonochrome` are gone, and `Config.Manifest` is a struct instead of a file name, so a bundle program that sets any of them stops compiling until these edits are done, in this order:

1. Commit a single-colour SVG mark under `Src`, `brand/mark.svg` by convention: one shape drawn in `currentColor`, or with no `fill` at all. Search for `Icon:` and `IconPNGs:` in your bundle program, and replace both with `Brand: webbundle.Brand{Mark: "brand/mark.svg", Fill: "#rrggbb"}`, where `Fill` is the opaque colour behind the mark. Add `Tile`, `Maskable` or `Monochrome` only where a generated composition looks wrong. Delete the icon PNGs `IconPNGs` named, and every use of `webbundle.IconPNG` and the `Purpose` constants: `Build` draws every PNG. [Icons, the head block and the manifest](icons.md#the-brand-block) lists each composition and the SVG rules a mark must follow.
2. Replace the manifest JSON file with `Manifest: webbundle.Manifest{Name: ..., ShortName: ..., Description: ..., Shortcuts: ...}`, copying `name`, `short_name` and `description` from the file, and giving each shortcut a `@cplieger/ui` icon name such as `"search"` instead of its `icons`. Search for `Manifest:` in your bundle program and for the file it named under `Src`, then delete the file. `Build` writes `id`, `start_url`, `scope`, `display`, `launch_handler`, `theme_color`, `background_color`, `color_scheme_dark` and `icons` itself, and no other member, so a member such as `share_target`, `orientation` or `screenshots` has no field and leaves the manifest. [The manifest](icons.md#the-manifest) lists the members and their limits.
3. Add `cp-shell-colours <seeds.css> theme-color.gen.json` from `@cplieger/ui` to your `system:sync` script, commit the file it writes, embed it in your bundle program and decode it into `Config.ThemeColor`, as the [usage example](../README.md#usage) does. A colour that is not `#rrggbb` fails the build naming the field.
4. Remove from every shell the `<meta name="viewport">`, the `<meta name="theme-color">` elements, `<meta name="apple-mobile-web-app-status-bar-style">`, and every `<link>` whose `rel` holds `icon`, `apple-touch-icon`, `apple-touch-icon-precomposed` or `manifest`. Search each file in `Config.Shells` for `name="viewport"`, `theme-color`, `status-bar-style`, `rel="icon"`, `apple-touch-icon` and `rel="manifest"`. `Build` writes them all right after `<meta charset>`, and refuses a shell that still carries one, naming the shell and the element. Keep a prepaint `<script>` after `<meta charset>`, so it sees the `theme-color` metas it rewrites. [The head block](icons.md#the-head-block) lists the elements.
5. Once your app adopts `@cplieger/ui`'s `./worker`, add its service worker entry, `webbundle.Entry{Name: "sw", Path: "src/sw.ts", Kind: webbundle.Classic, URL: "/sw.js", Precache: true, Allow: []string{"@cplieger/ui/worker"}}`, with the two-line `src/sw.ts` of [The service worker entry](configuration.md#the-service-worker-entry). Until then your app has no precache entry and its tree has no `CP_BUILD`.

`ThemeColor` holds one shell and page colour per colour scheme. Under `prefers-contrast: more`, `@cplieger/ui` draws its header darker, while the browser bar keeps the normal-contrast shell colour: this is a known limit, and `Build` writes no extra metas for it.

## An `Allow` or `Forbid` of a package export covers the files it imports

1. Read again each `Allow` or `Forbid` item that names a file a package exports, such as `@cplieger/ui/theme`: it now covers that export's file and every file of the same package that file imports, in every installed copy. An `Allow` of an export therefore takes what the export pulls in from its own package, and a `Forbid` of one refuses it. A file of another package or of your app on the way is still judged by its own item. Search your `Entries` for an `Allow` or `Forbid` item longer than its package's name, such as `@cplieger/ui/theme` or `lit/decorators.js`. [Forbid and Allow](configuration.md#forbid-and-allow) has the table.

## webbundle's page functions take `[]webbundle.Page`

webbundle now builds on `github.com/cplieger/go/httpserver/v3`, and its page table is a type of its own. `Config.Pages`, `RenderPages` and `RenderPageCorpus` take `[]webbundle.Page` instead of `[]httpserver.Page`. `webbundle.Page` has the same `Name`, `Pattern` and `Shell` fields, so one edit covers it:

1. In your bundle program, convert the UI package's `[]httpserver.Page` before you pass it to webbundle, each page with `webbundle.Page(p)`, as the README's usage example does in `webPages`. A literal page table written for webbundle alone changes `httpserver.Page{...}` to `webbundle.Page{...}`.

Your app's own `httpserver.SPA` call keeps its `[]httpserver.Page` and may stay on `httpserver/v2`; webbundle no longer ties it to a major. To move it to `httpserver/v3`, follow the major-version steps in the [httpserver upgrade guide](../../httpserver/docs/migrating.md).
