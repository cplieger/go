# The formats of sealed

For who writes another reader, or checks this one. `testdata/vectors.json` holds examples made with another program.

## Key file

```text
sealed-key/v1
current <number> <key>
previous <number> <key>
```

- UTF-8 text, each line ends with one line feed, one space between the words, nothing before or after. `previous` is there only while the key is being changed; its key differs from `current`.
- `<key>` is 32 random bytes in 64 lowercase hex digits. `<number>` is 16 bytes in 32 lowercase hex digits, derived from the key (below). It reveals nothing.
- A reader refuses everything that is not exactly this, and a file of more than 512 bytes. Its error names a line at most and never shows one.
- The file is written whole, with the rights 0600. `<file>.lock` beside it is empty and held while a key is made or changed.

## Value

Base64url without padding (RFC 4648, section 5) of:

| Bytes | |
| --- | --- |
| 1 | `0x01`, the version |
| 12 | the nonce, random |
| n | the payload, encrypted, at most 65,536 bytes |
| 16 | the tag |

AES-256-GCM. The additional data is the one byte `0x01`. The cipher's key is derived from the key and the value's purpose. A reader refuses a value of another version, one that is longer than the longest, and one whose text is not the only way to write its bytes. At most 2^32 values may be sealed for one purpose with one key, since the nonces are random.

## Derived keys

HKDF-SHA256 (RFC 5869) without salt, from the 32 bytes of the key:

| What | `info` | Length |
| --- | --- | --- |
| Number of a key | `sealed/key-id` | 16 |
| Key for the values of a purpose | `sealed/v1/at-rest`, a zero byte, the purpose | 32 |

`sealed/v1/expiring`, `sealed/subkey` and `sealed/mac` were used by versions before 1.0 and must not be given another meaning.

## Changing the key

1. The key file is written with a new key as `current` and the old one as `previous`. Everything opens with one of the two.
2. The app writes all its values anew, with the new key, and checks that everything opens with the new key alone.
3. The key file is written with the new key alone.

Stopped anywhere, everything still opens, and the same call finishes the change. A copy of the data made before the change opens only with a copy of the key made before it.
