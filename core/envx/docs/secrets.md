# Secrets

This page describes how envx reads a secret and how the read fails, for a developer wiring a credential into an app. [Behavior contract](behavior.md) has the other getters and the log events.

## Which variable supplies the secret

`Secret` follows the Docker secrets convention, and this paragraph describes a call without `FileOnly()`. When `KEY_FILE` is present in the environment, even empty, the secret comes from the file that variable names, or the call fails, whatever `KEY` holds. Otherwise it returns `KEY`, or a `*MissingError` when `KEY` is unset too.

A `KEY` set to the empty string is `ErrBlankSecret`, not absence. Compose sets `AUTH_TOKEN: ${UNSET}` to the empty string when `UNSET` is undefined. An app that reads absence as "feature off" would then start with it off. envx reads `KEY` and then `KEY_FILE`, once each, before it opens anything.

[Log events](behavior.md#log-events) says when envx logs that a `KEY` present beside `KEY_FILE` was ignored.

The value comes back as a [`masked.Secret`](https://github.com/cplieger/go/tree/main/core/masked), never a `string`, so no `fmt` verb, `slog` handler or `encoding/json` shows it. Hold the `masked.Secret` and call `Reveal()` only where the value is sent, such as in an `Authorization` header. Every error path returns the zero `Secret`, so handle the error before the value. Only a `*MissingError` means the secret is absent, with `SecretSourceNone` from `SecretWithSource`. A zero `Secret` also comes back for a blank `KEY_FILE` or an unreadable file, so `IsZero()` alone never means absent.

## Secret files

- If the call reaches path validation, a `KEY_FILE` that is empty or only whitespace returns `ErrBlankSecretFilePath`, and no file is opened. Compose writes an empty value for an unset variable it interpolates, so `AUTH_TOKEN_FILE: ${TOKEN_PATH}` with `TOKEN_PATH` unset reaches the app as a blank `AUTH_TOKEN_FILE`. Reading `KEY` instead would start the app on a value the operator did not choose, or with no secret at all. That matters where a missing secret means an open endpoint.
- The file is opened once, without waiting for a writer, then checked and read through that handle, so replacing the path cannot redirect the read. The content is returned only after the file closes cleanly, so a failed close returns an error and no secret.
- Only a regular file is read. A link is followed, as Kubernetes mounts a secret, and every check is made on the file it leads to. A FIFO, a directory and a device are refused at once as unreadable, so a FIFO with no writer cannot hang startup. The folders on the way to the file must be writable only by trusted users. These open rules are the default opener's. An injected `Source.Open` owns its own link and FIFO handling.
- The largest file accepted is `MaxSecretFileBytes`, 1 MiB, and the read takes one byte more to see an overrun. A file that grows past the cap during the read is refused rather than cut short.
- After the type and size checks and before any byte is read, envx checks who can reach the file with filesafe's [`ReachOf`](https://pkg.go.dev/github.com/cplieger/go/core/filesafe#ReachOf), on the handle it reads. A file that only its owner, or a user or group its mode or access-control list admits, can reach is read with no log line. A file everybody can reach is read with one `envx.secret.file_reachable` warning. Its `reason` is the reach in filesafe's words, or `reach unproven` when envx cannot tell, as on a network share that keeps no file modes, or for an injected opener's file that is not an `*os.File`. Its `detail` names the two commands that close the file, with the user ID the app runs as.
- A 0644 file reads `file reachable by group bits, other bits` on a filesystem that keeps no access-control list, and names the list's classes, such as `owning group` and `everyone`, on one that does. [Owner-only files](#owner-only-files) refuses such a file instead.
- The path must already be clean and must have no `..` component, a rule from [pathinside](https://github.com/cplieger/go/tree/main/core/pathinside). Two dots inside a name, as in `/run/secrets/key..v2`, are allowed.
- A blank secret returns `ErrBlankSecret`, from either channel. A secret is blank when it is empty or when every character in it has Unicode's `White_Space` or `Default_Ignorable_Code_Point` property. White space covers spaces, tabs and line endings. Default-ignorable characters are those a renderer may ignore, such as a byte-order mark, a zero-width space, a variation selector or a Hangul filler.

  A character with neither property makes the secret non-blank. NUL is one, and so is U+0600 ARABIC NUMBER SIGN, a format character Unicode leaves out of `Default_Ignorable_Code_Point`.
- A secret that is not blank keeps its blank characters, so a caller's own check on edge whitespace still sees them. `KEY` comes back exactly as set. The file's content comes back with at most one trailing line ending removed, `\n` or `\r\n`. That is because `echo` or an editor writes one after the value.
- Edge spaces, tabs, non-breaking spaces and a second trailing newline are part of the secret and stay. So a secret that itself ends in a newline is written to the file with a second one. A secret that ends in a lone `\r` is written with no line ending after it, or with a full `\r\n`. A `\n` alone after it would make one `\r\n` that is removed whole. Written so, a credential gets the same answer from either channel.
- Errors name variables, never the file path or the secret value. That holds for `Error()`, every `fmt` verb, `slog` output and every error `errors.Unwrap` or `errors.As` reaches. It holds given an injected opener's errno values are genuine reason codes, as below.

  An operator can set `KEY_FILE` to the secret itself by mistake, and a path in the error would then put the secret in the log. For a refused open, stat, read or close, the message names the step and the reasons envx keeps. The message names `unrecognized reason` when envx keeps none.

## Errors

Each error ends with its fix, naming the variables the operator changes and only the ones the read accepts:

| Failure | Error value | Message |
| --- | --- | --- |
| Neither variable set | `*MissingError` | `required environment variable is missing: KEY; set KEY or KEY_FILE` |
| `KEY_FILE` set to a blank path | `ErrBlankSecretFilePath` | `secret KEY from KEY_FILE: secret file path is blank; set KEY_FILE to the secret file's path, or unset it to use KEY` |
| Unclean path | `ErrSecretFilePathRejected` | `secret KEY from KEY_FILE: secret file path rejected (must be clean and contain no ".." path component); set KEY_FILE to a clean path` |
| Open, stat, read or close refused, or not a regular file | `ErrSecretFileUnreadable` | `secret KEY from KEY_FILE: secret file could not be read: open: permission denied; point KEY_FILE at a readable regular file` |
| A FIFO, a directory or a device | `ErrSecretFileUnreadable` | `secret KEY from KEY_FILE: secret file could not be read: not a regular file; point KEY_FILE at a readable regular file` |
| A link that leads nowhere | `ErrSecretFileUnreadable` | `secret KEY from KEY_FILE: secret file could not be read: it is a link, and "/etc/letsencrypt/archive" on its way is not there; mount or restore it` |
| Not private, under `OwnerOnlyFile()` | `ErrSecretFileNotPrivate` | `secret KEY from KEY_FILE: secret file is not private (file reachable by group bits, other bits); make the file owned by the app's user and reachable by no one else` |
| Over the cap | `ErrSecretFileTooLarge` | `secret KEY from KEY_FILE: secret file exceeds the 1048576 byte limit; point KEY_FILE at the secret's own file` |
| Grew past the cap | `ErrSecretFileGrew` | `secret KEY from KEY_FILE: secret file grew past the 1048576 byte limit during read; point KEY_FILE at a file nothing is writing to` |
| Blank file | `ErrBlankSecret` | `secret KEY from KEY_FILE: secret file is blank (empty or only white space and default-ignorable characters); point KEY_FILE at a file holding the secret` |
| Empty or blank `KEY`, `KEY_FILE` unset | `ErrBlankSecret` | `secret KEY: secret is blank (empty or only white space and default-ignorable characters); set KEY to the secret, or KEY_FILE to its file's path` |

So an app logs or returns the error as it is, with no remediation text of its own. Each error value is matched with `errors.Is`, and a `*MissingError` with `errors.As`, so a caller can report why the secret failed without matching error text.

`ErrSecretFileUnreadable` keeps the operating system's reason reachable with `errors.Is`. That reason is the first `syscall.Errno` in the failed call's error, and each of `fs.ErrNotExist`, `fs.ErrPermission`, `fs.ErrExist`, `fs.ErrInvalid`, `fs.ErrClosed` and `os.ErrDeadlineExceeded` it matches. Nothing else of that error is kept, not its text, its fields or its type. So `errors.As` finds no `*fs.PathError` and no other error type an injected opener returned.

What stays observable is the class, the standard reasons and each `syscall.Errno` value as it was returned. `errors.As` finds the `Errno`, and one the platform does not name shows as its number in the message. An injected opener must therefore return genuine reason codes, never one derived from the path or the content. For a FIFO, a directory or a device the message reads `not a regular file`, with no mode bits.

`SecretWithSource` also returns the channel that answered, `SecretSourceFile`, `SecretSourceEnv` or `SecretSourceNone`, on the error paths too.

## Optional secrets

`OptionalSecret(key)` returns `(masked.Secret, bool, error)` for a secret a deployment may leave out. `KEY` and `KEY_FILE` both unset is `(zero, false, nil)`. That is the only absence. Every other outcome is `Secret`'s, with `true` on success. So a `KEY_FILE` naming a missing or unreadable file is still an error, and a blank secret is `ErrBlankSecret`.

A blank `KEY_FILE` and an empty `KEY` with `KEY_FILE` unset are errors here, as in every read of a secret value, while envx's other getters read an empty variable as unset. [Errors](#errors) lists them. Compose sets `AUTH_PASSWORD_FILE: ${UNSET}` to the empty string when `UNSET` is undefined, and reading that as absent would start the app with the secret's feature turned off, such as authentication. `FileOnly()` reads the same absence, and [`FileOnly`](https://pkg.go.dev/github.com/cplieger/go/core/envx#FileOnly) gives the order of its checks. To leave the secret out, unset both variables.

## File-only secrets

`Secret` and `OptionalSecret` and their `Source` forms take options after the key. `FileOnly()` reads the secret from `KEY_FILE` alone, for a secret that must not sit in the environment, where `docker inspect` and every child process see it:

```go
key, err := envx.Secret(envx.K("GITHUB_APP_PRIVATE_KEY"), envx.FileOnly())
```

[`FileOnly`](https://pkg.go.dev/github.com/cplieger/go/core/envx#FileOnly) gives the order of its checks and what each case returns. Its messages:

- A non-empty `KEY`: `secret from KEY_FILE: KEY is set, but this secret is read from KEY_FILE only; unset KEY and use KEY_FILE`.
- Both variables unset, from `Secret`: `required environment variable is missing: KEY_FILE; set KEY_FILE`.
- An empty `KEY` beside an unset `KEY_FILE`: `secret from KEY_FILE: KEY is set but empty, and this secret is read from KEY_FILE only; unset KEY and use KEY_FILE`.
- Every other error names `KEY_FILE` alone. Its message opens `secret from KEY_FILE:`, and a blank `KEY_FILE`'s fix drops `or unset it to use KEY`.

The zero `SecretOption` changes nothing.

## Owner-only files

`OwnerOnlyFile()` is for an app that runs code of other users, such as a job runner. `Secret` and `OptionalSecret` and their `Source` forms take it. `SecretWithSource` takes none. It refuses a file that is not private with `ErrSecretFileNotPrivate` before any byte is read, and logs no `envx.secret.file_reachable` warning for it.

Such a file is one another user owns, one other users or a group can reach by mode bits or access-control list, or one whose reach envx cannot prove. It judges only a file, so pass `FileOnly()` too, or the secret can come from `KEY`:

```go
key, err := envx.Secret(envx.K("RUNNER_SIGNING_KEY"), envx.FileOnly(), envx.OwnerOnlyFile())
```

Keep every folder on the way to the key unwritable by the users whose code the app runs. `OwnerOnlyFile()` refuses a file such a user swaps in, since that user owns it. Another private file of the app passes, renamed into place or behind a link, because it keeps its owner and mode.

## Kubernetes and Docker secrets

A Docker secret is a regular file under `/run/secrets`, so `KEY_FILE` can name it and envx reads it under the [Secret files](#secret-files) rules. Swarm mounts it root-owned and 0444 unless the secret's `uid` and `mode` say otherwise, so an app logs the warning until the secret's `mode` closes it to everybody, such as 0440 with the app's group. Compose ignores `uid` and `mode` for a secret whose source is a file, which keeps the host file's owner and mode. Set those on the host.

A Kubernetes Secret volume's key is a link through `..data`, and `KEY_FILE` can name it. Kubernetes changes the link when the Secret is rotated. envx reads the file once, so restart the container after a rotation. A `subPath` mount does not follow a rotation.

`SecretFilePath` returns the path `KEY_FILE` names, for an app that reads the file itself, such as on every use to follow a rotated secret. It applies the blank and path checks above with the same error values, opens nothing, and returns `("", false, nil)` when `KEY_FILE` is absent. It reads `KEY_FILE` alone, so its errors name `KEY_FILE` alone, as a file-only read's do.
