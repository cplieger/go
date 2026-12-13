// Package webbundle builds a single-page app's web bundle with esbuild, at
// build time: the tree httpserver.SPA serves.
//
// An app's bundle command fills one [Config] and calls [Build]. It runs from
// the Dockerfile's builder stage and from go generate, never in the app
// binary. Build writes every built file as assets/<name>-<hash>.<ext> (a
// Classic entry with a URL at that root path instead), each shell at the
// tree's root with its logical script and stylesheet paths replaced by the
// built ones, the licence notices of every bundled npm package and own file
// under licenses/, and bundle.json, the manifest listing every written file
// with its SHA-256 and every entry with its logical name, kind and path.
// Build also draws the icon set from Config.Brand, writes the web app
// manifest from Config.Manifest and Config.ThemeColor, and puts the head
// block (the viewport and theme-color metas and the icon and manifest
// links) in every shell. The Precache entry, the service worker, opens with
// CP_BUILD: the build's id, the app's short name, the files to precache and
// the notification icons.
// Build clears Out, but its .gitignore, before it writes; a build that fails
// after that leaves Out without bundle.json, which httpserver.SPA needs. Two
// builds of the same inputs write the same bytes on one CPU architecture;
// the drawn icons can differ between amd64 and arm64 (docs/icons.md).
//
// [RenderPages] and [RenderPageCorpus] give the bytes of the TypeScript page
// table and the page corpus go generate commits; Build refuses either file
// when it is stale. [BuildStyle] returns one stylesheet built exactly as a
// Style entry is, for a test that compares CSS with the built bundle.
package webbundle
