# Options and fields

This page lists every option `Registry.Generate` takes, every field of the `Registry`, and the helper types, for a developer writing a generator program. The registry holds what to generate, and the options say how and where to write it.

## Options

Options apply in the order you pass them, and a later option for the same setting wins.

| Option | Default | Description |
| --- | --- | --- |
| `WithTSDir(dir string)` | _(unset)_ | Writes the TypeScript files under `dir`, each by its fixed name, and `wiregen-manifest.json` pairing their exports with the Go symbols (see [Generated files](generated-files.md#what-generate-writes)); without it no TypeScript is written. `dir` holds one run's files, so a `.gen.ts` file the run does not write there, an earlier run's output included, is refused. The files are written through an `os.Root` there, so a symlink cannot redirect one outside. A run sets it, `WithOpenAPIFiles`, or both. |
| `WithArbitraries(write bool)` | off | With `true`, writes the fast-check arbitraries module, `arbitraries.gen.ts`. See [Property-test arbitraries](arbitraries.md). |
| `WithOpenAPIFiles(paths ...string)` | _(unset)_ | Writes the OpenAPI 3.1 document at each path, relative to the working directory and outside the TS directory's confinement, in the same pass as any TypeScript files. `Registry.OpenAPI` must name a title and a version. Required with a `Table`. |
| `WithReferenceFiles(htmlPath, markdownPath string)` | _(unset)_ | Writes the human reference of the table's document: the HTML page to the file `htmlPath`, which the `document.reference` row of httpwire's `DescriptionAdapter` serves at `{Prefix}/reference`, and the Markdown page GitHub renders to `markdownPath`, each relative to the working directory like the document's paths. Required with a `Table`, and refused without one. See [The API reference](reference.md). |
| `WithRequireJSONTags(require bool)` | off | With `true`, makes an exported field without a `json` tag a generation error naming its path. Otherwise such a field takes its Go name, as `encoding/json` gives it. |

The generated files import each other as `./<name>.js`, the name TypeScript resolves to the `.ts` file, and the client imports its transport as `@cplieger/reactive/fetch`. An OpenAPI document or a reference page at the path of another output, however spelled, through a symlink or differing only in case, is refused before anything is written.

## Registry fields

| Field | Type | Description |
| --- | --- | --- |
| `Table` | `*httpwire.Table` | An app's table as `httpwire.Derive` answers it. Each row generates one operation and its events, with `httpwire.Envelope` as every error body, so `Events` stays empty beside it, and `WithOpenAPIFiles` and `WithReferenceFiles` are required. A registry with no `Table` writes no client. See [Generating from an httpwire table](http-client.md#generating-from-an-httpwire-table). |
| `Types` | `[]Type` | Structs, and named maps (see [Type mapping](type-mapping.md#named-maps)), or instantiations of generic ones (see [Generic types](type-mapping.md#generic-types)), to generate types, decoders and schemas for. Every struct or named map a row, event, union or listed type reaches through its fields, at any depth, joins them without being listed, so `Types` lists only roots nothing else reaches. |
| `Enums` | `[]EnumRef` | Enums, each registered with `StringEnum[T]()` or `TextEnum[T]()`. See [Type mapping](type-mapping.md#enums). |
| `Unions` | `[]Union` | Registered structs tagged by one field. See [Type mapping](type-mapping.md#unions). |
| `Events` | `[]Event` | The named frames of a registry with no `Table`. A non-empty list writes the events module. A `Table`'s stream rows give their own. |
| `OpenAPI` | `OpenAPIInfo` | The document's title and description. Its version is the `Table`'s `Version`, and its security schemes are the `Table`'s typed `Schemes` that rows name, each row's requirements its `Access.Schemes`. |
| `Constants` | `[]Const` | Integer constants to write into the constants file. |
| `TSNames` | `map[Type]string` | TypeScript names for registered or reached types and enums, each keyed by its `TypeRef`, such as `TSNames[TypeRef[forges.Kind]()] = "ForgeKind"`. The name replaces the Go name everywhere the type generates: its TypeScript type, decoder, member list, arbitrary, OpenAPI component, decoder error path and manifest exports. A key that names no registered or reached type or enum is refused, as is a name no Go type could take (one that is no identifier, or `_`) and, when TS files are written, a name TypeScript reserves. |

A type or enum takes its Go name in TypeScript unless `TSNames` renames it. Two packages' types or enums of one name can both be registered or reached once a `TSNames` entry gives one of them another name; two that would still take one TypeScript name, an instantiation's derived name among them, are refused, naming both: rename one of the Go types or give one a `TSNames` entry. When TS files are written, a name TypeScript reserves, such as `object` or `let`, is refused too: rename the Go type or give it a `TSNames` entry. `Generate` reads the registry and never modifies it, so one `Registry` can be generated more than once.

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

// OpenAPIInfo is the OpenAPI document's info object.
type OpenAPIInfo struct {
    Title       string
    Description string
}

type Const struct {
    TSName string
    Value  int
}
```
