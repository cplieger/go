# How capped decoding works

This page explains how jsonx's capped decoding bounds a decode and how each call matches `json.Unmarshal`, for developers checking the guarantees before they rely on them. What the bound costs is measured in [Capped decoding](capped-decoding.md#what-the-bound-costs).

## Why a byte cap does not bound the decode

`json.Unmarshal` builds the whole decoded value before any count check in your code can run. Compact elements make a small body expensive, because `{}` is two bytes on the wire and a whole struct in a slice once decoded.

`BenchmarkHostileArray` decodes a body of empty objects, `{"parts":[{},{},...]}`, once through `json.Unmarshal` and once through a `Decoder` whose array cap is far below the element count. `json.Unmarshal` builds every element before your code can count them. The capped walk refuses the first element past the cap, before it has built the rest. The test holds the fixture and the cap. To measure it yourself, run this in the jsonx directory:

```sh
go test -run '^$' -bench HostileArray -benchmem
```

The cost of the capped walk does not grow with the element count the body claims. `TestBoundedAllocationDoesNotScaleWithCardinality` rejects two bodies under the same cap, one claiming far more elements than the other, and pins the larger body's allocations to the ceiling the smaller one sets. The test holds both fixtures and that ceiling.

## The bounded whole-value decode

`Unmarshal` works in two passes over the same bytes. The first is a counting pass that decodes nothing and applies all four bounds, the text rule, the duplicate-key rule and, under `RefuseUnknownFields`, the unknown-member rule. The second is a decode of the same bytes with `UseNumber` into fresh storage, assigned to your destination only when the whole document passed.

The checks run in this order, so a mistake in your code is never reported as a problem with the document:

1. The destination is a non-nil pointer, or `ErrNoDestination`.
2. `Limits` resolves with no negative field, or a `*ConfigError`.
3. `len(data)` against `MaxBytes`, before anything is parsed.
4. The counting pass: elements, depth, text, duplicate keys, unknown members, then trailing data.
5. The decode, into fresh storage.
6. The assignment to your destination.

Nothing before step 6 can write to your destination. That is what makes a refusal leave it unchanged, for reference state as well as value state: the fresh-storage decode allocates its own map or slice, so a pointer you hold is never written through. One case it cannot cover is a field whose own `UnmarshalJSON` writes somewhere other than the destination, because that method has already run.

Step 6 copies the decoded value into your destination. A type whose `UnmarshalJSON` stores a pointer into its own value keeps pointing into the fresh storage after that copy. Decode such a type through a pointer, `var p *T` and then `Unmarshal(data, &p, lim)`. Step 6 then copies only the pointer, and the value keeps its address.

### The counting rule

An element is one array element or one object member, counted by the grammar of RFC 8259. An array is a sequence of values, so every element is one charge whatever its kind. An object is a sequence of name and value members, so every member is one charge, taken once, at its name.

| Document | Elements | Depth |
| --- | --- | --- |
| `{}`, `[]`, `1`, `"x"`, `null` | 0 | 1, 1, 0, 0, 0 |
| `{"a":1}` | 1 | 1 |
| `[1,2,3]` | 3 | 1 |
| `[{},{}]` | 2 | 2 |
| `{"items":[{},{},{}]}` | 4 | 3 |
| `{"a":{"b":{"c":[1,2]}}}` | 5 | 4 |

A container that is itself an array element is charged, which is the detail that makes the bound work: counting only the tokens that are not delimiters reads `{"total":0,"items":[{},{},...]}` as two elements however long the array is, and that is the shape the bound exists to refuse. `MaxDepth` bounds the peak number of objects and arrays open at once, and the refusal lands on the opener that would exceed it, so exactly `MaxDepth` containers can nest.

Trailing data has its own check. When the first top-level value completes, the pass reads the bytes after it without tokenizing them and refuses any byte that is not one of the four JSON whitespace characters. So `{"a":1} {"b":2}`, `{"a":1}[]`, `{}x` and `{} "unterminated` all carry `ErrTrailingData`. The decode cannot make this check, because one `json.Decoder.Decode` accepts the first value and leaves the rest unread. In the counting pass, the refusal lands before anything is built.

