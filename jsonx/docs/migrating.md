# Upgrading

What each release asks you to change. A release not listed here needs no change on your side.

## v1.2.0

### jsonx no longer builds under GOEXPERIMENT=nojsonv2

`Unmarshal` reads its counting pass through `encoding/json/jsontext`, which that build setting removes. If you set `GOEXPERIMENT=nojsonv2`, you will see this at build time:

```
build constraints exclude all Go files in .../encoding/json/jsontext
```

Drop `nojsonv2` from `GOEXPERIMENT` to build jsonx. There is no build tag or fallback path that keeps the old behaviour, because a counting pass on the `encoding/json` tokenizer allocates a Go value for every token it reads, including every string value it never looks at. [How capped decoding works](capped-decoding-internals.md#why-the-counting-pass-runs-on-jsontext) explains the choice.

### Unmarshal refuses invalid Unicode text and follows the destination for repeated keys

This applies only if you called `Unmarshal` from a v1.2.0 prerelease. Two rules changed:

- A string or object name holding invalid UTF-8 or an escaped surrogate with no partner, such as `"\ud800"`, is refused with the new `ErrInvalidUTF8`, where the prereleases replaced it with U+FFFD. If you matched every refusal you expected, add `errors.Is(err, jsonx.ErrInvalidUTF8)`. There is no option to keep the replacement, because your code would receive text the sender never sent. A server that also wants noncharacters refused, as I-JSON asks, sets the new `Limits.RefuseNoncharacters`.
- An object decoded into a map or an `any` now refuses only an exact repeat, so `{"http_proxy":"a","HTTP_PROXY":"b"}` decodes into a `map[string]string` with both keys where the prereleases returned `ErrDuplicateKey`. An object decoded into a struct is refused for names equal under `strings.EqualFold`, as before. A map with an integer or floating-point key type now refuses two names with one value at that type's width, such as `"1"` and `"01"`. You need to change nothing unless your code relied on the case-insensitive refusal for a map, in which case check the keys yourself after the decode.

Nothing else changes. `Unmarshal`, `Limits`, `DefaultLimits` and the error vocabulary around them are new, and every call that compiled against v1.1.0 still compiles and behaves the same way.
