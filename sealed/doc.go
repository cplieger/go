// Package sealed keeps an app's key file and seals short values under the
// keys it holds, with AES-256-GCM.
//
// A [KeyFile] is the file at a path the app chooses. It holds a current key
// and, between [RunRotateKey] and [RetireKey], the previous one. Its
// [Sealer] seals under the current key and opens under either, and reports
// which one opened a value, so the caller can seal a stored value again.
// Every value is bound to a [Purpose], and a Sealer derives keys for other
// uses by a [Label]: [Sealer.Derive] and [Sealer.MAC].
//
// A KeyFile holding a key holds the file's lease until [KeyFile.Close]. Its
// keys change only through [RunRotateKey], run with the app stopped, and
// [RetireKey], from the running app (docs/rotation.md). A process that only
// opens values while the app holds the file reads it with
// [OpenKeyFileReadOnly], whose [Opener] seals nothing.
//
// A failed file operation answers an error that errors.As reaches an
// [*Error] in: its message names the file it concerns, never its path. Log
// the setting that named the key file beside it; the lock file and the
// rotation directory sit at fixed paths beside it (docs/key-file.md). A refusal of the key file's
// state, such as [ErrNoKey], is the sentinel alone.
//
// A key file call logs only warnings: one sealed.file.reachable line for
// each key file, key directory or rotation file that others can reach, and
// the warnings of the filesafe calls it makes. They go to the logger
// [WithLogger] passes, or to slog.Default() without one.
//
// The formats of the key file and of sealed values are in docs/format.md.
package sealed
