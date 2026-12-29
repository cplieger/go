# Non-goals

This page explains why envx leaves out each feature in the README's unsupported list, for a developer who expected one of them. They are deliberate choices, and none of them is planned.

## Struct tags and reflection-based loading

envx is a getter library, not a config framework. An app builds its config struct from explicit calls, so every default and every key name can be found with a text search.

## Loading `.env` files

The container runtime, such as compose or Kubernetes, sets the environment. A second loader would raise the question of which source wins, and no app using envx needs one.

## Float, slice and map getters

No app using envx reads these types from the environment. A getter is added when a real app needs it.

## Prefix namespacing

A helper such as `WithPrefix("APP_")` saves a few characters per call and makes key names harder to find. Without it, every key name appears in the code exactly as the operator writes it, or, for a `KeyOf` key, its prefix does.

## Panic on a missing variable

envx has no `MustX` variants. `Require` returns an error, so startup can report every missing variable at once instead of stopping at the first. A value never causes a panic. The panics of envx's own are the key name check below and the zero `Key`. An injected `Source` whose `Lookup` breaks `os.LookupEnv`'s contract panics too, and a panic in an app callback is raised again as envx's own fixed text naming the callback.

## Accepting malformed key names

A name outside `[A-Za-z_][A-Za-z0-9_]*` panics in `K`, usually when the package loads. See [`Key`](https://pkg.go.dev/github.com/cplieger/go/core/envx#Key) for where key names come from. The panic turns a typo into a failure that happens every time. A warning instead would let a mistyped key read as unset forever and return a default nobody chose.
