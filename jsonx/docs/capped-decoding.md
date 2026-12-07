# Capped decoding

jsonx decodes untrusted JSON in Go and refuses the element that would cross your cap before it is allocated. Where it accepts a document, three things differ from `json.Unmarshal`, each stated below: a repeated key is refused, numbers decode through `UseNumber`, and the destination is replaced rather than merged.

There are two entry points. `Unmarshal` decodes one whole body under four bounds and needs no walk of your own. A `Decoder` walks the token stream, for a schema decoder you write yourself.

A byte cap on the body does not bound the decode. `{}` is two bytes on the wire and a whole Go value once decoded, so with `json.Unmarshal` a body of empty objects under the cap allocates many times its own size before your code can count anything.

## Why use it

jsonx is built for Go code that decodes JSON from a third-party API or service.

- `Unmarshal` bounds the bytes, the elements at every depth, the nesting depth, and anything after the value, in one call. Nothing is built into your destination unless the whole document passes.
- Each array read through `Array` and map read through `Map` gets its own cap. Both share one element budget, checked before each entry is allocated.
- On that body, jsonx with a cap of 16 refuses the seventeenth object before it is allocated, so the decode costs the cap rather than the body.
- A fuzz test checks every body `Unmarshal` accepts: it is valid JSON for `json.Valid`, and the value matches what a fresh `json.Decoder` with `UseNumber` decodes. A second target checks that a schema walk returns what `json.Unmarshal` returns.
- `Preflight` rejects repeated object keys before `json.Unmarshal` can replace or merge their values.
- Cap errors name the container and bound, budget errors name the bound, and none quotes document bytes.

You write one decode function per type, without code generation.

