# Upgrading

This page is for a developer who comes from the single modules, and lists what changed for core as a whole. Each package lists its own changes in its `docs/migrating.md`.

## The small modules are one module, core

`envx`, `errcode`, `filesafe`, `jsonx`, `keylock`, `masked`, `pathinside`, `ratelimit`, `sealed`, `secretscan`, `slogx`, `systembin`, `textsafe`, `urlform` and `xmlx` lie in `github.com/cplieger/go/core` now. The single modules get no new version.

What they do is the same, with these exceptions:

- `textsafe` is its version 2: your secrets are the last argument of every function that gives back text ([steps](../textsafe/docs/migrating.md)).
- `filesafe` no longer has `EnsurePrivateDir`, `EnsureDataDir` and what belonged to them ([steps](../filesafe/docs/migrating.md)).
- `errcode.Spec` has one field more, `RetryAfter`. A literal without field names needs it at the end.

Do this in one change:

1. Bring `envx` to version 3, and `jsonx` and `sealed` to version 2, if you use an older one. core holds no older version of them.
2. Take the newest version of every other library of this repository that you use. A `masked.Secret` of the old module does not fit where the one of core is expected, so all of them have to stand on core.
3. Run `go get github.com/cplieger/go/core@latest`.
4. Change the import paths. A version at the end goes:

   ```sh
   grep -rlE 'cplieger/go/(envx|errcode|filesafe|jsonx|keylock|masked|pathinside|ratelimit|sealed|secretscan|slogx|systembin|textsafe|urlform|xmlx)' --include='*.go' . |
     xargs sed -Ei 's#"github.com/cplieger/go/(envx|errcode|filesafe|jsonx|keylock|masked|pathinside|ratelimit|sealed|secretscan|slogx|systembin|textsafe|urlform|xmlx)(/v[0-9]+)?(["/])#"github.com/cplieger/go/core/\1\3#'
   ```

5. Run `gofmt -w` on the files that changed, because the new paths sort differently.
6. Run `go mod tidy`. None of the single modules may be left in `go.mod`, not as `// indirect` either. When one is, `go mod why -m` names the library that still needs it.
