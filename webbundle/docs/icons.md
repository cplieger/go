# Icons

This page covers the icon files and the web app manifest `Build` writes from your committed icon SVG and PNGs, for a developer giving an app its favicon and home screen icon.

## What Build writes

Set `Config.Icon` to the app's icon, an `.svg` file under `Src`, and `Config.IconPNGs` to the PNGs you export from it and commit under `Src`. `IconPNGs` is keyed by `IconPNG{Purpose, Size}`, and `Build` needs these PNGs, each a square of its size:

| Purpose | Sizes | Where it goes |
| --- | --- | --- |
| `PurposeAny` | 32, 180, 192 and 512 px | 32 px for the browser tab, 180 px for `apple-touch-icon`, 192 and 512 px for the manifest. Required with `Icon` |
| `PurposeMaskable` | 192 and 512 px | The manifest only, listed as `maskable`. Optional; it needs `Manifest` |
| `PurposeMonochrome` | 192 and 512 px | The manifest only, listed as `monochrome`. Optional; it needs `Manifest` |

```go
webbundle.Config{
	// ...
	Icon: "brand/icon.svg",
	IconPNGs: map[webbundle.IconPNG]string{
		{Purpose: webbundle.PurposeAny, Size: 32}:       "brand/icon-32.png",
		{Purpose: webbundle.PurposeAny, Size: 180}:      "brand/icon-180.png",
		{Purpose: webbundle.PurposeAny, Size: 192}:      "brand/icon-192.png",
		{Purpose: webbundle.PurposeAny, Size: 512}:      "brand/icon-512.png",
		{Purpose: webbundle.PurposeMaskable, Size: 192}: "brand/maskable-192.png",
		{Purpose: webbundle.PurposeMaskable, Size: 512}: "brand/maskable-512.png",
	},
	Manifest: "manifest.json",
}
```

`Build` writes these files under `assets/`, each with a content hash in its name and listed in `bundle.json`:

- the SVG itself, as it is in `Src`
- each PNG, as it is in `Src`, named after its file, such as `assets/icon-32-17bfe12faa092c13.png`
- with `Config.Manifest`, `manifest.webmanifest`, and the files its `src` members name

A file name may hold any character a URL reads otherwise, such as `#` or `%`: each URL `Build` writes escapes it, so `brand/mark#dark-32.png` is linked as `/assets/mark%23dark-32-<hash>.png`.

It then appends these elements to each shell's head element, so they are written right before `</head>`:

```html
<link rel="icon" href="/assets/icon-84ec58577e86f6b6.svg" type="image/svg+xml"/>
<link rel="icon" href="/assets/icon-32-17bfe12faa092c13.png" sizes="32x32" type="image/png"/>
<link rel="apple-touch-icon" href="/assets/icon-180-2fb7d3acde97a5c4.png"/>
<link rel="manifest" href="/assets/manifest-9d84059a25eb421c.webmanifest"/>
```

A shell that already carries an `icon`, `apple-touch-icon` or `manifest` link fails the build. With no `Icon`, no link is added, and `SPA` answers `/favicon.ico` with an empty 204.

## The manifest

`Config.Manifest` names your manifest, a JSON file under `Src` holding every member but `icons`:

```json
{
  "name": "Example",
  "short_name": "Example",
  "start_url": "/",
  "scope": "/",
  "display": "standalone",
  "theme_color": "#1d4ed8",
  "background_color": "#ffffff",
  "shortcuts": [
    {"name": "Library", "url": "/library", "icons": [{"src": "icons/library.png", "sizes": "96x96", "type": "image/png"}]}
  ]
}
```

`Build` passes every member through, so a new member needs no new webbundle release. It writes `icons` itself, and replaces each `src` member, at any depth, with the served URL of that file written as a hashed asset. A `src` is the path of an image file under `Src` from the manifest's folder, as a browser resolves it from the manifest's URL. The manifest above, with the `IconPNGs` of the example above, is written as:

```json
{
  "background_color": "#ffffff",
  "display": "standalone",
  "icons": [
    {"sizes": "192x192", "src": "/assets/icon-192-b94dbe2a375f68a2.png", "type": "image/png"},
    {"sizes": "512x512", "src": "/assets/icon-512-1a88ae90e125883d.png", "type": "image/png"},
    {"purpose": "maskable", "sizes": "192x192", "src": "/assets/maskable-192-ad7f663711a8f9c0.png", "type": "image/png"},
    {"purpose": "maskable", "sizes": "512x512", "src": "/assets/maskable-512-f2fd495ad549f315.png", "type": "image/png"}
  ],
  "name": "Example",
  "scope": "/",
  "short_name": "Example",
  "shortcuts": [
    {"icons": [{"sizes": "96x96", "src": "/assets/library-9c61ea8739f4a0dd.png", "type": "image/png"}], "name": "Library", "url": "/library"}
  ],
  "start_url": "/",
  "theme_color": "#1d4ed8"
}
```

The members come out sorted by name, indented one per line. `Build` checks the members it knows:

- `name` is a string that is not blank.
- `theme_color` and `background_color`, when present, are `#rrggbb` colours.
- `id`, `start_url`, `scope`, each shortcut's `url` and `share_target.action` are root-relative URLs, such as `/library?view=grid`, with no dot segment.
- All of them but `id` lie inside the scope, as the [manifest spec](https://www.w3.org/TR/appmanifest/#dfn-within-scope) defines it: the scope's path is a prefix of theirs. The scope is the `scope` member or, with none, the folder of `start_url`. With neither, the scope is the folder of the page the app is installed from, and `Build` checks only that each URL is root-relative.

## Maskable and monochrome icons

An installed app's launcher may crop its icon to a circle or another shape. Commit `PurposeMaskable` PNGs drawn for that mask, with the art inside the central circle the [manifest spec](https://www.w3.org/TR/appmanifest/#icon-masks) calls the safe zone. A platform that consumes `monochrome` icons fills each one with a single colour of its choosing and keeps only its alpha ([purpose member](https://www.w3.org/TR/appmanifest/#purpose-member)): commit `PurposeMonochrome` PNGs drawn in one colour on transparency. A fully opaque full-colour icon renders there as a solid block of that colour.

The manifest lists the `PurposeAny` icons with no purpose, then the maskable ones, then the monochrome ones. It never lists one icon with two purposes, such as `"any maskable"`: art drawn for the safe zone looks small unmasked, and art drawn to the edge loses its edges under a mask. Without a purpose's PNGs, the manifest lists no icon of that purpose. The shells never link a maskable or monochrome icon.
