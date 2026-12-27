# Property-test arbitraries

This page describes the optional fast-check module wiregen can write. It is for a developer who wants property tests over every wire type without writing one generator per type by hand.

## The module

`WithArbitraries(true)` writes `arbitraries.gen.ts`, a [fast-check](https://fast-check.dev) arbitrary for each registered type and enum, plus a lookup table. The arbitraries come from the same parsed model as the decoders:

```ts
export const arbUser: fc.Arbitrary<User> = arbModel.User;
export const arbStatus: fc.Arbitrary<Status> = fc.constantFrom("active", "banned");
export const ARBITRARY_BY_TYPE: globalThis.Record<string, fc.Arbitrary<unknown>> = { User: arbUser, ... };
```

The module imports fast-check's named exports as the namespace `fc` from `"fast-check"`, since fast-check 5 has no default export. It is tested with fast-check 5 (`wiregen/_ts`'s lockfile pins the version).

Each `arb<Type>` draws the form its type's TypeScript name declares ([Null and presence](type-mapping.md#null-and-presence)): a type an answer carries draws its answer form, and a type only a request carries draws its request form. A type that crosses both ways and draws apart in a request keeps `arb<Type>` for its answer form; the request forms that hold it draw its request entry, `"<Type>.request"` inside the module, which exports no arbitrary for it. That entry is typed `<Type>Input` where the request form is declared apart, `<Type>` where only its draws differ, such as a raw member a request never sends as `null`, and `unknown` for a type a request reaches only through a raw member a union case types.

A property test iterates the table instead of keeping one arbitrary per type by hand, a list that can fall behind the registry without anyone noticing. It can also assert that every exported decoder has a row. An enum's row and the row of a type only a request carries have no decoder.

## How values are drawn

This section is the one statement of the rules the draws keep and of their limits. An answer form's draws pass its generated decoder. A request form's draws are what httpwire's binder takes: they keep the form's presence and `null` rules, its union cases and the value rules below.

- An enum draws from its registered values, which is what `reqOneOf` accepts.
- A field a `wiregen:"const=<value>"` tag pins draws that value alone.
- A number is finite, because `reqNum` rejects `NaN` and `Infinity` and JSON cannot spell them: a `float32` within float32's range, a `float64` or `json.Number` any finite double.
- An integer draws within its kind's range, narrowed by its `Range` when it declares one. A string is any Unicode scalar text. One with `Bytes` draws its least bytes, its most, or what fast-check's size gives, every draw in bounds: scalars of drawn widths that fit, then one drawn ASCII scalar repeated up to that draw's least, the most for a draw at the top.
- A `[]byte` is a base64 string.
- A `time.Time` is RFC 3339 text, as `toISOString` writes a date in the years 0000 to 9999, which Go's `time.Time` reads.
- A `json:",string"` field draws its value as encoding/json writes it inside the string: an integer's decimal text within its kind's range and `Range`, a `json.Number`'s number text by the JSON grammar, and a float's, string's, enum member's or bool's JSON encoding.
- A `json.RawMessage` is any JSON value, except that a request never sends a pointer member's `null`, which the binder reads as absent and refuses.
- A slice or a map is a small collection over its element's arbitrary. A slice draws within its `Count`. A set (`Set()`) draws distinct items by construction, within its `Count` and no more of them than its element has values: a bool's two and an enum's members as a subset; an integer within its `Range` or a text within its `Bytes` as its own draws, topped up to the drawn length with the lowest values in the element's order the draws missed, so a set at its capacity draws every member.
- A map key is any string, unless its type names a domain: a registered enum's values, text within its `Bytes`, or the instants of a `time.Time`. An integer key with no `AppendText` or `MarshalText` is the decimal text of an integer within its kind and `Range`, drawn as a bigint, as encoding/json writes it.
- A union draws from any of its cases, the tag fixed to the case's value. In a request, a case sends its typed payload as its case struct's member reads it, so a member with no pointer and no omit option is always sent. A member the union holds as raw JSON and a case types otherwise draws, in a request, as that case's member decodes, such as a quoted number or a struct's request form; where wiregen cannot plan that member, `Generate` refuses the registry with arbitraries on ([What Generate refuses](type-mapping.md#what-generate-refuses)).

Limits: these draws can still be refused, and a property test filters or skips them.

- A key or value type with its own `UnmarshalText` may refuse text within its declared domain, and two keys that decode to one value make a duplicate key.
- A drawn body can pass a row's `MaxBody`, such as a text drawn at the top of a large `Bytes`, which the binder refuses with `413`. A `Bytes` end past 536,870,888 bytes, the longest string V8 holds, makes a draw at that end throw `RangeError`.
- A slice or a set draws at least its `Count`'s least items, so a large least makes every draw that long, and one past what a JavaScript array or `Set` holds makes every draw fail.
- Except for a `time.Time` key, whose schema the document gives as `propertyNames`, the generated types and document state neither a text key's domain nor a raw member's case type: such a key is a `string` and such a member `unknown` in TypeScript, and both are unconstrained in the document.

## Properties of the module

- Every form is tied through one `fc.letrec`, so a self reference resolves, and so does a mutual cycle such as `A` holding a `B` that holds an `A`. A form that can reach itself draws from `fc.oneof` with `maxDepth: 5`. Its first branches are leaves: a recursive field the form may leave out is absent, one it may send as `null` is `null`, a recursive collection is empty, or, when its `Count` needs items, holds that least number of items that end the same way, and a recursive struct the form requires keeps its own capped draw. A union's first leaf is the case wiregen finds ends first. Every `fc.array` and `fc.dictionary` that can hold a form, and every capped `oneof`, share one `depthIdentifier`, so depth counts across the whole model. At depth 5 a recursive form is forced to its leaf.
- An optional field is absent, never set to `undefined`. `fc.record`'s `requiredKeys` lists the required fields. The two are the same to JSON, and absence is the only one assignable to the emitted `key?: T` under `exactOptionalPropertyTypes`.
- A map key can be `"__proto__"`, which the decoders keep as an own property.
- A member or element the form declares nullable is drawn as `null` some of the time, and a member the form may leave out is absent some of the time.
