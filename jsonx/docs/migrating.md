# Upgrading

What each release asks you to change. A release not listed here needs no change on your side.

## v1.2.0

### jsonx no longer builds under GOEXPERIMENT=nojsonv2

`Unmarshal` reads its counting pass through `encoding/json/jsontext`, which that build setting removes. If you set `GOEXPERIMENT=nojsonv2`, you will see this at build time:

```
build constraints exclude all Go files in .../encoding/json/jsontext
```

Drop `nojsonv2` from `GOEXPERIMENT` to build jsonx. There is no build tag or fallback path that keeps the old behaviour, because a counting pass on the `encoding/json` tokenizer allocates a Go value for every token it reads, including every string value it never looks at. [How capped decoding works](capped-decoding-internals.md#why-the-counting-pass-runs-on-jsontext) explains the choice.

Nothing else changes. `Unmarshal`, `Limits`, `DefaultLimits` and the error vocabulary around them are new, and every call that compiled against v1.1.0 still compiles and behaves the same way.
