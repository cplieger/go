# Upgrading

This page lists, newest first, what each release of keylock asks you to change. A release not listed here needs no change on your side.

## Upgrading to v1.2.0-dev.1

These changes ship first in `keylock/v1.2.0-dev.1`, the next dev tag above the highest stable tag, `keylock/v1.1.0`.

1. All three contract panics name the broken contract and render no key: `keylock: the Set's order function is not a strict weak ordering over its keys: it calls two distinct keys equal`, `keylock: a key is not equal to itself, such as a key with a NaN field` and `keylock: a key's dynamic type cannot be compared, such as an any holding a struct with a slice, map or function field`. The third is new. A key whose dynamic type cannot be compared used to reach `==` and crash with the runtime's own message. That message renders that type with its struct tags. Update a test that matches the old text or that accepted any panic value.
