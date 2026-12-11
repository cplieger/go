// Package imagecache serves an upstream's images from the app's own origin,
// checked and kept in a bounded on-disk cache.
//
// The app supplies a [Fetch] that calls its upstream client with its own
// credential, and checks a request's id against its library before calling
// [Cache.Serve]. The package makes no HTTP request and holds no credential.
//
// An image is kept only when its declared type is image/jpeg, image/png,
// image/gif or image/webp, equals what [net/http.DetectContentType] sniffs
// from its bytes, and its size is 1 byte to Options.MaxImage; SVG is never
// kept. Options.MaxBytes bounds the files on disk, evicting the images fetched
// longest ago, and [New] rebuilds the cache from its directory. Call
// [Cache.Shutdown] from the server's teardown. The module's docs/imagecache.md
// covers eviction, restarts, orphans and the fetch budget.
package imagecache
