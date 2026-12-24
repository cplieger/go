# Capped decoding

jsonx decodes untrusted JSON in Go and refuses the element that would cross your cap before it is allocated. Where `Unmarshal` accepts a document, four things differ from `json.Unmarshal`, each stated below: a repeated key is refused, text that is not UTF-8 is refused, numbers decode through `UseNumber`, and the destination is replaced rather than merged.

There are two entry points. `Unmarshal` decodes one whole body under four bounds and needs no walk of your own. A `Decoder` walks the token stream, for a schema decoder you write yourself.

A byte cap on the body does not bound the decode. `{}` is two bytes on the wire and a whole Go value once decoded, so with `json.Unmarshal` a body of empty objects under the cap allocates many times its own size before your code can count anything.

## Why use it

jsonx is built for Go code that decodes JSON from a third-party API or service.

- `Unmarshal` bounds the bytes, the elements at every depth, the nesting depth, and anything after the value, in one call. Nothing is built into your destination unless the whole document passes.
- Each array read through `Array` and map read through `Map` gets its own cap. Both share one element budget, checked before each entry is allocated.
- On that body, jsonx with a cap of 16 refuses the seventeenth object before it is allocated, so the decode costs the cap rather than the body.
- A fuzz test checks every body `Unmarshal` accepts: it is valid JSON for `json.Valid`, its text is valid for `encoding/json/v2`'s default options, and the value matches what a fresh `json.Decoder` with `UseNumber` decodes. A second target checks that a schema walk returns what `json.Unmarshal` returns.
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
- Every string, each object name included, is UTF-8 text, or you get `ErrInvalidUTF8` and nothing is decoded. RFC 8259 §8.1 requires JSON exchanged between systems to be UTF-8, and §8.2 notes that an escaped surrogate with no partner is not text software can rely on, so `Unmarshal` refuses invalid UTF-8 and a lone surrogate such as `"\ud800"`. `json.Unmarshal` replaces both with U+FFFD, so your code would receive text the sender never sent. A valid surrogate pair such as `"\ud83d\ude00"` is one code point and is accepted. The rule covers a destination that keeps the encoded bytes, such as a `json.RawMessage` field, as well.
- A noncharacter, such as U+FFFE, U+FDD0 or U+1FFFF, is valid Unicode and decodes as sent, raw or escaped, in a name or a value. `json.Marshal` writes one unchanged, so a refusal would refuse text a Go encoder produced. A field whose stored text must hold no noncharacter checks that itself.
- An object member that names no field of the struct it decodes into is accepted and dropped, as `json.Unmarshal` does, unless you set `Limits.RefuseUnknownFields`. With it set, such a member is `ErrUnknownField`, at any depth and in a struct reached through a pointer, slice, array or map, and nothing is decoded. A member is known when `json.Unmarshal` would fill a field from it: by its exact JSON name, else case-insensitively, promoted fields of embedded structs included. A field tagged `json:"-"` is unknown under its Go name, a name two embedded fields give at one depth with no single tagged one is unknown, and a field's tag is read as `encoding/json` reads it, so a field whose tag gives no name is known under its Go name only. A map or `any` destination has no unknown members, and a type that decodes itself, such as `json.RawMessage`, is not looked into. Set it in a server decoding request bodies, where a misspelt member would otherwise leave a field at its default without a word. Leave it off when you decode a third party's answers, which gain members over time.

### Why a repeated key is refused

`Unmarshal` refuses an object that repeats a key, because `json.Unmarshal` keeps only one of the values and nothing downstream can tell which occurrence it came from. What counts as a repeat depends on the Go type the object decodes into:

