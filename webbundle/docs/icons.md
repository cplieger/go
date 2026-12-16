# Icons, the head block and the manifest

This page covers what `Build` draws and writes from your app's brand mark and manifest fields, for a developer giving an app its tab icon, home screen icon and install identity. You commit one SVG and set three `Config` fields; `Build` writes every icon PNG, the head block in each shell and the manifest.

## The brand block

```go
webbundle.Config{
	// ...
	Brand: webbundle.Brand{Mark: "brand/mark.svg", Fill: "#3372bf"},
	ThemeColor: theme, // decoded from the JSON file ui's cp-shell-colours writes
	Manifest: webbundle.Manifest{
		Name:        "Example Library",
		ShortName:   "Library",
		Description: "Browse and search your library.",
		Shortcuts:   []webbundle.Shortcut{{Name: "Search", URL: "/search", Icon: "search"}},
	},
}
```

- `Brand.Mark` is an SVG under `Src`: one shape drawn in `currentColor`, or with no `fill` at all. Every icon is drawn from it.
- `Brand.Fill` is the opaque `#rrggbb` colour behind the mark on every opaque icon.
- `Brand.Tile`, `Brand.Maskable` and `Brand.Monochrome` are optional SVGs under `Src` that replace one generated composition each (see [Overrides](#overrides)).
- `ThemeColor` holds `@cplieger/ui`'s header and page colours in each theme. Its JSON tags match the file ui's `cp-shell-colours` writes for your seeds, so the bundle program decodes that file straight into the field.
- `Manifest` holds the app's own four manifest members (see [The manifest](#the-manifest)).

All three fields are required on every build.

## The icon set

Each composition is drawn on a square canvas of the output size. "Fit" scales the SVG's view box uniformly to the largest size inside a centred square box, so a wide or tall mark keeps its proportions and the band it leaves is `Fill`.

| Output | Sizes, px | Composition | Where it is listed |
| --- | --- | --- | --- |
| `any` | 32, 180, 192, 512 | `Fill` full-bleed, the mark fit inside a box of 70% of the side, in the ink colour | 32 as the tab's `rel="icon"`, 180 as `apple-touch-icon`, 192 and 512 in the manifest with no `purpose` |
| `maskable` | 192, 512 | `Fill` full-bleed, the mark fit inside the square inscribed in the centred circle of radius 40% (a box of 56.57% of the side, the [safe zone](https://www.w3.org/TR/appmanifest/#icon-masks)), in the ink colour | the manifest, `"purpose": "maskable"` |
| `monochrome` | 96, 192, 512 | the mark fit inside a box of 80% of the side on transparency, every pixel white with its alpha kept | 192 and 512 in the manifest, `"purpose": "monochrome"`; 96 is the notification badge |
| shortcut | 192 | the `any` composition with the shortcut's ui icon in place of the mark | the shortcut's `icons` |
| `any` as SVG | a view box of 100 | the `any` composition in vector form: a `Fill` rectangle full-bleed, then the mark's root as a nested `<svg>` in the centred 70% box, keeping its view box, with `color` set to the ink | the tab's `rel="icon"` `type="image/svg+xml"` |

- **The ink colour** is black or white, whichever has the higher [WCAG contrast ratio](https://www.w3.org/TR/WCAG21/#dfn-contrast-ratio) with `Fill`, white on a tie. It is the rule CSS [`contrast-color()`](https://drafts.csswg.org/css-color-5/#contrast-color) applies and ui's `--cp-on-brand` uses, and either choice clears 4.5:1 for any `Fill`.
- **One colour**: the mark is drawn once into an alpha mask and the ink is painted through it, so a shape with no `fill` and one in `currentColor` draw the same.
- **Opacity**: every `any`, `maskable` and shortcut PNG is opaque, so iOS never shows the 180 px `apple-touch-icon` on a black square.
- **The tab icon** is the `any` tile twice, as the 32 px PNG and as an SVG, so it reads on a light or dark tab strip in every browser: a favicon is loaded as an image, which no page colour reaches, so a bare mark in `currentColor` would draw black. In the SVG, the mark's `currentColor` is the ink, and a mark whose root sets no `fill` gains `fill="currentColor"`, so a shape with no `fill` is drawn in the ink as in the PNG. Its elements are copied in the SVG namespace with each `currentColor` written as the ink, its root's own `x`, `y`, `width`, `height`, `preserveAspectRatio` and `overflow` are dropped, so it draws past its view box as the PNG does, and a root `transform` applies inside its view box, as in the PNG. With `Brand.Tile` set, the tile is nested full-bleed over the `Fill` rectangle instead.
- **File names**: `assets/icon-any-192-<hash>.png`, `assets/icon-maskable-512-<hash>.png`, `assets/icon-monochrome-96-<hash>.png`, `assets/shortcut-search-192-<hash>.png` and `assets/icon-any-<hash>.svg`. No brand SVG ships as a file of its own. Two builds of one input with one Go, oksvg and rasterx version on one CPU architecture write the same bytes; an amd64 and an arm64 build can draw an edge pixel differently, because Go fuses floating-point multiply-adds on arm64, so each architecture's tree has its own icon and manifest hashes and `CP_BUILD` id.

`Build` writes no `apple-touch-icon` at 120, 152 or 167 px, no startup image, no `favicon.ico` (`httpserver.SPA` answers it with an empty 204), no `mask-icon`, no `msapplication-*` element or `browserconfig.xml`, no 256 or 384 px icon, and no icon listed as `"any maskable"`: art drawn for the safe zone looks small unmasked, and art drawn to the edge loses its edges under a mask.

### Overrides

- `Brand.Tile` replaces the `any` composition, in the PNGs and the tab SVG: the SVG is fit full-bleed over `Fill` and drawn as written, its `currentColor` read as the ink.
- `Brand.Maskable` replaces the `maskable` composition the same way. Keep its art inside the safe zone yourself.
- `Brand.Monochrome` replaces the silhouette: it is fit inside the same 80% box and only its alpha is kept, so its colours never reach the PNG.

An override is drawn, not shipped as a file of its own, and may hold any colour.

## The SVG rules

`Build` checks the mark, each override and each shortcut icon before it draws anything, and refuses a file that breaks one of these rules, naming the field, the file and what it found:

- It is a regular file under `Src`, ends in `.svg`, and is at most 256 KiB.
- It parses as XML whose root is `svg` in the SVG namespace, with a `viewBox` of four numbers whose width and height are positive, or, with no `viewBox`, positive unitless `width` and `height`.
- No element anywhere is `text`, `filter`, `mask`, `clipPath`, `image`, `foreignObject` or `style`, in any namespace: the drawing library does not draw them as a browser does.
- Every `href` and `xlink:href` is a same-document `#id`.
- `currentColor` is spelled exactly so. `currentcolor` or `CurrentColor` is refused, because the drawing library replaces only that spelling.
- No element is hidden: a `display` of `none`, or a `visibility` of `hidden` or `collapse`, as an attribute or as a declaration in a `style` attribute, in any case, is refused, because the drawing library draws hidden shapes and the browser does not. An editor's hidden layer is the usual source: delete the hidden shapes.
- No element sets one property both as an attribute and in its `style` attribute, such as `fill="currentColor"` beside `style="fill:none"`, because the drawing library applies them in the order they are written and a browser lets the `style` declaration win, so the PNGs and the SVG tab icon would differ. Set each property once.
- The mark alone is one colour: every `fill`, `stroke`, `color` and `stop-color`, as an attribute or as a declaration in a `style` attribute, is `currentColor` or `none`. A two-colour mark, such as a coloured tile with light strokes, is refused, because its silhouette would be one solid block. Put coloured art in `Brand.Tile` and `Brand.Maskable` instead.

A file that passes these checks and still draws nothing, with no pixel of any alpha at 192 px, fails the build after `Out` is cleared, naming the file.

## Shortcut icons

A shortcut's `Icon` names a `@cplieger/ui` icon, such as `"search"`: the file `node_modules/@cplieger/ui/icons/svg/<Icon>.svg` under `Src`. The name is lower-case letters and digits in words joined by single hyphens. A name with no file fails the build before `Out` is cleared, naming the shortcut's field and the icon. The icon ships as a file of `@cplieger/ui`, so the bundle's licence notices carry ui's and Lucide's notices. Two shortcuts with one icon share one PNG.

## The head block

`Build` puts these elements into each shell's head, in this order:

```html
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover"/>
<meta name="theme-color" media="(prefers-color-scheme: light)" content="<ThemeColor.Light.Shell>"/>
<meta name="theme-color" media="(prefers-color-scheme: dark)" content="<ThemeColor.Dark.Shell>"/>
<meta name="apple-mobile-web-app-status-bar-style" content="default"/>
<link rel="icon" href="/assets/icon-any-<hash>.svg" type="image/svg+xml"/>
<link rel="icon" href="/assets/icon-any-32-<hash>.png" sizes="32x32" type="image/png"/>
<link rel="apple-touch-icon" href="/assets/icon-any-180-<hash>.png" sizes="180x180"/>
<link rel="manifest" href="/assets/manifest-<hash>.webmanifest"/>
```

- **Placement**: the block goes right after the head's `<meta charset>` element, or first in the head when it has none. `<meta charset>` stays first, so it stays inside the first 1,024 bytes the browser reads to find the encoding. A shell with no `<head>` in its source gets the block first in the head the parser makes.
- **Before the prepaint script**: `@cplieger/ui`'s prepaint script, a blocking script in the head, rewrites the two `theme-color` metas to the theme the page shows, and a blocking script sees only the elements parsed before it. Keep the shell's prepaint `<script>` after `<meta charset>`.
- **`viewport-fit=cover`** lets the page draw under a notch in landscape; ui's frame pads its sides with the safe-area insets.
- **The status bar**: `default` gives an installed iOS app a status bar coloured by `theme-color`. `black-translucent` is never written: iPadOS from Safari 26 blurs the page under a translucent bar, and iOS keeps the value the app had when it was installed.

A shell that carries any of these elements fails the build before `Out` is cleared, naming the shell, the element and what `Build` writes it from. The check covers a `<link>` whose `rel` holds `icon`, `apple-touch-icon`, `apple-touch-icon-precomposed` or `manifest`, and a `<meta>` whose `name` is `viewport`, `theme-color` or `apple-mobile-web-app-status-bar-style`, compared ASCII case-insensitively and anywhere in the document. Drop the shell's own `<meta name="viewport">`: `Build` writes it. Any other `<meta>`, such as a `description`, is the shell's and is kept.

## The manifest

`Build` writes `assets/manifest-<hash>.webmanifest` with these members, in this order:

```json
{
  "id": "/",
  "name": "<Manifest.Name>",
  "short_name": "<Manifest.ShortName>",
  "description": "<Manifest.Description>",
  "start_url": "/",
  "scope": "/",
  "display": "standalone",
  "launch_handler": {"client_mode": "focus-existing"},
  "theme_color": "<ThemeColor.Light.Shell>",
  "background_color": "<ThemeColor.Light.Page>",
  "color_scheme_dark": {"theme_color": "<ThemeColor.Dark.Shell>", "background_color": "<ThemeColor.Dark.Page>"},
  "icons": ["any 192, any 512, maskable 192, maskable 512, monochrome 192, monochrome 512"],
  "shortcuts": [{"name": "<Shortcut.Name>", "url": "<Shortcut.URL>", "icons": [{"src": "/assets/shortcut-<icon>-192-<hash>.png", "sizes": "192x192", "type": "image/png"}]}]
}
```

Each icon is `{"src", "sizes", "type": "image/png"}`, with `"purpose"` on the maskable and monochrome ones. `shortcuts` is left out when the app has none. The manifest is written one member per line with two-space indent.

Four members are the app's:

| Field | Rule |
| --- | --- |
| `Manifest.Name` | 1 to 45 runes, shown in install dialogs |
| `Manifest.ShortName` | 1 to 12 runes, shown under the icon and in launchers, which truncate a longer one |
| `Manifest.Description` | 1 to 300 runes, shown in Chromium's install dialog |
| `Manifest.Shortcuts` | at most 3, each with a `Name` of 1 to 45 runes, a root-relative `URL` of at most 512 bytes as written, and a ui `Icon`. A raw vertical bar or caret in the URL's path is written `%7C` or `%5E`, which `httpserver.CanonicalPaths` requires; an escape, the query and the fragment are written as given |

Each text is valid UTF-8 with no control character and no white space at either end. Every other member is `Build`'s: an app cannot set `display_override`, `orientation`, `categories`, `screenshots`, `share_target`, `protocol_handlers`, `file_handlers` or any other.
