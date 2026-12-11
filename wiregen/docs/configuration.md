# Options and fields

This page lists every option `Registry.Generate` takes, every field of the `Registry`, and the helper types, for a developer writing a generator program. The registry holds what to generate, and the options say how and where to write it.

## Options

Options apply in the order you pass them, and a later option for the same setting wins.

| Option | Default | Description |
| --- | --- | --- |
| `WithTSDir(dir string)` | _(unset)_ | Writes the TypeScript files under `dir`, each by its fixed name (see [Generated files](generated-files.md#what-generate-writes)); without it no TypeScript is written. The files are written through an `os.Root` there, so a symlink cannot redirect one outside. A run sets it, `WithOpenAPIFiles`, or both. |
| `WithArbitraries(write bool)` | off | With `true`, writes the fast-check arbitraries module, `arbitraries.gen.ts`. See [Property-test arbitraries](arbitraries.md). |
| `WithOpenAPIFiles(paths ...string)` | _(unset)_ | Writes the OpenAPI 3.1 document at each path, relative to the working directory and outside the TS directory's confinement, in the same pass as any TypeScript files. `Registry.OpenAPI` must name a title and a version. Required with a `Table`. |
| `WithDeadsetEdges(targetRoot string)` | _(unset)_ | Writes the [deadset](https://github.com/cplieger/deadset) edges file in `targetRoot`, relative to the working directory, which must contain the TS directory unless `WithDeadsetEdgesFile` moves the file, and, when a type or an enum is registered, a Go package that gets an edge: one of theirs, or one declaring a struct they embed, directly or through another embed. See [Deadset edges file](generated-files.md#deadset-edges-file). |
| `WithDeadsetEdgesFile(path string)` | `targetRoot/deadset-edges.json` | Writes the `WithDeadsetEdges` file at `path`, relative to the working directory, instead. The TS directory must then lie below the file's directory, and the Go packages are still found in `targetRoot`. Refused without `WithDeadsetEdges`. See [Writing into another tree](generated-files.md#writing-into-another-tree). |
| `WithRequireJSONTags(require bool)` | off | With `true`, makes an exported field without a `json` tag a generation error naming its path. Otherwise such a field takes its Go name, as `encoding/json` gives it. |

The generated files import each other as `./<name>.js`, the name TypeScript resolves to the `.ts` file, and the client imports its transport as `@cplieger/reactive/fetch`. An OpenAPI document or edges file at the path of another output, however spelled, through a symlink or differing only in case, is refused before anything is written.

## Registry fields

| Field | Type | Description |
| --- | --- | --- |
| `Table` | `*httpwire.Table` | An app's table as `httpwire.Derive` answers it. Each row generates one operation and its events, with `httpwire.Envelope` as every error body, so `Events` stays empty beside it, and `WithOpenAPIFiles` is required. A registry with no `Table` writes no client. See [Generating from an httpwire table](http-client.md#generating-from-an-httpwire-table). |
| `Types` | `[]Type` | Structs, and named maps (see [Type mapping](type-mapping.md#named-maps)), or instantiations of generic ones (see [Generic types](type-mapping.md#generic-types)), to generate types, decoders and schemas for. Every struct or named map a row, event, union or listed type reaches through its fields, at any depth, joins them without being listed, so `Types` lists only roots nothing else reaches. |
| `Enums` | `[]EnumRef` | Enums, each registered with `StringEnum[T]()` or `TextEnum[T]()`. See [Type mapping](type-mapping.md#enums). |
| `Unions` | `[]Union` | Registered structs tagged by one field. See [Type mapping](type-mapping.md#unions). |
| `Events` | `[]Event` | The named frames of a registry with no `Table`. A non-empty list writes the events module. A `Table`'s stream rows give their own. |
| `OpenAPI` | `OpenAPIInfo` | The document's title, version and description. Its security schemes are the `Table`'s `Schemes` that rows name, each row's requirements its `Access.Schemes`. |
| `Constants` | `[]Const` | Integer constants to write into the constants file. |

Types and enums are keyed by bare Go name, which is also their TypeScript name, so one name registered or reached from two packages is refused, naming both: rename one. A Go name TypeScript reserves, such as `object` or `let`, is refused too: rename the Go type. An instantiation whose derived name another registered type, enum or instantiation takes is refused too: rename the declared type, or register a named type in place of the instantiation. `Generate` reads the registry and never modifies it, so one `Registry` can be generated more than once.

## Helper types

```go
// Type names a registered Go type by package path and name. An
// instantiation of a generic type is named as reflect names it
// (List[example.com/wire.Peer]) and generates under its derived name
// (docs/type-mapping.md "Generic types").
type Type struct {
    PkgPath string
    Name    string
}

// TypeRef names T; TypeOf names a reflect.Type. An unnamed type yields a
// Type Generate refuses.
func TypeRef[T any]() Type
func TypeOf(t reflect.Type) Type

// EnumRef registers an enum by its type; build it with StringEnum or TextEnum.
type EnumRef struct {
    Wire func(value uint64) (string, error) // nil for a string enum
    Type Type
}
func StringEnum[T ~string]() EnumRef
func TextEnum[T interface{ ~uint8; encoding.TextMarshaler }]() EnumRef

// Union tags Type by its Tag field; each Cases key is a tag value listing the
// other fields that case allows, all by wire name. Payload names a
// json.RawMessage field whose type PayloadTypes gives per case. Required
// lists, per case, the fields that case always sends. Type's own Cases()
// (tag string, cases map[string]reflect.Type) must agree with all of it.
type Union struct {
    Cases        map[string][]string
    PayloadTypes map[string]Type     // every Cases key; the zero Type: no payload
    Required     map[string][]string // Cases keys; nil: each field keeps its own rule
    Type         Type
    Tag          string
    Payload      string // "": no typed payload
}

// Event is one named frame of an event-stream endpoint.
type Event struct {
    Data Type
    Name string
}

// OpenAPIInfo is the document's info object; its security schemes are
// the Table's Schemes its rows name.
type OpenAPIInfo struct {
    Title, Version, Description string
}

type Const struct {
    TSName string
    Value  int
}
```