- Into a struct, two names equal under `strings.EqualFold` are a repeat. `json.Unmarshal` matches struct fields case-insensitively, so `{"id":1,"ID":2}` fills one `ID` field with the second value. This refuses documents that are valid JSON, and valid under RFC 7493, which asks only for exact uniqueness.
- Into a map or an `any`, only an exact repeat is refused, because each distinct name is its own key. `{"env":{"http_proxy":"a","HTTP_PROXY":"b"}}` decodes into a `map[string]string` field with both keys. A map with an integer or floating-point key type compares names by value at that type's width, so `"1"` and `"01"` into a `map[int]string` are one key and refused, as are `"16777216"` and `"16777217"` into a `map[float32]string`.
- Into a type that decodes itself, through `UnmarshalJSON` or `UnmarshalText`, such as `json.RawMessage` or `time.Time`, and into anything else `Unmarshal` cannot see into, names equal under `strings.EqualFold` are a repeat. That includes a member no struct field takes, the objects inside it, and a map whose key type unmarshals its own text. This rule refuses every pair of names that differ only in case, but it can still accept two spellings that such a key type stores as one key, such as `"2020-01-02T03:04:05Z"` and `"2020-01-02T03:04:05.0Z"` into a `map[time.Time]string`, and the decode then keeps the second value.

The rule applies at every depth, in subtrees your destination ignores as well. For `json.Unmarshal`'s own merge-and-replace handling of a repeated key, use `Object`, `Array` and `Map`.

### Errors

| Error | Cause |
| --- | --- |
| `ErrNoDestination` | The destination was not a non-nil pointer. |
| `*ConfigError`, matching `ErrInvalidLimits` | A negative bound, which is a mistake in your code. |
| `*LimitError`, matching `ErrLimit` | A bound fired. `Kind` names which one and `Offset` says where. |
| `*OffsetError`, matching `ErrDuplicateKey` | An object repeated a key. `Offset`, which the text also gives, is the opening quote of the repeated member's name, and the error never gives the key. |
| `*OffsetError`, matching `ErrInvalidUTF8` | A string or an object name is not UTF-8. `Offset` is the string's opening quote, and the text gives a byte at or before it. |
| `*OffsetError`, matching `ErrUnknownField` | Under `RefuseUnknownFields`, an object member named no field of its struct. `Offset` is the opening quote of the member's name, the text gives the byte where the name ends, and the error never gives the name. |
| `*OffsetError`, matching `ErrTrailingData` | A second value, or other data, after the top-level value. `Offset` is the first byte after the value that is not whitespace. |
| `*OffsetError`, matching `ErrMalformed` | The document is not valid JSON. `Offset`, which the text also gives, is where the last complete token ends, at or before the fault. |

`Offset` is a byte offset into the document, as `LimitError.Offset` is. Read it with `errors.AsType[*jsonx.OffsetError](err)` instead of parsing the error text. `Preflight` and `Decoder.End` return the same type for a repeated key and for trailing data. A syntax error inside the value they walk is `encoding/json`'s own error, and a read failure after the value is the reader's error, neither of them an `*OffsetError`.

