# Upgrading

This page lists, newest first, each change of envx that asks you to make an edit, and the edit, for a developer moving an app to a newer envx. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff core/<old tag>..core/<new tag> -- core/envx/docs/migrating.md` in a clone of cplieger/go. A change not listed asks nothing of you. Do the edits of every section between your version and the new one, oldest first.

## What to do stands in `detail`

The log line `envx.secret.file_reachable` has the advice in the field `detail`, where it was `fix`. If a test or a log query of yours reads `fix`, read `detail`.

## A secret file may be a link

With the default opener, envx follows a link at `KEY_FILE` and checks the file it leads to. It refused such a link before. A link that leads nowhere is still `ErrSecretFileUnreadable`, and the message names what is missing on its way.

1. On Kubernetes, `KEY_FILE` can name the mounted key itself. You can remove a `subPath` mount or an init container that only made a copy.
2. In a test that expects a refused link to a good file, expect the secret.

## A secret file only a group can reach logs nothing

`envx.secret.file_reachable` now comes only for a file everybody can reach, or whose reach envx cannot tell. It carries a new field, `fix`. A file reachable by a group or a named user, or owned by another user, is read with no log line, and `OwnerOnlyFile()` still refuses it. Make these edits:

1. In a test that expects the warning for a 0640 file, or the reason `owned by another user`, use a 0644 file.
2. In an app that passes `OwnerOnlyFile()`, make the key file owned by the app's user with mode 0600, remove access-control entries that let others read it, and keep its folder unwritable by the users whose code the app runs.

## Secret files open without following a final symlink

With the default opener, envx opens the file `KEY_FILE` names without following a symbolic link at its final component, and refuses such a link with `ErrSecretFileUnreadable` (`a symbolic link`). An injected `Source.Open` keeps its own link handling. Before reading, envx then checks who can reach the open file and, for a file everybody can reach, logs one `envx.secret.file_reachable` warning and reads it. Make these edits:

1. Point `KEY_FILE` at the file itself, not at a link to it.
2. On Kubernetes, mount the Secret's key as a regular file, with a `subPath` mount or an init container that copies it into an `emptyDir`. After a rotation of the Secret, recreate the Pods. Restarting the container is not enough.
3. Expect `envx.secret.file_reachable` for a file everybody can reach, such as a Swarm secret mounted root-owned and 0444. Make the file 0600 and owned by the app's user, or accept the warning. For a Compose secret whose source is a file, set the owner and mode on the host file.
4. In an app that runs code of other users, pass `envx.OwnerOnlyFile()` and `envx.FileOnly()` to `Secret` or `OptionalSecret`, which then refuse such a file with `ErrSecretFileNotPrivate`, and keep the key's folder unwritable by those users. `SecretWithSource` takes no option.
5. Update a test that injects `Source.Open` and counts warnings: without `OwnerOnlyFile()`, a file that is not an `*os.File` now adds one `envx.secret.file_reachable` record with the reason `reach unproven`.

## envx builds for Linux only

envx supports Linux only. Its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux. A program that must build for another system keeps its current pin. A Linux build needs no change.

## Blank secrets use Unicode properties

A secret is blank when it is empty or made only of characters Unicode marks `White_Space` or `Default_Ignorable_Code_Point`. That set now takes in the Hangul fillers, such as U+3164 HANGUL FILLER, and other characters a renderer may ignore, such as U+034F COMBINING GRAPHEME JOINER. So envx returns `ErrBlankSecret` for a secret made only of such characters, where it returned the secret. The format characters Unicode leaves out of `Default_Ignorable_Code_Point`, such as U+0600 ARABIC NUMBER SIGN, now make a secret non-blank. Make this edit:

1. Check each deployment for a secret made only of such characters, such as a Hangul filler: your app now gets `ErrBlankSecret` for it and decides whether start fails. Set the real secret on the channel the app reads: the file `KEY_FILE` names when `KEY_FILE` is set, else `KEY`. To leave an optional secret out, unset both `KEY` and `KEY_FILE`, and read it with `OptionalSecret`.

## Keys come from code

A `Key` is now made only by `envx.K` or `envx.KeyOf`. See [`Key`](https://pkg.go.dev/github.com/cplieger/go/envx/v3#Key) for what each takes and what your Go gate checks. No error, panic or log line carries a proxy parser's reason, a tolerant getter's default or a callback's panic any more. Make these edits in order:

1. Turn each typed key constant into a package variable made by `K`: `const tokenKey envx.Key = "APP_TOKEN"` becomes `var tokenKey = envx.K("APP_TOKEN")`. A key list such as `[]envx.Key{"GH_TOKEN", "GITHUB_TOKEN"}` becomes `[]envx.Key{envx.K("GH_TOKEN"), envx.K("GITHUB_TOKEN")}`.
2. Wrap each string literal or untyped string constant passed as a key in `envx.K`. `K` takes a constant only, never a typed `string` constant or a variable: `envx.String("APP_LISTEN")` becomes `envx.String(envx.K("APP_LISTEN"))`, or a package variable as in step 1. Helpers, slices and struct fields keep the `envx.Key` type.
3. Replace a key built at run time with `envx.KeyOf` and handle its error: `envx.Key("SECRET_" + strings.ToUpper(name))` becomes `envx.KeyOf("SECRET_", strings.ToUpper(name))`. `KeyOf` says which names it takes.
4. Replace `string(key)` with `key.String()`, and compare keys with keys: `miss.Key == envx.K("APP_TOKEN")`. Pass `key.String()`, not the `Key`, to a log or encoder: a JSON log handler writes a `Key` as `{}`, and `encoding/json` cannot encode a map keyed by `Key`. Key such a map by `key.String()`.
5. Expect a malformed name to panic in `K`, where the key is made, usually as the package loads, instead of at its first read.
6. Update a log query, alert or test that reads the `fallback` attribute of `envx.value.malformed`. The event now carries `key` and `reason` only.
7. Update a test or alert that matches a `Proxy` refusal's reason. Every refusal now reads `not a valid proxy setting` after the key names, whatever reason the parser declares. A caller that needs the parser's own reason calls the parser directly.
8. Update a test that expects a callback's panic to reach it unchanged. That covers an injected `Lookup`, `Open`, file or error, and a `Proxy` parser. envx now raises its own fixed text naming the callback, such as `envx: Source.Open panicked`.
9. Update a test that matches `not a regular file (mode ...)` to match `not a regular file`.

## Secrets fail closed on a set but empty variable

Previously, the secret calls read a variable set to the empty string as an absent secret. `OptionalSecret` read an empty `KEY_FILE` beside an unset or empty `KEY`, and an empty `KEY` beside an unset `KEY_FILE`, as absent. `Secret` and `SecretWithSource` answered a `*MissingError` for an empty `KEY` beside an unset `KEY_FILE`. So compose's `AUTH_PASSWORD_FILE: ${UNSET}` started an app with the secret's feature off. Only both variables unset are absent now, and a `*MissingError` from a secret call means exactly that.

A `FileOnly()` read refuses a non-empty `KEY` first and logs nothing. Otherwise an empty `KEY_FILE` is `ErrBlankSecretFilePath`, and an empty `KEY` with `KEY_FILE` unset is `ErrBlankSecret`, with or without `FileOnly()`. Since a present variable decides, the warning `envx.secret.key_ignored` is now logged once whenever `KEY` and `KEY_FILE` are both present, empty values included, before `KEY_FILE` is checked, where it was logged only when both were non-empty. Make these edits:

1. Where a deployment sets a secret's `KEY` or `KEY_FILE` to empty to leave it out, unset the variable instead: delete its compose line, or leave it out of the env file.
2. Where your app reads an optional secret through `Secret` and treats a `*MissingError` as "no secret", replace that helper with `OptionalSecret`, which answers `(zero, false, nil)` for both variables unset. Handle its error before its `ok`: `v, ok, err := envx.OptionalSecret(key); if err != nil { return err }; if !ok { /* the feature is off */ }`. Where you need the channel, keep `SecretWithSource` and its `*MissingError` check, which now means both variables unset. Where your app gives a blank secret a policy of its own, such as an opt-in empty password, match `ErrBlankSecret` for it: an empty `KEY` now reaches that branch, where it was a `*MissingError`.
3. Change a test that expects a `*MissingError` for an empty `KEY` to expect `ErrBlankSecret`.

## Optional and file-only secrets, blank values refused

envx now writes the warning that a set `KEY` was ignored for `KEY_FILE`, as the event `envx.secret.key_ignored`, and refuses a blank secret from either channel. Blank then meant empty or made only of whitespace, format characters and variation selectors. Each secret error now ends with its fix by variable name, such as `; set API_KEY or API_KEY_FILE`. New, with no edit needed: `OptionalSecret`, the `FileOnly()` option and `MaxSecretFileBytes`. Make these edits in order:

1. Rename every `envx.ErrBlankSecretFile` to `envx.ErrBlankSecret`. It also matches a blank `KEY`, and a file holding only whitespace, format characters such as a byte-order mark, or variation selectors.
2. Take three values from `SecretWithSource`, where it returned four: drop `keySet`, and delete your own warning that `KEY` was ignored for `KEY_FILE`, since envx logs it.
3. Check each deployment for a secret `KEY` set to only spaces, tabs or other characters of that blank set. Such a value now fails start with `ErrBlankSecret`, where it was returned as the secret. Set the real secret, or unset the variable where the secret is optional and read it with `OptionalSecret`.
4. Where your app reads the secret through `Secret` or `OptionalSecret` and refuses an inline `KEY` itself, because the secret must not sit in the environment, delete that check and pass `envx.FileOnly()`. [`FileOnly`](https://pkg.go.dev/github.com/cplieger/go/envx/v3#FileOnly) gives the order of its checks. Keep your own check where your policy also refuses an empty `KEY`. An app that reads `KEY_FILE` itself through `SecretFilePath` keeps its own check.
5. Change a test that matches a secret error's whole text to the new text, which ends with the fix.

## The malformed-value warning renamed

The warning of `Bool`, `Int` and `Duration` has a new message, `envx.value.malformed`, which was `envx: malformed value, using fallback`. Its fields are unchanged. Make this edit:

1. Update a log query, alert or test that matches the old message to match `envx.value.malformed`.

## The v3 module, no value in a parse error

No warning or error carries a malformed value any more, and `ParseError` is removed. Make these edits in order:

1. Change every import of `github.com/cplieger/go/envx/v2` to `github.com/cplieger/go/envx/v3`, and the `require` line in `go.mod` to match.
2. Delete every use of `envx.ParseError`. `IntStrict` and `DurationStrict` return a plain error, as `BoolStrict` does, so `errors.As` to a `*envx.ParseError` or a `*strconv.NumError` finds nothing. Log or return the error as it is. All three strict errors now read `environment variable KEY: malformed value: REASON`, with the reasons listed in [Behavior contract](behavior.md#malformed-values), so update a test or alert that matches the old text.
3. Update a log query or alert that matches the `value` or `kind` attribute of the `Bool`, `Int` or `Duration` warning. The warning now carries `key`, `reason` and `fallback`, and no value.

## Secrets fail closed, no path in an error

Secret reading now fails closed, and no error carries a secret file's path or a raw value. Make these edits in order:

1. Remove every `KEY_FILE` entry your deployment does not use. A `KEY_FILE` that is present but empty or only whitespace now fails with `ErrBlankSecretFilePath`, whatever `KEY` holds. So an unchanged deployment with an entry such as `AUTH_TOKEN_FILE: ${TOKEN_PATH}` and `TOKEN_PATH` unset no longer starts.
2. Delete every call to `IsBlankSecretFilePath`, which is removed. The secret calls refuse a blank `KEY_FILE` themselves.
3. Replace `envx.Source{Get: f}` with `envx.Source{Lookup: g}`, where `g` is `os.LookupEnv` or a map lookup such as `func(k string) (string, bool) { v, ok := m[k]; return v, ok }`. `Source` has no `Get` field.
4. Take the fourth value `SecretWithSource` returns, `keySet`, between the channel and the error. Use it in place of your own check that `KEY` was also set.
5. Decide that a secret is absent from the error, never from the value. Every error returns the zero `masked.Secret`, a blank `KEY_FILE` included, so an absent secret is a `*MissingError` (with `SecretSourceNone` from `SecretWithSource`), never `IsZero()` alone.
6. Match a secret file's operating-system failure with `errors.Is(err, fs.ErrNotExist)` or `errors.Is(err, fs.ErrPermission)`. Secret errors no longer carry the `KEY_FILE` path, and `errors.As` no longer finds an `*fs.PathError` in them. Delete any code that strips the path from the message.
7. Update a log query or alert that matches the `value` attribute of the `Bool`, `Int` or `Duration` warning. The attribute is now the value quoted as a Go string and capped at 64 bytes, where it was the raw value.
8. Read `ParseError.Value` and `ParseError.Err` instead of parsing its message. `Error()` now reads `environment variable APP_PORT: malformed value "80a": invalid syntax`, where it was `environment variable APP_PORT: strconv.Atoi: parsing "80a": invalid syntax`: the value quoted and capped at 64 bytes, then a fixed reason, never the parser's text.

New in this release, with no edit needed: `SecretFilePath`, for an app that reads a secret file itself.

## The v2 module, masked secrets

envx moves to a v2 module whose secrets are `masked.Secret` values. Make these edits:

1. Change every import of `github.com/cplieger/go/envx` to `github.com/cplieger/go/envx/v2`.
2. Hold the `masked.Secret` that `Secret` and `SecretWithSource` now return, from [masked](https://github.com/cplieger/go/tree/main/core/masked), where they returned a `string`. Keep it in your config and call `Reveal()` only where the value is sent, such as in a header or a hash. Compare two with `Equal`, since `==` on a `masked.Secret` does not compile.

Everything else carries over from v1.1.0 unchanged.
