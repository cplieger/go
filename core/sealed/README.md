# sealed

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/sealed.svg)](https://pkg.go.dev/github.com/cplieger/go/core/sealed) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

sealed keeps your Go app's key file and seals its cookies, cursors and stored secrets under it with AES-256-GCM. Its key rotation tells you which stored values to seal again. It supports Linux only.

It replaces the key file and the AES-GCM code each app would otherwise write for itself. It uses the standard library and three modules of this repository, [filesafe](https://github.com/cplieger/go/tree/main/core/filesafe), [masked](https://github.com/cplieger/go/tree/main/core/masked) and [slogx](https://github.com/cplieger/go/tree/main/core/slogx), and is licensed under Apache-2.0.

## Why use it

sealed is built for Go services that keep secrets in a store or hand out cookies and page cursors. Those services must rotate their key without losing either.

- One key file per app, written atomically, asking for 0600, in a private directory. It is refused when it is a symlink, not a regular file or another user's, and a key file or directory that everybody can reach is logged as a warning, never refused.
- A rotation keeps the previous key for opening, and every open reports `current`, false for a stored value you should seal again.
- Each value is bound to a purpose you name, so it never opens for another purpose or as the other kind of value.
- Expiring values fit in a cookie, and stored values take up to 64 KiB.
- A missing key file is an answer, `ErrNoKey`, so your app can show that state instead of failing to start.

Consider [Tink](https://developers.google.com/tink) if you need several algorithms, key types or one keyset that many processes share.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

Open the key file at start, with the longest ttl the app passes to `Seal`. Create it at the first start, and hand its `Sealer` to every store:

```go
const tokenPurpose sealed.Purpose = "example/github-token"

// cfg is your app's own settings: an absolute path, and the longest ttl it seals with
keys, err := sealed.OpenKeyFile(ctx, cfg.KeyPath, sealed.WithLongestTTL(cfg.SessionTTL))
if err != nil {
	return fmt.Errorf("KEY_PATH: %w", err) // ErrUnsafeKeyFile, ErrKeyFileFormat, ErrKeyFileInUse: a key outage, never a new key
}
defer keys.Close() // last, after the stores that use its Sealer

s := keys.Sealer() // the one Sealer for the process; until a key exists, an otherwise valid call answers ErrNoKey
if s.KeyIDs().Current == "" && store.HoldsNoSealedValue() {
	if err := keys.Create(ctx); err != nil {
		return err
	}
}

v, err := s.SealAtRest(tokenPurpose, token)
payload, current, err := s.OpenAtRest(tokenPurpose, v) // !current: seal it again
```

Rotate with the `rotate-key` command, run from a host command with the app stopped, and retire the previous key from the running app's admin verb. Each store that holds sealed values gives a re-seal hook to the first and a count to the second, under one holder name:

```go
// The host command's rotate-key, with the app stopped.
func rotateKey(ctx context.Context, keys *sealed.KeyFile, args []string) int {
	in := sealed.RotateInput{KeyFile: keys, Hooks: map[string]sealed.ResealHook{"app.tokens": tokens.ResealHook()}}
	return sealed.RunRotateKey(ctx, in, args, os.Stdout, os.Stderr) // 5: run it again, it resumes
}

// The running app's admin retire-key.
func retireKey(ctx context.Context, keys *sealed.KeyFile) (sealed.RetireReport, error) {
	return sealed.RetireKey(ctx, sealed.RetireInput{
		KeyFile: keys, // opened with the same WithLongestTTL as the host command's
		Pending: map[string]sealed.PendingCount{"app.tokens": tokens.Pending},
	}) // *RetireRefusalError: its Code() and facts say which condition is unmet
}
```

The package examples on pkg.go.dev show a first start, a rotation and its retire, and a derived key, and `go test` keeps them true.

## API

- Key file: `OpenKeyFile` with `KeyFileOption`, `WithLongestTTL` and `WithLogger`, and on `KeyFile`, `Sealer`, `Create`, `LongestTTL` and `Close`.
- Why a key file cannot be used, in one word: `UnusableReason`.
- Reading the key file from a second process: `OpenKeyFileReadOnly`, which takes `WithLogger` too, and on `Opener`, `Open`, `OpenExpiring`, `OpenAtRest` and `KeyIDs`.
- Key changes: `RunRotateKey` with `RotateInput`, and `RetireKey` with `RetireInput`, `RetireReport`, `RetireRefusalError` and `HolderCount`.
- Re-seal hooks: `ResealHook`, `ResealInput`, `ResealPending` and `PendingCount`.
- Sealers: `New` and `NewEphemeral`, and on `Sealer`, `Seal`, `Open`, `OpenExpiring`, which also says when the value ends, `SealAtRest`, `OpenAtRest` and `KeyIDs`, with the `Purpose` and `KeyIDs` types.
- Derived keys: `Derive`, `MAC` and `VerifyMAC` on `Sealer`, by `Label`.
- Sizes: `MaxPayload`, `MaxAtRestPayload`, `ExpiringLen` and `AtRestLen`.
- Key-file errors: `Error`, with its `Class` and `File`.
- Errors for `errors.Is`: `ErrNoKey`, `ErrInvalid`, `ErrExpired`, `ErrTooLarge`, `ErrShortTTL`, `ErrLongTTL`, `ErrKeyExists`, `ErrKeyFileChanged`, `ErrNotDurable`, `ErrKeyFileInUse`, `ErrKeyFileFormat` and `ErrUnsafeKeyFile`. For the key changes: `ErrMisuse`, `ErrUnopenable`, `ErrRotationUnknown`, `ErrRetireUnfinished`, `ErrCopyMismatch`, `ErrResealIncomplete`, `ErrNoRotation`, `ErrRotationIncomplete`, `ErrRetireWait` and `ErrValuesPending`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/sealed).

## The key file

Put the key file in a directory only your app's user can enter, and pass its absolute path. `Create` makes that directory, one level, asking for 0700, and needs its parent to be readable by the app's user. An open never makes the key file or a directory. A key file or directory that everybody can reach still opens, with one `sealed.file.reachable` warning for each on the logger `WithLogger` passes, or on `slog.Default` without it.

One process holds the key file at a time, from `OpenKeyFile` to `Close`, through a lease on a lock file beside it. A second one waits until its context ends, then gets `ErrKeyFileInUse`. So `rotate-key` holds the key file while the app is stopped, and `RetireKey` runs in the serving process. Close the `KeyFile` last at shutdown.

A second process that only opens values uses `OpenKeyFileReadOnly`. It takes no lease, writes nothing and cannot seal, as [The key file](docs/key-file.md#a-second-process-that-only-opens-values) explains.

Copy the key file to a protected backup after `Create`. `rotate-key` and `RetireKey` keep their own checked copies in a rotation directory beside the key file. Keep an off-host copy of each while an archive needs its keys. Restore one only while the app is stopped, in the steps [Durability and backups](docs/durability.md) gives. Losing every copy of a key loses every value sealed under it, exports included.

The key file needs a writable key directory on one host. [The key file](docs/key-file.md) covers the lease, every error, durable writes, and the filesystems and systems that work.

## Values

Each value is sealed for a `Purpose`, bytes you declare once as a constant, and its key is derived from it. Join a purpose's variable parts with an encoding no two part lists share, such as a length before each part.

- `Seal` makes an expiring value for a cookie, URL or cursor, from at most `MaxPayload`, 3,035 bytes. Its value is 4,096 characters, the most a browser keeps for a cookie's name and value together by [section 5.6 of the cookie draft](https://datatracker.ietf.org/doc/html/draft-ietf-httpbis-rfc6265bis-22#section-5.6). Leave room for the name.
- `SealAtRest` makes a value with no expiry for a store, from at most `MaxAtRestPayload`, 64 KiB.
- `Seal` and `Open` read the clock. A value opens until its ttl, rounded down to the second, so a clock set back lengthens every live value's life.
- The key file's `Sealer` refuses a `Seal` whose ttl is over the bound `WithLongestTTL` declared, with `ErrLongTTL`, and every `Seal` when none was declared. After a rotation, the retire waits the larger of the bound recorded at the rotation and the running app's. So declare a bound that covers every expiring value sealed on that `Sealer`, by your code and by every library you hand it to. A value a client holds for long, such as a trusted-device cookie, goes on a `Sealer` from `Derive`, which takes no bound.

`Derive` returns a `Sealer` over a key derived by a `Label`, for a library you hand the key file's `Sealer` to. It follows that `Sealer`. It holds no key until the key file has one, takes the new key after `rotate-key`, and holds none once the key file closes. So a library can call it once, before the key exists.

The derived `Sealer` holds no previous key, so a rotation invalidates what it sealed. Keep stored values on the key file's `Sealer`. `MAC` and `VerifyMAC` sign and check bytes under the current or previous key.

Seal at most 2^32 values of one purpose under one key. Past that, a repeated nonce can reveal two payloads and let anyone forge that purpose's values. A purpose that could reach the count carries a variable part or moves to a new key first.

## Unsupported by design

These are deliberate non-goals.

- More than two keys. `rotate-key` makes no new key until the previous one is retired.
- Key changes in the running app's own code. Only `rotate-key`, with the app stopped, and `RetireKey` change keys. So a retire never leaves the running app holding a key derived from the key it removes.
- Automatic retirement. `RetireKey` checks that nothing needs the previous key, and you decide when to run it.
- Several processes or hosts sealing under one key file. The lease admits one holder, so a new key has nothing to roll out to.
- An open that creates the key file. A missing file is a state your app must see.
- Importing a key. Restoring is copying the file back, so no call installs a wrong or stolen key unseen.
- A choice of algorithm. Every value is AES-256-GCM with a random 96-bit nonce.
- A key id in each value. It would link the values a client holds to a key.

## Documentation

- [The key file](docs/key-file.md) covers where to put it, the lease and every error.
- [Rotating and retiring keys](docs/rotation.md) covers `rotate-key`, the retire, their copies and the re-seal hook.
- [Durability and backups](docs/durability.md) covers failed or interrupted writes, and backing up and restoring the key file.
- [Formats](docs/format.md) gives the key file and both kinds of value byte by byte, with test vectors.
- [Security model](docs/security-model.md) covers what the module protects, what it assumes and its limits.
- [Upgrading](docs/migrating.md) lists each release's changes and what to do before taking it.

## Credits

The key ring follows the keysets of [Tink](https://developers.google.com/tink/design/keysets), in which the primary key seals and every key opens. The key file's version line, a key derived with HKDF-SHA-256 for each use and the strict base64 follow the [age format](https://github.com/C2SP/C2SP/blob/main/age.md). The single failure answer and the size check before decrypting follow [libsodium](https://doc.libsodium.org/secret-key_cryptography/secretbox).

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