The errors in this table never quote document bytes. A failure of the decode itself is a `*ValueError`: a value its Go type refuses, by `encoding/json`'s kind or range check or by the type's own decode method. Its text is the error inside, `encoding/json`'s or your method's, and `errors.As` and `errors.Is` find that error, while a type assertion on the returned error does not. No refusal in the table above is a `ValueError`, so `errors.AsType[*jsonx.ValueError](err)` tells a refused value from a refused document. The `ValueError` records where `Unmarshal` placed the failure, for `Fault`. That error can quote the document. Decoding `{"at":"PRIVATE"}` into a `time.Time` field returns a parse error that names `PRIVATE`, and an error from your own `UnmarshalJSON` carries whatever your method put in it. Redact these before you log them: [Rendering a decode failure](#rendering-a-decode-failure) renders the standard library's own errors without document bytes.

### What the bound costs

`Unmarshal` makes two passes over the bytes, and most of the second pass's cost is the streaming decoder that `UseNumber` needs. The bound pays for itself on a hostile body: a body of empty objects under the byte cap is refused by the counting pass at element `MaxElements`+1, before anything is built, where `json.Unmarshal` builds every object. `BenchmarkUnmarshalRefusesHostileBody` and `BenchmarkJSONUnmarshalBuildsHostileBody` measure that case.

On a legitimate body, one run on go1.27.5, linux/amd64, decoded an 8,387,832 byte body of records into `[]map[string]any`, six samples per decode. Each figure is the median of the six. The host was loaded, so the times are indicative only. Bytes and allocations varied by less than 0.01% between samples.

| Decode | Time | Bytes allocated | Allocations |
| --- | --- | --- | --- |
| `Unmarshal` | 68.9 ms | 30,886,213 | 179,425 |
| `json.Unmarshal` | 39.1 ms | 13,624,271 | 129,566 |
| `json.Decoder` with `UseNumber` | 57.0 ms | 30,797,645 | 149,513 |
| `json.Decoder` without `UseNumber` | 58.5 ms | 30,405,304 | 129,594 |

`Unmarshal` allocates 2.3 times the bytes of `json.Unmarshal`. Most of that gap is the streaming decoder, which buffers the body: a `json.Decoder` alone allocates 2.2 times the bytes of `json.Unmarshal` with `UseNumber` off. `UseNumber` adds 19,919 allocations on a body of 19,930 numbers, about one per number, each kept as a `json.Number` string. To measure it yourself, run this in the jsonx directory:

```sh
go test -run '^$' -bench 'AtByteBound' -benchmem -count=6
```

A caller moving a whole-value decode from `NewDecoder` and `Decode` to `Unmarshal` pays less than that, because `Decode` already ran the streaming decoder. A second run, with a harness outside this module, decoded typed record slices both ways, `Unmarshal` with `MaxBytes` 8 MiB and `MaxElements` 500,000. Each figure is the median of six samples, on a loaded host:

| Body | Decode | Time | Bytes allocated | Allocations |
| --- | --- | --- | --- | --- |
| 21,790 records, 8,378,041 bytes | `NewDecoder` and `Decode` | 43.4 ms | 27,724,912 | 21,840 |
| 21,790 records, 8,378,041 bytes | `Unmarshal` | 68.3 ms | 28,780,280 | 152,599 |
| 125,000 records, 500,000 elements | `NewDecoder` and `Decode` | 96.3 ms | 39,175,527 | 60 |
| 125,000 records, 500,000 elements | `Unmarshal` | 190.0 ms | 45,185,819 | 750,081 |

`Unmarshal` allocates 1.04 and 1.15 times the bytes. Nearly all of its allocations are the counting pass's duplicate-key check, which keeps two strings for each member name of an object decoded into a struct, the name and its folded form, and one for each member name of an object decoded into a map. The decoder allocates almost nothing on the second body because it matches field names without building them, and `encoding/json` reuses one string for each repeated string value of 2 to 256 bytes. [How capped decoding works](capped-decoding-internals.md#the-bounded-whole-value-decode) has the counting rule.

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

`Unmarshal` refuses a repeated key on its own, so a body that goes through it needs no preflight. `Preflight` sees no destination type, so it treats keys that differ only in letter case as repeats, because `json.Unmarshal` can fill one struct field from either. A `Decoder` walk accepts a repeated key and handles it as `json.Unmarshal` does, so `Preflight` is the step that refuses one. [How capped decoding works](capped-decoding-internals.md#duplicate-keys) explains the split.

## Rendering a decode failure

`Fault(err, dst)` renders a decode failure as a `*DecodeFault` that holds no document bytes, for a log line or a body you send to a third party. Pass the type you decoded into as `dst`, such as `reflect.TypeFor[T]()`. `Fault` follows pointers on both sides, so `T` and `*T` give the same answer. It answers false for an error it does not read, such as a reader's, and you keep your own fallback text, which must not quote `err` either.

```go
if f, ok := jsonx.Fault(err, reflect.TypeFor[report]()); ok {
    slog.Warn("report refused", "class", f.Class, "at_byte", f.Offset, "path", f.Path(nil))
}
```

It reads a `*ValueError` first, then these errors in the table's order, through `errors.AsType`, so a wrapped error is found:

| Error | `Class` | Path from | `Offset` |
| --- | --- | --- | --- |
| `Unmarshal`'s `*ValueError` | the class of the error it wraps, below | where `Unmarshal` placed it, else none | the byte after the refused token in the whole document, else -1 |
| `encoding/json/v2`'s `*json.SemanticError` | `ErrUnknownField` for an unknown member, else `ErrWrongKind` | `JSONPointer` | where the value starts |
| `jsontext`'s `*SyntacticError` | `ErrDuplicateKey` for a repeated name, else `ErrMalformed` | `JSONPointer` | where the fault starts |
| `encoding/json`'s `*UnmarshalTypeError` | `ErrWrongKind` | `Field` | the byte after the value |
| `encoding/json`'s `*SyntaxError` | `ErrMalformed` | none | where it stopped |
| `*OffsetError` | its sentinel | none | its `Offset` |
| `*LimitError` | `ErrLimit` | none | its `Offset` |

The class for one document can depend on the decoder: `Unmarshal` reports invalid UTF-8 and trailing data as `ErrInvalidUTF8` and `ErrTrailingData`, while `encoding/json/v2` reports both as `ErrMalformed`, because `jsontext` exports neither cause.

`ErrWrongKind` is the class of a value its Go type refuses: a JSON kind the type does not take, such as a string for an `int`, or a value of the right kind it cannot hold, such as `1.5` for an `int` or a string a `time.Time` cannot parse. `Want` and `Got` then name the JSON kind the type takes and the kind the document sent, each `string`, `number`, `object`, `array`, `boolean` or `null`. Either is empty where it is not known, such as `Want` for a type that decodes its own JSON, or for a type that takes more than one kind: a `json.Number` takes a number or a numeric string, and a `[]byte` takes base64 text or an array of numbers. They are equal when the kind fits and the value does not.

`Error()` reads `<class>[ at byte <offset>][ in <path>][: want <kind>, got <kind>]`, such as `jsonx: value does not fit its Go type at byte 32 in items[0].tags[*]: want number, got string`. It gives the offset only when it is not -1 and the kinds only when both are known and differ.

### The path

`Path(mapKey)` walks the failure's tokens through `dst` as `json.Unmarshal` fills it:

- A struct member renders by its declared JSON name, dot-joined, so a member sent as `NAME` that fills the field `name` renders `name`.
- An array or slice index renders as `[n]`.
- A map element renders as `[*]`, because its key is document text. Pass a hook, `func(key string) (string, bool)`, to name a key you are allowed to show: it is given each key in turn and answers the text to write between the brackets, or false to end the path before that element.
- The path ends at the first token `dst` does not declare: anything under an interface such as `any`, anything inside a type that decodes its own JSON, and anything inside a struct with a field whose `json` tag is not plain. A plain tag is `-`, `-,`, or a valid UTF-8 name, possibly empty, with no `,` `\` `'` `"` or backtick, then at most one each of `,omitempty`, `,omitzero` and `,string`. A tag can change the field a name fills, through `case:`, `embed`, a quoted name or a missing comma before an option, or be one `encoding/json/v2` refuses, such as one with `format:` or a repeated option. Either way the struct is opaque: a spelling `Fault` does not know costs a path and never names a key. A field `encoding/json` never reads, such as an unexported one other than an embedded struct, does not count. An unknown member's path is the object holding it, so a member sent as `Hosts` where only `hosts` is declared, refused by `encoding/json/v2`'s case-sensitive match, is placed at its object and never at `hosts`.
- A type refusal from `Unmarshal`'s decode is placed by `Unmarshal` itself: it walks the document to the token the refusal names and takes that token's exact pointer, so the path goes below any map and hands a hook a dotted key whole. A method decoding its own value returns an error relative to that value, which `encoding/json` labels as its own, so `Unmarshal` places a refusal only when no value of the document reaches a type that decodes itself, other than the standard library's `time.Time`, `json.RawMessage` (which is `jsontext.Value`), `json.Number`, `netip.Addr`, `netip.AddrPort`, `netip.Prefix`, `big.Int`, `big.Float` and `big.Rat`, pointers to them included. Every struct the document reaches must also have plain tags, unless nothing it holds decodes itself, and every map's key type must decode by default or be one of that set. A struct with a tag that is not plain still ends the path, so such a refusal can keep its offset with no path. `Fault` uses the placement only when `dst` and the type `Unmarshal` decoded into are the same type once pointers are followed on both, so `T`, `*T` and `**T` get the same path. Any other failure of `Unmarshal`'s decode, such as one your own `UnmarshalJSON` returned, has no path and `Offset` -1, whatever coordinates its error carries.
- For an error `encoding/json` returned itself, `Struct` names the type a field is relative to, and an error a method's own nested decode returned carries `dst`'s name too. `Fault` places such an error only when `Struct` names `dst`'s type and `dst` holds no interface and no type that decodes itself outside that fixed set, pointers to them included. The check compares bare type names, so an inner type sharing `dst`'s name can give a path from the wrong root.
- A `jsontext` syntax error's pointer follows the document alone, which can hold an object where `dst` has a list or a list where it has a map. Its path keeps only the members `dst` declares under the very names the document sent, and ends before an index, a member whose name an index could be, such as `0`, a map key or a name matched by case.
- The path is empty when the failure is at the top-level value or cannot be placed.

`encoding/json` joins `Field` with dots, writes `~` and `/` in each name as `~0` and `~1`, and writes an index as digits. `Fault` undoes the escapes, so a hook is handed a key as the document sent it, such as `a/b`. `Field` does not say where a map key holding a dot ends, so `Fault` never splits a key and never reads its digits as an index:

- Under a map of values with no members or elements, such as `map[string]int` or `map[string]time.Time`, the key is the rest of the field.
- Under any other map, such as `map[string]item`, `map[string][]int` or `map[string]any`, the path ends at the map. So does a key the map's key type can refuse, such as `x` for a `map[int]string`. An integer key names its element when the key type takes it, such as `42`, `0042`, `+42` or `null`, and `dst` holds no interface and no type that decodes its own JSON, whose decode can return an error for another map under the same `Field`.
- A declared name can hold a dot too. `Fault` tries each run of tokens up to the most dots a declared name of that struct holds. Where one run names a member, the path goes through it. Where several do, the path goes through the one whose remainder walks to the Go type the error names, when the failure can lie under no other. Otherwise, such as for a field `a.b` beside a map field `a`, the path ends before them, so a hook is never handed a wrong key.

For a given `dst`, the walk's cost grows with the length of `Field` and no faster, and it never recurses. `encoding/json/v2` names each token of a semantic error exactly, so its paths go below any map.

### A time.Time that does not parse

`encoding/json` returns the error of a type's own JSON or text decode method bare, with no field and no offset, so `Fault` answers false for it and you keep your own handling of that case. A `time.Time` that does not parse is the common instance: its `*time.ParseError` comes back bare, and so does a `netip.Addr`'s error. `encoding/json/v2` wraps the same failure in a `*json.SemanticError` with its pointer, so `Fault` gives it a path and the class `ErrWrongKind`. jsonx's `Unmarshal` decodes through `encoding/json`, so its failures of this kind carry the same bare error, and `Fault` answers false for them too.

Such an error's own text can quote the value, as a `*time.ParseError`'s does, which is why `Fault` never renders the error it wraps and your fallback must not quote it either.

`encoding/json` also reports a string a `json.Number` refuses with no field and offset 0, so its `DecodeFault` has the class `ErrWrongKind` and no path, and through `Unmarshal` its `Offset` is -1.

## API

- `Unmarshal(data, v, lim)` decodes one whole value under `Limits`. `DefaultLimits()` returns the starting bounds, and a zero field takes its default.
- `Limits` carries `MaxBytes`, `MaxElements`, `MaxDepth` and `RefuseUnknownFields`. `LimitError` reports which bound fired, as a `Kind` of `KindBytes`, `KindElements` or `KindDepth`, with the configured `Limit` and the byte `Offset`. `OffsetError` carries the byte `Offset` of a refusal at a position and unwraps to its sentinel. `ValueError` is a failure of the decode and unwraps to the decoder's or the method's error. `ConfigError` names a negative bound.
- `ErrLimit`, `ErrInvalidLimits`, `ErrNoDestination`, `ErrTrailingData`, `ErrMalformed`, `ErrDuplicateKey`, `ErrInvalidUTF8` and `ErrUnknownField` match with `errors.Is`.
- `NewDecoder(r, elementBudget)` starts a walk over one JSON value. A budget of zero or less turns the aggregate bound off, so pass a real one. `Next(r)` continues the same budget over the next body of a paginated response. A `Decoder` is not safe for concurrent use.
- `Array`, `Map` and `Object` decode a slice, a Go map and a struct-shaped object with `json.Unmarshal`'s null, empty and repeated-key handling.
- `Decode` reads one value through `json.Decoder.Decode`, outside the caps and the budget. Decode a nested array or map through `Array` or `Map` to bound it. `Skip` discards an unknown field without building it.
- `Open`, `More`, `Key`, `Close`, `End` and `Elements` are the lower-level walk, for shapes the helpers do not cover.
- `Preflight` rejects a body that repeats an object key.
- `ErrElementBudget`, `ErrArrayCap`, `ErrMapCap` and `ErrDuplicateKey` match with `errors.Is`.
- `Fault(err, dst)` renders a decode failure as a `*DecodeFault`, with its `Class`, `Offset`, `Want` and `Got`, its `Path(mapKey)` and its `Error()` text. `ErrWrongKind` is its class for a value its Go type refuses.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/jsonx).

## It matches json.Unmarshal on well-formed input

A schema decoder built from these calls returns what `json.Unmarshal` would return. You can rely on these rules:

- A JSON null leaves a struct untouched and sets a slice or a map to nil. An empty array gives an empty slice that is not nil.
- A repeated key merges into a struct field by field and replaces a map entry with a fresh value.
- Matching keys with `strings.EqualFold` gives `json.Unmarshal`'s case-insensitive field matching.
- The decoder runs with `UseNumber`, so skipping a field never rejects a valid number such as `1e1000`. Decoding into an untyped `any` gives a `json.Number`.
- The walk is never looser than the standard library. A fuzz test asserts that it rejects every body `json.Unmarshal` rejects.
- `encoding/json` itself bounds nesting for every walk, `Preflight` included, and the walk accepts exactly the depth `json.Unmarshal` does.
- A repeated-key error gives the byte where the repeated name starts and never the key, so a member name cannot reach a log line.

[How capped decoding works](capped-decoding-internals.md) covers each rule and the measured cost.

## Unsupported by design

- An unbounded stream of separate JSON values, such as NDJSON. A `Decoder` reads tokens without holding the whole body, but its caps and budget cover one top-level value, and `End` rejects anything after it. To process a stream, loop over `Decode` yourself.
- Schema validation. Whether a field is required, or a number is in range, stays your check at your decode site.
- Per-key counts. A rule such as "at most N of key X" stays in your decode function, and `Map` passes each key to it for that. The per-container caps and the budget cover the totals.
- Byte limits on a `Decoder` walk. The caps count elements and entries, not bytes, so keep a byte cap on the body to bound one long string, key or number. `Unmarshal` has `MaxBytes` for that.
- Invalid UTF-8 in a `Decoder` walk or `Preflight`. `json.Unmarshal` replaces invalid bytes with the replacement character U+FFFD in the strings it decodes, and so does a `Decoder`, because it matches `json.Unmarshal`; a destination that keeps the encoded bytes keeps them as they arrived. Use `Unmarshal` when text must be UTF-8.
- A build without the `jsontext` package. `Unmarshal` reads its counting pass through `encoding/json/jsontext`, so jsonx does not build under `GOEXPERIMENT=nojsonv2`.