Consider [`encoding/json/v2`](https://pkg.go.dev/encoding/json/v2) if you decode with its semantics and duplicate keys are your only concern. It rejects duplicate object names by default. Consider [xmlx](https://github.com/cplieger/go/tree/main/xmlx) if you decode XML, because it bounds the work an untrusted XML document can cost.

## Bounded whole-value decode

`Unmarshal` is the whole-body entry point. One call bounds the bytes, the elements at every depth, the nesting depth, and anything after the value:

```go
var rep report
err := jsonx.Unmarshal(body, &rep, jsonx.Limits{
	MaxBytes:    8 << 20, // your own transport cap, so the two agree
	MaxElements: 500_000, // array elements and object members, at every depth
	// MaxDepth is left zero, which takes the default of 64.
})
```

Size the bounds from your document contract, not from the transport cap. The question each bound answers is what a legitimate document from this endpoint would never exceed. For the element and depth bounds the useful answer is orders of magnitude below the byte cap, and that gap is the amplification headroom they remove.

A zero field takes its `DefaultLimits` value, so a bound added in a later release is bounded in code you have already written. That holds when you write `Limits` with field names, as every example here does, or as `Limits{}`. A literal without field names, such as `Limits{1024, 10, 2}`, stops compiling when a field is added. A negative field is a `*ConfigError`. No field is ever read as unbounded. `DefaultLimits` returns 8 MiB, 100,000 elements and depth 64.

Keep `MaxDepth` far below the nesting ceiling `encoding/json` carries of its own, which is what buys you a classifiable failure. Measured on go1.27.4, `json.Unmarshal` accepts 10,000 levels and refuses 10,001 with a `*json.SyntaxError` that no `errors.Is` can classify. Below that ceiling the refusal is a `*LimitError`. With `MaxDepth` set above it, a document nested past 10,000 levels is refused as `ErrMalformed` instead, because the tokenizer refuses it before the depth bound is reached.

### What it guarantees

- Nothing is built into the destination unless the whole document passes. A counting pass applies every bound first, the decode then runs into fresh storage, and the destination is assigned only on success. A refusal leaves the destination as it was, including a nil map or slice it points at.
- On success the destination is assigned a copy of the decoded value, so the decoded value must be safe to copy. A type whose `UnmarshalJSON` stores a pointer into its own value, such as `t.P = &t.N`, keeps pointing into the discarded copy. Decode such a type through a pointer, `var p *T` and then `Unmarshal(data, &p, lim)`, so the copy is the pointer and the value keeps its address.
- On success the destination is replaced, not merged, which breaks one pattern on a destination you have already filled. Filling a destination with defaults and decoding a document over them does not work, because a field the document omits becomes the zero value instead of keeping the earlier one. `json.Unmarshal` of `{"a":1}` over `{A:9, B:9}` gives `{A:1, B:9}`, and `Unmarshal` gives `{A:1, B:0}`. Apply your defaults after the decode, or use a `Decoder`. Where an explicit zero must be told apart from an absent field, track presence yourself with a pointer field or a `Decoder` walk, because neither entry point reports which fields the document carried.
- The destination must be a non-nil pointer, or you get `ErrNoDestination` and no byte is read.
- Numbers decode with `UseNumber`, as every `Decoder` walk does, so an integer above 2^53 stays exact in an untyped `any`. A `float64` would round it, and an upstream object id is the one value that cannot be rounded silently.
- Invalid UTF-8 is replaced with U+FFFD in every string value and object name that is decoded into a Go string, as `json.Unmarshal` does. A destination that keeps the encoded bytes, such as a `json.RawMessage` field, keeps the invalid byte until something decodes it into a string. `Unmarshal` takes no view of text validity. Check the bytes yourself when you need byte-exact text.

### Why a repeated key is refused

`Unmarshal` refuses an object that repeats a key, matching keys case-insensitively. This refuses documents that are valid JSON, and valid under RFC 7493, which asks only for exact uniqueness. The reason is the destination, not the document. `json.Unmarshal` matches struct fields case-insensitively, so `{"id":1,"ID":2}` fills one `ID` field with the second value, and nothing downstream can tell which occurrence it came from.

A destination of `map[string]any`, where `id` and `ID` are distinct and nothing is ambiguous, is refused as well. That is the cost of one rule rather than an oversight. For `json.Unmarshal`'s own merge-and-replace handling of a repeated key, use `Object`, `Array` and `Map`.

### Errors

| Error | Cause |
| --- | --- |
| `ErrNoDestination` | The destination was not a non-nil pointer. |
| `*ConfigError`, matching `ErrInvalidLimits` | A negative bound, which is a mistake in your code. |
| `*LimitError`, matching `ErrLimit` | A bound fired. `Kind` names which one and `Offset` says where. |
| `ErrDuplicateKey` | An object repeated a key. |
| `ErrTrailingData` | A second value, or other data, after the top-level value. |
| `ErrMalformed` | The document is not valid JSON. The error gives the byte offset where the last complete token ends, which is at or before the fault. |

The errors in this table never quote document bytes, except the duplicate-key error, which quotes at most 64 bytes of the key. Because the quoted key is cut at 64 bytes, a redactor that matches a secret only whole will not catch a longer secret sent as a member name. If a member name can carry a secret, match `ErrDuplicateKey` with `errors.Is` and log the bare sentinel instead of the error. A failure of the decode itself, such as a type mismatch, is `encoding/json`'s own error returned unchanged, so `errors.As` still finds it. That error can quote the document. Decoding `{"at":"PRIVATE"}` into a `time.Time` field returns a parse error that names `PRIVATE`, and an error from your own `UnmarshalJSON` carries whatever your method put in it. Redact these before you log them.

### What the bound costs

`Unmarshal` makes two passes over the bytes, and most of the second pass's cost is the streaming decoder that `UseNumber` needs. The bound pays for itself on a hostile body: a body of empty objects under the byte cap is refused by the counting pass at element `MaxElements`+1, before anything is built, where `json.Unmarshal` builds every object. `BenchmarkUnmarshalRefusesHostileBody` and `BenchmarkJSONUnmarshalBuildsHostileBody` measure that case.

On a legitimate body, one run on go1.27.4, linux/amd64, decoded an 8,387,832 byte body of records into `[]map[string]any`, six samples per decode. Each figure is the median of the six. The host was loaded, so the times are indicative only. Bytes and allocations varied by less than 0.01% between samples.

| Decode | Time | Bytes allocated | Allocations |
| --- | --- | --- | --- |
| `Unmarshal` | 99.0 ms | 31,365,779 | 219,289 |
| `json.Unmarshal` | 55.2 ms | 13,624,121 | 129,566 |
| `json.Decoder` with `UseNumber` | 73.0 ms | 30,798,012 | 149,513 |
| `json.Decoder` without `UseNumber` | 64.5 ms | 30,405,407 | 129,594 |

`Unmarshal` allocates 2.3 times the bytes of `json.Unmarshal`. Most of that gap is the streaming decoder, which buffers the body: a `json.Decoder` alone allocates 2.2 times the bytes of `json.Unmarshal` with `UseNumber` off. `UseNumber` adds 19,919 allocations on a body of 19,930 numbers, about one per number, each kept as a `json.Number` string. To measure it yourself, run this in the jsonx directory:

```sh
go test -run '^$' -bench 'AtByteBound' -benchmem -count=6
```

A caller moving a whole-value decode from `NewDecoder` and `Decode` to `Unmarshal` pays less than that, because `Decode` already ran the streaming decoder. A second run, with a harness outside this module, decoded typed record slices both ways, `Unmarshal` with `MaxBytes` 8 MiB and `MaxElements` 500,000. Each figure is the median of six samples, on a loaded host:

| Body | Decode | Time | Bytes allocated | Allocations |
| --- | --- | --- | --- | --- |
| 21,790 records, 8,388,291 bytes | `NewDecoder` and `Decode` | 190.3 ms | 40,106,151 | 131,691 |
| 21,790 records, 8,388,291 bytes | `Unmarshal` | 289.6 ms | 46,391,283 | 785,421 |
| 125,000 records, 500,000 elements | `NewDecoder` and `Decode` | 172.5 ms | 52,812,725 | 126,110 |
| 125,000 records, 500,000 elements | `Unmarshal` | 394.8 ms | 60,822,868 | 876,130 |

`Unmarshal` allocates 1.16 and 1.15 times the bytes, and six to seven times the allocations, because the counting pass keeps one string per distinct member name in each object for the duplicate-key check. [How capped decoding works](capped-decoding-internals.md#the-bounded-whole-value-decode) has the counting rule.

## A schema decoder

For a shape you walk yourself, a `Decoder` replaces `json.Unmarshal` with a token walk. This one caps each `items` array at 500 elements and all entries decoded through `Array` or `Map` at 10,000:

```go
type report struct {
	Name  string
	Items []item
}

type item struct {
	ID   int
	Kind string
}

func decodeReport(r io.Reader) (report, error) {
	dec := jsonx.NewDecoder(r, 10_000) // 10,000 entries across Array and Map calls

	var rep report
	err := dec.Object(func(key string) error {
		switch {
		case strings.EqualFold(key, "name"):
			return dec.Decode(&rep.Name)
		case strings.EqualFold(key, "items"):
			var err error
			rep.Items, err = dec.Array(rep.Items, 500, "items", func(it *item) error {
				return dec.Decode(it)
			})
			return err
		default:
			return dec.Skip() // unknown field, never built into a Go value
		}
	})
	if err != nil {
		return report{}, err
	}
	return rep, dec.End() // rejects trailing data, as json.Unmarshal does
}
```

`Array` refuses the element that would cross either bound, so the slice never grows past what you allowed. Match the bound that fired with `errors.Is`:

```go
if errors.Is(err, jsonx.ErrArrayCap) {
	// one array went over its own cap, and the error names it
}
if errors.Is(err, jsonx.ErrElementBudget) {
	// the Array and Map calls went over the shared budget
}
```

To keep only part of a large array, walk it element by element instead of through `Array`, which builds every element into one slice:

```go
if ok, err := dec.Open('['); err != nil || !ok {
	return err
}
for dec.More() {
	var g group
	if err := dec.Decode(&g); err != nil {
		return err
	}
	// keep what you need, drop the rest
}
return dec.Close()
```

Run `Preflight` over the whole body before you decode it to reject a repeated object key:

```go
if err := jsonx.Preflight(bytes.NewReader(body)); err != nil {
	return err // wraps jsonx.ErrDuplicateKey on a repeated key
}
```

`Unmarshal` refuses a repeated key on its own, so a body that goes through it needs no preflight. `Preflight` treats keys that differ only in letter case as repeats, because `json.Unmarshal` can fill one struct field from either. A `Decoder` walk accepts a repeated key and handles it as `json.Unmarshal` does, so `Preflight` is the step that refuses one. [How capped decoding works](capped-decoding-internals.md#duplicate-keys) explains the split.

## API

- `Unmarshal(data, v, lim)` decodes one whole value under `Limits`. `DefaultLimits()` returns the starting bounds, and a zero field takes its default.
- `Limits` carries `MaxBytes`, `MaxElements` and `MaxDepth`. `LimitError` reports which bound fired, as a `Kind` of `KindBytes`, `KindElements` or `KindDepth`, with the configured `Limit` and the byte `Offset`. `ConfigError` names a negative bound.
- `ErrLimit`, `ErrInvalidLimits`, `ErrNoDestination`, `ErrTrailingData`, `ErrMalformed` and `ErrDuplicateKey` match with `errors.Is`.
- `NewDecoder(r, elementBudget)` starts a walk over one JSON value. A budget of zero or less turns the aggregate bound off, so pass a real one. `Next(r)` continues the same budget over the next body of a paginated response. A `Decoder` is not safe for concurrent use.
- `Array`, `Map` and `Object` decode a slice, a Go map and a struct-shaped object with `json.Unmarshal`'s null, empty and repeated-key handling.
- `Decode` reads one value through `json.Decoder.Decode`, outside the caps and the budget. Decode a nested array or map through `Array` or `Map` to bound it. `Skip` discards an unknown field without building it.
- `Open`, `More`, `Key`, `Close`, `End` and `Elements` are the lower-level walk, for shapes the helpers do not cover.
- `Preflight` rejects a body that repeats an object key.
- `ErrElementBudget`, `ErrArrayCap`, `ErrMapCap` and `ErrDuplicateKey` match with `errors.Is`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/jsonx).

## It matches json.Unmarshal on well-formed input

A schema decoder built from these calls returns what `json.Unmarshal` would return. You can rely on these rules:

- A JSON null leaves a struct untouched and sets a slice or a map to nil. An empty array gives an empty slice that is not nil.
- A repeated key merges into a struct field by field and replaces a map entry with a fresh value.
- Matching keys with `strings.EqualFold` gives `json.Unmarshal`'s case-insensitive field matching.
- The decoder runs with `UseNumber`, so skipping a field never rejects a valid number such as `1e1000`. Decoding into an untyped `any` gives a `json.Number`.
- The walk is never looser than the standard library. A fuzz test asserts that it rejects every body `json.Unmarshal` rejects.
- `encoding/json` itself bounds nesting for every walk, `Preflight` included, and the walk accepts exactly the depth `json.Unmarshal` does.
- A repeated-key error quotes at most 64 bytes of the key, so a hostile key cannot fill a log line.

[How capped decoding works](capped-decoding-internals.md) covers each rule and the measured cost.

## Unsupported by design

- An unbounded stream of separate JSON values, such as NDJSON. A `Decoder` reads tokens without holding the whole body, but its caps and budget cover one top-level value, and `End` rejects anything after it. To process a stream, loop over `Decode` yourself.
- Schema validation. Whether a field is required, or a number is in range, stays your check at your decode site.
- Per-key counts. A rule such as "at most N of key X" stays in your decode function, and `Map` passes each key to it for that. The per-container caps and the budget cover the totals.
- Byte limits on a `Decoder` walk. The caps count elements and entries, not bytes, so keep a byte cap on the body to bound one long string, key or number. `Unmarshal` has `MaxBytes` for that.
- Invalid UTF-8. `json.Unmarshal` replaces invalid bytes with the replacement character U+FFFD in the strings it decodes, and so do both jsonx entry points; a destination that keeps the encoded bytes keeps them as they arrived. Check the bytes yourself when you need byte-exact text.
- A build without the `jsontext` package. `Unmarshal` reads its counting pass through `encoding/json/jsontext`, so jsonx does not build under `GOEXPERIMENT=nojsonv2`.
