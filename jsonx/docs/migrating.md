# Upgrading

This page lists, newest first, each change of jsonx that asks you to edit your code, and the edits. To find the steps between your pin and the new one, run `git diff jsonx/<your version>..jsonx/<new version> -- jsonx/docs/migrating.md` in a clone of cplieger/go, such as `git diff jsonx/v1.2.0-dev.6..jsonx/v1.2.0-dev.8 -- jsonx/docs/migrating.md`, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## Fault ends an encoding/json path at a map of objects or lists

`Fault` no longer splits a map key from `encoding/json`'s dotted `Field`, which made its cost grow with the cube of a key's dots and could read a key's digits as an array index. The API is unchanged. For a failure of `encoding/json` or `Unmarshal`, the path now ends at a map whose values hold members or elements, such as `map[string]item` or `map[string][]int`. Under a map of values with no members, such as `map[string]int`, it still names the element. `encoding/json/v2` paths are unchanged.

1. If a test pins such a path, such as `by_name[*].n`, expect the path to end at the map: `by_name`.
2. If you pass `Path` a hook only to stop the path before a map key, because a split key could be wrong, you can drop it: `Fault` no longer gives a split key.

## Fault renders a decode failure without document bytes

`Fault(err, dst)` and its `*DecodeFault` are new, with the class `ErrWrongKind`. Nothing breaks and no existing text changes. If your code renders a decode failure of `encoding/json`, `encoding/json/v2` or `Unmarshal` itself, from a class word, a JSON kind word or a field path, replace that rendering:

1. Where you log or forward the failure, call `jsonx.Fault(err, reflect.TypeFor[T]())` with the type you decoded into, and log `f.Class`, `f.Offset` and `f.Path(nil)`, or `f.Error()`. Keep your own fallback for a false answer, which must not quote `err`.
2. Where you named map keys in the path, pass `Path` a hook that answers the text for a key, or false to end the path there. Without a hook a key renders as `[*]`.
3. Delete your own kind-word, field-path and pointer-path helpers.
4. If you decode with `encoding/json` or `Unmarshal` and placed a failure of a type with its own JSON or text decode method, such as a `time.Time` that does not parse, keep that handling: `encoding/json` returns that method's error bare, with no field, so `Fault` answers false. [A time.Time that does not parse](capped-decoding.md#a-timetime-that-does-not-parse) says why.

## Upgrading to v1.2.0-dev.8

### Stop reading ParseError.Snippet

`ParseError.Snippet` is gone, so an app that logs a rejection no longer logs the request's bytes. `ParseError.Error()` now reads `jsonx: <reason>`, such as `jsonx: float form`, and a duplicate-key error reads `jsonx: duplicate object key: the member name starting at byte <offset>` and never gives the key. Every other error text is unchanged. If your code reads the field, you will see this at build time:

```
perr.Snippet undefined (type *jsonx.ParseError has no field or method Snippet)
```

1. Delete the read. `Reason` and `Facts` say what was rejected; `errors.AsType[*jsonx.OffsetError](err)` gives a duplicate key's `Offset`.
2. Update any test that matches the old text of these two errors.

## Upgrading to v1.2.0-dev.6

### Delete RefuseNoncharacters from your Limits

`Limits.RefuseNoncharacters` is gone, and a noncharacter such as U+FFFE is now always admitted, raw or escaped. If a `Limits` literal sets the field, you will see this at build time:

```
unknown field RefuseNoncharacters in struct literal of type jsonx.Limits
```

Delete the field from the literal. The error can also name a file of `github.com/cplieger/go/httpserver/v3` at `v3.0.0-dev.25` or earlier, whose `prelude.go` sets the field. That happens when your module takes this jsonx with an older httpserver. Move httpserver to `v3.0.0-dev.26` or later in the same change, which no longer sets it.

If a string field must hold no noncharacter, check it after the decode, for example with `strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Noncharacter_Code_Point, r) })`, and refuse the request there.

## Upgrading to v1.2.0-dev.5

### Read a refusal's position with errors.AsType

A refusal at a position in the document, `ErrMalformed`, `ErrInvalidUTF8`, `ErrDuplicateKey`, `ErrTrailingData` or `ErrUnknownField`, is now an `*OffsetError` that carries the byte offset and unwraps to the sentinel. If your code parses the offset out of `err.Error()`, read the field instead:

```go
if oe, ok := errors.AsType[*jsonx.OffsetError](err); ok {
    slog.Info("body refused", "at_byte", oe.Offset)
}
```

Nothing breaks. `errors.Is` still matches each sentinel, and the error text is unchanged byte for byte. The text and `Offset` give the same number for `ErrMalformed`. For `ErrInvalidUTF8`, `Offset` is the string's opening quote, while the text gives a byte at or before it. For `ErrUnknownField`, `Offset` is where the member's name starts, while the text gives where it ends. A trailing-data refusal from `Preflight` or `Decoder.End` now also matches `errors.Is(err, jsonx.ErrTrailingData)`, which it did not before. A read failure after the value still does not match it.

## Unmarshal decodes a whole value within Limits

### jsonx no longer builds under GOEXPERIMENT=nojsonv2

`Unmarshal` reads its counting pass through `encoding/json/jsontext`, which that build setting removes. If you set `GOEXPERIMENT=nojsonv2`, you will see this at build time:

```
build constraints exclude all Go files in .../encoding/json/jsontext
```

Drop `nojsonv2` from `GOEXPERIMENT` to build jsonx. There is no build tag or fallback path that keeps the old behaviour, because a counting pass on the `encoding/json` tokenizer allocates a Go value for every token it reads, including every string value it never looks at. [How capped decoding works](capped-decoding-internals.md#why-the-counting-pass-runs-on-jsontext) explains the choice.

### Unmarshal refuses invalid Unicode text and follows the destination for repeated keys

This applies only if you called `Unmarshal` from a v1.2.0 prerelease. Two rules changed:

- A string or object name holding invalid UTF-8 or an escaped surrogate with no partner, such as `"\ud800"`, is refused with the new `ErrInvalidUTF8`, where the prereleases replaced it with U+FFFD. If you matched every refusal you expected, add `errors.Is(err, jsonx.ErrInvalidUTF8)`. There is no option to keep the replacement, because your code would receive text the sender never sent.
- An object decoded into a map or an `any` now refuses only an exact repeat, so `{"http_proxy":"a","HTTP_PROXY":"b"}` decodes into a `map[string]string` with both keys where the prereleases returned `ErrDuplicateKey`. An object decoded into a struct is refused for names equal under `strings.EqualFold`, as before. A map with an integer or floating-point key type now refuses two names with one value at that type's width, such as `"1"` and `"01"`. You need to change nothing unless your code relied on the case-insensitive refusal for a map, in which case check the keys yourself after the decode.

Nothing else changes. `Unmarshal`, `Limits`, `DefaultLimits` and the error vocabulary around them are new, and every call that compiled against v1.1.0 still compiles and behaves the same way.
