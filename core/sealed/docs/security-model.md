# Security model

This page says what sealed protects, what it assumes and where its limits are, for a developer deciding what to seal with it.

## What it protects

- Without the key file, nobody can read a sealed value's payload or change the value unnoticed. Every value is AES-256-GCM, as NIST SP 800-38D defines it, with a 128-bit tag.
- A value opens only for the purpose and the kind it was sealed for, because its key is derived from both with HKDF-SHA256 (RFC 5869). The purpose is not written into the value.
- A failed open answers `ErrInvalid` with no detail. The value may have been malformed, too long, changed, sealed for another purpose or under a key the `Sealer` does not hold. `ErrExpired` comes only after a value authenticates, so a forged value never reads as expired.
- The expiry is inside the ciphertext, so a client holding a cookie or a cursor cannot read when it was made. `OpenExpiring` tells your server the end. Keep it there, or a client learns when its value was made. No value carries a key id, so the values a client holds do not link to a key.
- The key file is refused when it is a symlink, not a regular file or another user's, and it is written at 0600 in a private directory. A key file or directory that others can read or enter is logged as a warning, never refused: who may reach it is the operator's call.
- Keys are held in memory as `masked` secrets, so no `fmt` verb, `log/slog` handler or JSON encoder shows one. No field holds a cipher. A `Sealer` from `Derive` keeps the key it derived in a field, as a `masked` secret. A later call replaces it once the parent's key changes, and it is dropped once the parent holds none.
- Every `Sealer` call derives its purpose and `MAC` keys into new memory, which the module never zeroes. So those bytes stay in memory until the garbage collector reuses it.
- A key-file error names the file it concerns, a line number and the operating system's reason, never the path, a key, a line's text or a purpose. The path comes from the app's own setting, so the app logs that setting's name and the error's `File`. No message, `fmt` verb, `log/slog` handler or JSON encoder shows a path, and no error hands back one sealed derived: the operating system's error at the lock file, the rotation directory and its files, a write's temporary file and rename, or the key directory's parent keeps only its sentinels and errnos.
- Key ids and MAC tags are not secret. An id is an HKDF output of its key and reveals nothing of it.

## What it assumes

- Only the app's user and root can read the key file and its directory. Anyone who runs as that user, or as root, or reads the app's memory holds the keys.
- The owner, the mode bits and, on Linux, the access-control list (POSIX.1e or NFSv4) say who else can reach the key file, the key directory, the rotation directory and the files in it. sealed logs a warning for each one everybody can reach and refuses none of them for it. On macOS and the BSDs filesafe reads no list, so each reach there is logged as unproven.
- A backup of the key file is kept as safe as the file itself, since it holds the same keys.
- The key lives only in the key file. Do not derive a key for `New` from a secret in the environment, such as an API token. Anyone who can read the process's environment could then open every value, and a change to that secret would leave every value unopenable.
- The clock is right. `Seal` and `Open` read `time.Now` themselves. Setting the clock back by an hour lengthens every live value's life by an hour, as it does for any expiring cookie.
- One process on one host holds the key file, as [The key file](key-file.md#one-process-holds-the-file) describes. Its key directory, the directories above it and its lock file stay in place while a process holds it or waits for it. Nothing but sealed writes the key file while the app runs. A second process may only open values, through `OpenKeyFileReadOnly`.

## Limits

- Seal at most 2^32 values of one purpose under one key. Each seal draws a fresh random 96-bit nonce, and NIST SP 800-38D §8.3 allows at most 2^32 seals per key with random nonces. Past that, a repeated nonce reveals the XOR of two payloads and that purpose's authentication key. RFC 5116 §5.1.1 states that forgeries under that key are then trivial.
- The count runs over the key's whole life. Seals before and after a restart count together, as do seals by a process that ran from a restored copy of the key file.
- Each purpose has a key of its own, so the count is per purpose. One purpose sealed 100 times a second without pause reaches 2^32 in about 16 months. A purpose that could reach the count carries a variable part, or moves to a new key first. For the key file's `Sealer` that is `rotate-key`. For a `Sealer` from `Derive` it is `rotate-key` too, since it follows the current key, or a new `Label`.
- A `Sealer` from `Derive` holds only the key derived from the current key. So it takes the new key at its first call after `rotate-key`, and never holds the leaked one after the retire. After a leaked key, rotate and retire, then replace each secret at its source, as [After a leaked key](rotation.md#after-a-leaked-key) says.
- AES-GCM is not key-committing. Someone who holds two keys can make one value that opens under both, which matters only to someone who already holds the keys.
- An expiry is a whole second, rounded down. A value lives at least its ttl less one second, and never longer than its ttl.
- The retire of a previous key waits for the key file's declared ttl bound. That is the larger of the one recorded at the rotation and the running app's. The key file's `Sealer` refuses a `Seal` over that bound. So no value it sealed under the previous key outlives the wait. That holds provided the wall clock does not step backward between that `Seal` and the rotation.
- A value may have been sealed before the rotation by a sealed v1 build, or by a build with a larger bound. It is covered only when the bound in force at the rotation is at least as long.
- `Seal` takes at most 3,035 bytes and `SealAtRest` at most 64 KiB. Each open refuses a longer value before it decodes anything.

## Go's crypto modes

The module runs in Go's default mode and under Go's FIPS 140-3 module, with `GODEBUG=fips140=on` or `GODEBUG=fips140=only`. It seals through `cipher.NewGCMWithRandomNonce` and derives through `crypto/hkdf`, which FIPS 140-only mode permits. A build with `GOEXPERIMENT=boringcrypto` cannot seal or open. Each call there that reaches the cipher answers an error naming the cause, never a wrong value. A call refused before it, such as a payload over the limit or a malformed value, keeps its own answer.
