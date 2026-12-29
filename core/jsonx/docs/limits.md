# Reading a whole document

This page describes `Unmarshal`, for a developer who decodes an answer or a request that somebody else wrote.

`Unmarshal(data, v, lim)` checks the document against your limits first and builds nothing until it has passed. Then `encoding/json/v2` decodes it. On success `*v` is replaced, not merged into. On a failure it is as it was.

## Limits

| Field | Default | What it bounds |
| --- | --- | --- |
| `MaxBytes` | 8 MiB | The length of the document, checked before anything is read |
| `MaxElements` | 100,000 | Every array element and object member at every depth, also in parts your type ignores |
| `MaxDepth` | 64 | How many objects and arrays are open at once |
| `RefuseUnknownFields` | false | An object member that no field of your struct takes is refused. Set it for request bodies |
| `RefuseNullItems` | false | A `null` in an array whose Go elements cannot be null is refused, at any depth. Without it, Go makes a 0 or an empty value of the `null`. An element with an `UnmarshalJSON` of its own gets its `null` |

Zero means the default, and there is no value for "no limit". A negative limit fails with `ErrConfig`. Set the limits from what the document can honestly hold, not from what your server can bear. They are looked at first, so a document over a limit says so, whatever else is wrong with it. A document that is not JSON, holds a broken text or repeats a name says that next, and only then come your types.

## Rules

The rules are those of `encoding/json/v2`:

- A name counts as it is written. A field tagged `id` does not take `ID`.
- A name that comes twice in one object is refused, also in a map, in an `any` and in a part you keep as `jsontext.Value`. `A` and `a` are two names.
- A number in quotes does not fit an `int`, unless the tag says `,string`. Use a field type of jsonx for an API that sends both.
- A string that is not Unicode text is refused: invalid UTF-8, or half of a surrogate pair.
- A `time.Duration` is refused, because Go has no form for it yet. Take an `int64`, or a type of your own that decodes itself.
- The option `,string` is for numbers. On a `string` or a `bool`, every value is refused.
- An array takes exactly its length, and a `[4]byte` takes base64, not a list of numbers.
- The key of a `map[int]T` is written as Go writes the number: `1`, not `01`.
- A mistake in a struct refuses every document, an empty one too: a tag on a field that is not exported, or two fields with one name. The error below the `*Error` names the field. A struct that embeds a type that is not exported under a tag of its own, as in ``inner `json:"tagged"` ``, panics at the first document under `RefuseNullItems`. Give the field a name of its own.
- A `[]byte` takes base64 in one line. A text with line breaks in it, as GitHub sends for a file, needs a `string` and `encoding/base64`.

One thing differs: a number decoded into an `any` is a `json.Number`, because a `float64` rounds an integer above 2^53.

To find the names an API writes in another way than your struct, decode an answer you recorded with `json.Unmarshal` and with `jsonx.Unmarshal`, and compare the two values. A field that only the second leaves empty has a tag that is not written as the API writes it.

## Refusals

Every refused document is an `*Error`. Its `Kind` is one of:

| Kind | The document |
| --- | --- |
| `malformed` | is not JSON |
| `invalid_utf8` | holds a name or a string that is not Unicode text |
| `duplicate_name` | has a name twice in one object |
| `trailing_data` | goes on after its value |
| `unknown_field` | has a member no field takes, under `RefuseUnknownFields` |
| `wrong_type` | has a value its Go type does not take or cannot hold |
| `null_item` | has a `null` in such an array, under `RefuseNullItems` |
| `too_long`, `too_many_elements`, `too_deep` | is over a limit, which `Limit` holds |

- `Offset` is the first byte of what was refused, and the closing bracket for an array of the wrong length. It is -1 where a type that decodes itself failed with an error that does not say where in the document.
- `Path` names the place by the names your types declare, such as `items[2].tags[*]`. The key of a map is text of the document and reads `[*]`. Pass `Path` a function to show the keys you know to be harmless. The path ends above a field tagged `case:ignore` and above a type that decodes itself.
- `Want` and `Got` are the JSON kinds of a `wrong_type`, such as `number` and `string`.
- `errors.As` finds the error of a type that decodes itself, such as a `*ParseError`. That error's own text can quote the document, so log the `*Error`.

The text of an `*Error` holds nothing of the document, whatever verb prints it.

A body that broke off on the way reads as `malformed`. Check the error of the read before you decode.

## Reading a stream

`Unmarshal` takes a whole document. For one that is too long to hold, use Go's own packages. This reads a long list one item at a time and skips the rest. It has no limits of its own: hand it a reader that ends after the bytes you allow, such as `http.MaxBytesReader`, and count the items in the loop. The depth ends at 10,000.

```go
type items struct{}

func each(r io.Reader, use func(item) error) error {
    read := jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, _ *items) error {
        if dec.PeekKind() != '[' {
            return errors.New("items is not a list")
        }
        if _, err := dec.ReadToken(); err != nil {
            return err
        }
        for dec.PeekKind() != ']' {
            var it item
            if err := jsonv2.UnmarshalDecode(dec, &it); err != nil {
                return err
            }
            if err := use(it); err != nil {
                return err
            }
        }
        _, err := dec.ReadToken()
        return err
    })
    var doc struct {
        Items items `json:"items"`
    }
    return jsonv2.UnmarshalRead(r, &doc, jsonv2.WithUnmarshalers(read))
}
```

To check a document without decoding it, call `jsontext.Value(data).IsValid()`. It looks at the grammar, the text and doubled names. To read an object member by member, decode it into a `map[string]jsontext.Value` and look at each value's `Kind()` before you use it.