Duplicate keys use one name set per open container. A set of at most 64 names is cleared and reused by the next sibling container at the same depth, so a body of many small sibling objects costs one set per depth level, not one per object. A wider set is dropped instead. Clearing a map walks its table directory, which a wide set keeps after it is emptied, so a kept wide set would charge every later small sibling a walk sized by the wide one. [Duplicate keys](#duplicate-keys-in-unmarshal) has the rule that decides which names are equal.

### Text

Every string token, names included, is checked as the pass reads it. `jsontext` itself refuses invalid UTF-8 and an escaped surrogate with no partner, because the pass reads with `AllowInvalidUTF8` off. `jsontext` accepts noncharacters, so under `RefuseNoncharacters` the pass decodes each string's escapes and checks the code points itself, against `unicode.Noncharacter_Code_Point`: U+FDD0 to U+FDEF and every code point whose low 16 bits are FFFE or FFFF, raw or escaped. A string with no escape is checked in place, and one with an escape is unescaped into one buffer the pass reuses, so the check allocates nothing per string. With the field off, a string value is not unescaped at all; only a member name is, for the duplicate-key rule.

The refusal is `ErrInvalidUTF8`, never `ErrMalformed`, though `jsontext` reports both through one error type. Only an unexported error value inside `jsontext` says which fault it was, so on a refusal the pass replays the tokens it read with `AllowInvalidUTF8` on. If the refused token then reads, its text was the only fault. The replay runs only on a refusal, so an accepted document never pays for it.

### Why the counting pass runs on jsontext

The counting pass reads `encoding/json/jsontext`, with duplicate names allowed, because jsonx answers that question itself. `jsontext.Decoder.ReadToken` returns a struct, while `json.Decoder.Token` returns an `any` and so allocates a Go value for every token, including every string value the counting pass never reads. The pass reads each string with `ReadValue`, whose bytes borrow the decoder's buffer, because `Token.String` copies every string it returns.

No `jsontext` error type is read. Any error from the pass that is not one of jsonx's own, and not a text fault, becomes `ErrMalformed` with the byte offset where the last complete token ends. That offset is at or before the fault, not at it: the top-level string `"abc\q"` reports byte 0. The fault's own position lives only in `jsontext.SyntacticError`. The contents of `jsontext.SyntacticError` are documented as subject to change, and its text quotes document bytes, which are untrusted input on their way to a log line.

This is why jsonx does not build under `GOEXPERIMENT=nojsonv2`.

### What the decode half costs

`UseNumber` is why the decode half uses a streaming decoder rather than `json.Unmarshal`, which has no `UseNumber` option. That choice is what keeps an integer above 2^53 exact in an untyped `any`. The streaming decoder, which buffers the body, is most of the gap in allocated bytes between `Unmarshal` and `json.Unmarshal`, and `UseNumber` itself allocates per number, each kept as a `json.Number` string. `BenchmarkJSONDecoderAtByteBound` prices the two apart, decoding the byte-bound body with `UseNumber` on and off. [What the bound costs](capped-decoding.md#what-the-bound-costs) has the measured figures.

## The two bounds

A per-container cap is a schema statement, such as "at most 500 items". The element budget given to `NewDecoder` is a document statement. It stops a body that spreads a hostile total across many small containers, each one under its own cap.

Every array element decoded through `Array` and every map entry decoded through `Map` counts against the one budget, whichever container it belongs to. Nested or repeated containers therefore cannot multiply a per-container cap. `Decode` and `Skip` are not charged. A value read with `Decode` goes through `json.Decoder.Decode` whole, so decode a nested array or map through `Array` or `Map` when it needs a bound.

The per-container and budget checks run in a fixed order, before the next entry is allocated:

1. `Array` checks the per-array cap, then charges the budget, then grows the slice and decodes into the new element.
2. `Map` checks the per-map cap, then charges the budget, then reads the key and the value. The charge comes before the key because the key is itself an allocation from the wire.

A cap of zero or less on `Array` or `Map` turns that container's cap off, and the budget still applies. A budget of zero or less on `NewDecoder` turns the budget off, and the per-container caps still apply. Pass a real budget for untrusted input.

`Elements` reports how many elements and entries have been charged so far. A caller reading several paginated bodies carries one budget with `Next(r)`, which returns a `Decoder` over the next body with the charge so far already spent. Do not pass a computed remainder to `NewDecoder`: a remainder of 0 would turn the budget off.

## Parity with json.Unmarshal

The fuzz target `FuzzParityWithUnmarshal` decodes arbitrary bytes through a schema decoder built from these calls and through `json.Unmarshal`. For every body the walk accepts, `json.Unmarshal` must accept it too and return a value equal under `reflect.DeepEqual`, with nil and empty told apart. The walk may be stricter than `json.Unmarshal`, because rejecting what `json.Unmarshal` would build is what the caps are for. It may never be looser.

### Objects

- `Object` calls your field function once per key, and that function consumes exactly that key's value. It calls `Decode` for a known field, `Skip` for an unknown one, or `Object`, `Array` or `Map` for a container.
- A JSON null in place of the object is a no-op. The field function is never called and your target stays as it was, so a repeated key such as `"expand": null` cannot wipe a value already decoded.
- Match keys with `strings.EqualFold` to reproduce the case-insensitive field matching of `json.Unmarshal`.

### Arrays

- A JSON null gives a nil slice. An empty array `[]` gives an empty slice that is not nil.
- Pass the value already decoded for an earlier occurrence of the same key as `prior` to get the repeated-key behavior of `json.Unmarshal`. Within the retained capacity, `Array` reuses the earlier elements, so a struct element merges field by field. The result is cut to the length of the new array, and an empty re-occurrence replaces the slice with a fresh one.
- On an error, the returned slice holds what was decoded so far: `prior` as it was when the value is not an array, otherwise the elements before the one that failed. Elements decode in place into `prior`'s backing array while it has capacity, so `prior`'s own elements show what was decoded into them. When the element function fails at an index within `prior`'s length, that element holds whatever the function wrote before failing: the previous value if it wrote nothing, a partial one if it wrote some. `Array`'s own cap and budget checks run before the element function, so they leave that element as it was. The error is the result.

### Maps

- A JSON null gives a nil map, which wipes an earlier occurrence of the same key.
- Each entry decodes into a fresh zero value, so a repeated key replaces the earlier entry instead of merging into it. A null value stores the zero value.
- An empty object `{}` gives an empty map that is not nil when `prior` is nil, and leaves a non-nil `prior` in place.
- Keys compare exactly, so `"a"` and `"A"` are two entries.
- The value function receives the key as well, so a per-key rule needs no second walk.
- `Map` is a twin of `Array` rather than an exported charge for one entry, so every caller gets the check order and the `json.Unmarshal` semantics from one walk. A map rule this shape does not fit uses the token walk (`Open`, `Key`, `Decode`, `Skip`, `More`, `Close`) and counts its own entries.
- On an error, the returned map holds the entries decoded so far, as a failed `json.Unmarshal` leaves them in your map. The error is the result.

### Trailing data

`End` rejects anything after the top-level value, as `json.Unmarshal` does. A plain `json.Decoder` leaves trailing data unread and unreported.

### Numbers

The underlying `json.Decoder` always runs with `UseNumber`. Skipping an unknown field therefore never converts its numbers through `float64`, which would reject a valid number such as `1e1000` that `json.Unmarshal` accepts when it skips a field. Decoding into a typed `int`, `string` or `bool` field is unaffected. Decoding into an untyped `any` gives a `json.Number`.

### Invalid UTF-8

`json.Unmarshal` replaces invalid bytes inside strings with U+FFFD instead of failing, and a `Decoder` walk does the same. `Unmarshal` refuses them instead, as [Text](#text) explains.

## Duplicate keys

`Preflight` and the `Decoder` handle a repeated key in opposite ways, on purpose.

- `Object`, `Array` and `Map` reproduce the repeated-key behavior of `json.Unmarshal`, because a schema decoder must return what the standard library returns.
- `Preflight` rejects the body outright with `ErrDuplicateKey`, for a caller that cannot accept the ambiguity. `json.Unmarshal` processes repeated keys in order. Later values replace or merge into earlier values depending on the destination type, so nothing downstream can tell which occurrence a value came from.

`Preflight` conservatively treats keys equal under `strings.EqualFold` as duplicates, such as `"media"` and `"Media"`. This follows the case-insensitive struct-field fallback of `json.Unmarshal` without needing the destination type. Its key folding gives exactly the matches of `strings.EqualFold`.

`Preflight` decodes nothing into a Go value. Run it over the whole body, then hand the same bytes to `json.Unmarshal` or to a `Decoder` walk. It rejects malformed JSON and trailing data before decoding, as `json.Unmarshal` does. A later schema decode can still reject valid JSON whose type or shape does not match your schema. It takes no view of which keys or values are acceptable, only of whether the structure is unambiguous.

The fuzz target `FuzzPreflight` checks three things. Every body `Preflight` accepts is valid JSON for `json.Valid`. Its answer is the same on every run. A body it accepts stays accepted inside a one-element array.

### Duplicate keys in Unmarshal

`Unmarshal` knows the destination type, so its counting pass decides what a repeat is for each object from the Go type that object decodes into. The pass walks the destination's `reflect.Type` beside the token stream. Each container's frame holds a plan for its type, which says how names compare and which type each member or element decodes into. Plans are built once per type and cached.

- A struct compares names folded, as `Preflight` does. A member's type is the field whose JSON name matches exactly, as `json.Unmarshal` tries first, else the one field whose name matches folded. Fields promoted from an untagged embedded struct count, one embedding depth at a time: a name a shallower field takes hides every deeper one, and of two fields at one depth the one a tag names takes it, following `json.Unmarshal`'s dominance rule. An embedded struct with a tag name is an ordinary named field. A tag's name is read by the rule of the linked `encoding/json`: the tag up to its first comma, or, when a backslash or quote comes first, the identifier the tag opens with, and no name when it opens with neither.
- A map or an `any` compares names exactly. A map with an integer or floating-point key type compares them by value at the key type's width, `"1"` and `"01"` being one `int` key, `"0"` and `"-0"` one `float64` key and `"16777216"` and `"16777217"` one `float32` key, because that is how `json.Unmarshal` stores them. A NaN key equals no other key, so two NaN spellings are two names.
- A pointer is followed to its element.

Where the pass cannot resolve the destination, it keeps the folded rule, which refuses every pair of names that differ only in case. It can still miss two spellings a `TextUnmarshaler` key type stores as one key, such as `"2020-01-02T03:04:05Z"` and `"2020-01-02T03:04:05.0Z"` into a `map[time.Time]T`, which the decode keeps as one key holding the second value. The folded rule covers a type implementing `json.Unmarshaler`, `json.UnmarshalerFrom` or `encoding.TextUnmarshaler`, through a pointer or not, since its own method decides what it does with names; a map whose key type is such a type; a member no single field takes, which includes a name two fields at one embedding depth can take with no single tagged one among them and a field of an embedded struct `json.Unmarshal` cannot fill (an unexported pointer embed); a pointer type that points at itself; and everything below such a member.

`Preflight` takes no destination, so it folds every object.

### Unknown members in Unmarshal

Under `RefuseUnknownFields`, the same struct plan decides whether a member is known, at the member's name and before its value is read. A name is known when the plan holds it exactly or folded, which is the match `json.Unmarshal` makes. A name two fields at one embedding depth give, with no single tagged field among them, stays in the plan so it still hides deeper fields, but is marked as filling nothing, so it is unknown and is left out of the folded names. A name the plan holds as no single field for any other reason, such as a field of an unexported pointer embed, is known, because the rule refuses only what `DisallowUnknownFields` refuses. A map, an `any` and a type that decodes itself have no struct plan, so none of their members is judged. A Go array plan records its length, and the objects inside an element past it are not judged, because `json.Unmarshal` skips such an element unread.

`FuzzRefuseUnknownFieldsAsEncodingJSON` checks the rule against `Decoder.DisallowUnknownFields` on one destination that holds a struct in every container a struct can sit in.

## Errors

Cap and budget errors carry the bound and never document bytes. `ErrArrayCap` and `ErrMapCap` errors also name the container through the `what` argument you pass, and never a map key, because at this boundary the keys are text an attacker shaped.

An `ErrInvalidUTF8` error carries the byte offset of the string's opening quote and never the string or any part of it. An `ErrDuplicateKey` error quotes the repeated key, cut to at most 64 bytes on a rune boundary and rendered with `%q`, which escapes control characters and newlines so the message stays on one line. The key is still document text. If a member name can carry a secret, log the bare sentinel instead of the error, as [Capped decoding](capped-decoding.md#errors) says.

When `Open` or `Key` meets a token of the wrong kind, its error names the token's kind, such as `a string` or `'['`, and never its text. Errors from `encoding/json` itself, such as a syntax error, are returned as they are, or, when they follow the top-level value, wrapped by `End` in its `ErrTrailingData` refusal. A read failure after the value with no data before it is not trailing data: `End` wraps the reader's error alone.

Match each class with `errors.Is` through the wrapping error.

## Skipping unknown fields

`Skip` reads one whole value, scalar or container, and builds no Go value from it. It still allocates, because `json.Decoder.Token` returns each token as an `any`, so its cost grows with the number of tokens in the skipped value. `BenchmarkSkip` prices it against the element count.

## Nesting depth

`encoding/json` bounds nesting for every walk in this package, `Preflight` included. Its decoder refuses to read the token that would open container 10001, and the error reaches you as a `*json.SyntaxError`, which jsonx does not translate. jsonx promises to accept exactly the depth `json.Unmarshal` accepts, not the number 10000, which belongs to the standard library.

`Unmarshal` is the exception, because `Limits.MaxDepth` is your own bound and its refusal is a `*LimitError` you can classify. Keep `MaxDepth` far below the standard library's ceiling for that reason. Above it, the counting pass's own tokenizer refuses the opener of container 10,001 before the depth bound sees it, and `Unmarshal` returns `ErrMalformed`, as it does for any tokenizer refusal. Keeping `MaxDepth` below 10,000 is what makes the refusal a `*LimitError`. jsonx holds no depth constant of its own, because the value is the standard library's and a later Go may move it.

`TestPreflightDepthMatchesUnmarshal` asserts that `Preflight` accepts exactly the depths `json.Unmarshal` accepts. `TestPreflightAllocationBoundedByDepthCeiling` asserts that a much longer run of open brackets costs `Preflight` no more allocations than the ceiling a short run sets, because the standard library's depth ceiling stops the walk either way. The test holds both fixtures and that ceiling.

## The lower-level walk

`Open`, `More`, `Key`, `Close`, `End`, `Decode` and `Skip` let you decode a shape the helpers do not cover, such as an array you read one element at a time and keep only part of.

- `Open` reads a container's opening delimiter. It returns `ok` as false, without an error, for a JSON null, and returns an error for any other token.
- `json.Delim` is an integer type, so `Open('[')` takes an untyped rune constant, and your code needs no `encoding/json` import of its own.
- `Close` reads the closing delimiter once `More` reports false. `Key` reads the next object key.
- Create every `Decoder` with `NewDecoder`. The zero `Decoder` has no underlying `json.Decoder`, so its methods panic.
- A `Decoder` is not safe for concurrent use.
