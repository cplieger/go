# Property-test arbitraries

This page describes the optional fast-check module wiregen can write. It is for a developer who wants property tests over every wire type without writing one generator per type by hand.

## The module

`WithArbitraries(true)` writes `arbitraries.gen.ts`, a [fast-check](https://fast-check.dev) arbitrary for each registered type and enum, plus a lookup table. The arbitraries come from the same parsed model as the decoders:

```ts
export const arbUser: fc.Arbitrary<User> = arbModel.User;
export const arbStatus: fc.Arbitrary<Status> = fc.constantFrom("active", "banned");
export const ARBITRARY_BY_TYPE: globalThis.Record<string, fc.Arbitrary<unknown>> = { User: arbUser, ... };
```

The module imports fast-check's named exports as the namespace `fc` from `"fast-check"`, since fast-check 5 has no default export.

Each `arb<Type>` draws the form its type's TypeScript name declares ([Null and presence](type-mapping.md#null-and-presence)): a type an answer carries draws its answer form, and a type only a request carries draws its request form. A type that crosses both ways and has a request form of its own, `<Type>Input`, keeps `arb<Type>` for its answer form; the request forms that hold it draw `<Type>Input` inside the module, which exports no arbitrary for it.

A property test iterates the table instead of keeping one arbitrary per type by hand, a list that can fall behind the registry without anyone noticing. It can also assert that every exported decoder has a row. An enum's row and the row of a type only a request carries have no decoder.

## How values are drawn

An answer form's draws pass its generated decoder. A request form's draws are values of its emitted type that keep its presence and `null` rules, its union cases and the value rules below.

- An enum draws from its registered values, which is what `reqOneOf` accepts.
- A field a `wiregen:"const=<value>"` tag pins draws that value alone.
- A number is finite, because `reqNum` rejects `NaN` and `Infinity` and JSON cannot spell them.
- A `[]byte` is a base64 string.
- A `time.Time` is RFC 3339 text, as `toISOString` writes a date in the years 0000 to 9999, which Go's `time.Time` reads.
- A `json.RawMessage` is any JSON value.
- A slice or a map is a small collection over its element's arbitrary.
- An integer draws within its kind's range, narrowed by its `Range` when it declares one. A string draws within its `Bytes`, and a slice within its `Count`, with distinct items when it is a set (`Set()`). A `json:",string"` field draws text matching its JSON grammar, an integer's within its kind's range and `Range`.
- A union draws from any of its cases, the tag fixed to the case's value.

## Properties of the module

- Every form is tied through one `fc.letrec`, so a self reference resolves, and so does a mutual cycle such as `A` holding a `B` that holds an `A`. A form that can reach itself draws from `fc.oneof` with `maxDepth: 5`. Its first branches are leaves: a recursive field the form may leave out is absent, one it may send as `null` is `null`, a recursive collection is empty, or, when its `Count` needs items, holds that least number of items that end the same way, and a recursive struct the form requires keeps its own capped draw. A union's first leaf is the case wiregen finds ends first. Every `fc.array`, `fc.uniqueArray` and `fc.dictionary` the module draws a collection with, and every such `oneof`, share one `depthIdentifier`, so depth counts across the whole model. At depth 5 a recursive form is forced to its leaf.
- An optional field is absent, never set to `undefined`. `fc.record`'s `requiredKeys` lists the required fields. The two are the same to JSON, and absence is the only one assignable to the emitted `key?: T` under `exactOptionalPropertyTypes`.
- A map key is any string, `"__proto__"` included, which the decoders keep as an own property. An integer key with no `AppendText` or `MarshalText` on its value is the decimal text of an integer within its kind, drawn as a bigint, as encoding/json writes it.
- A member or element the form declares nullable is drawn as `null` some of the time, and a member the form may leave out is absent some of the time.
