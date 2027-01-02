# The API reference

This page covers the human reference wiregen renders from a table's OpenAPI document, for a developer writing a table's prose or serving the reference. `WithReferenceFiles(htmlPath, markdownPath)` writes it, and a `Registry` with a `Table` requires it.

## What is written

Both files are rendered from the document's bytes and nothing else, so they state only what the served document states:

- the HTML page, one self-contained file with no script, its stylesheet in its one `<style>` element. An app embeds it and serves it with `WithReference` and the `document.reference` row of httpwire's `DescriptionAdapter`. `New` refuses a page rendered from another document than `WithSchema`'s, so commit both from one generator run.
- the Markdown page, the same content for GitHub to render at every tag. It holds no raw HTML.

Each operation's area is its row name's first segment, and the document carries it as the operation's `tags` entry. The root `tags` list is the derived table's `Areas`, each with its description, in name order. The root `x-concepts` list is httpwire's shared concepts that the table's rows use, then [how the TypeScript client reads an answer](concepts/client-answers.md). No app writes these concepts again.

The bytes depend only on the document: no time, host, path or wiregen version is written, every object is read in sorted key order, and both files use LF and end in one newline. The page names the API's version, and in a `document-digest` meta tag the document it was rendered from.

## The outline

One page, in this order:

1. The title, `info.title` and `info.version`, at most 70 UTF-16 code units together, as html-validate's `long-title` counts, with the version, `Client-Version` when the table sets `ClientVersion`, and a contents list. The list names each operation with its method, path, row name and summary on one line, in the page's order, and the line links to the operation.
2. Overview: `info.description`, left out when empty.
3. Shared concepts: one section per `x-concepts` entry.
4. In common: one table of the headers that several operations take in the same way, and one of the codes that every operation can answer. An operation names these headers and says that it can answer these codes, and its own tables have only the rest. A header that some operations take in a second way has a second row, `` `Account-Expect` (2) ``, and they name it so. A table with one operation has no such section.
5. One section per area, headed `` Area `jobs` ``: the area's description, then each operation in operation-id order, headed by its method, path and row name. An operation lists its summary, description, access, parameters, request, answers by status, idempotency, reasons and the codes of its errors by status, each with a link to its explanation.
6. Errors: one table of every code the operations answer, with its status, whether the refused request is certain to have had no effect, its body and its remediation.
7. Shapes: one section per component, headed `` Shape `Peer` ``, with a table of its members. A nested object or array item flattens to `a.b` and `a[].b` rows.

## The Markdown subset

A row's `Description`, an area's `Description`, `OpenAPIInfo.Description` and a concept's body are Markdown, a strict subset of [CommonMark 0.31.2](https://spec.commonmark.org/0.31.2/) with the same meaning, since OpenAPI reads every `description` as CommonMark. Every other field, such as a `Summary`, a title or a remediation, is plain text and never parsed. `Generate` checks every description each time it writes a document, with or without the reference.

The subset accepts:

- paragraphs, separated by blank lines;
- `#` and `##` headings in `info.description`, an area's description and a concept's body, never in a row's, a `##` only under a `#`;
- `-` and `1.` lists, one level, with a blank line before and after, an item's continuation lines indented by its marker's width;
- fenced code blocks of exactly three backticks, with an optional info string of lowercase letters, digits and `-`;
- `` `code` ``, `_emphasis_` and `**strong**`;
- links `[text](https://…)` and `<https://…>`, and `[text](#anchor)` to an anchor the page holds ([Anchors](#anchors));
- backslash escapes of ASCII punctuation.

`Generate` refuses anything else CommonMark would read as markup, naming the field, the line, the column and the fix. Most fixes are a backslash (`\_`, `\*`, `\<`), the other emphasis style, or angle brackets around a URL. It also refuses what would fail an app's markdownlint run over the committed Markdown page or html-validate over the HTML page:

- a bare URL or e-mail address (write `<https://…>`, a link or a code span);
- a skipped heading level, two sibling headings with one text, or a heading ending in punctuation;
- a paragraph that is one emphasis or strong span alone;
- a code span starting or ending with a space;
- a link with empty text, or whose whole text is `here`, `click here`, `link` or `more`;
- white space at the end of a line, a tab outside a code block, and a lone CR (CRLF is read as LF).

A row's or an area's description holds at most 16 KiB, and `info.description` and a concept body at most 64 KiB. Every field is held to valid UTF-8 with no control character other than LF, no bidirectional control, no U+2028, U+2029 or U+FEFF.

Keep a long description in a `.md` file in a Go package and embed it with `//go:embed`; the pattern may not climb with `..`. A file with several `#` headings opens with a paragraph, as markdownlint's MD025 requires.

## Anchors

A link in prose names a logical anchor, which the HTML page writes as an element's `id` and the Markdown page as its heading's slug:

| Anchor | Names |
| --- | --- |
| `overview` | the overview |
| `concept` and the concept id in camel case, such as `conceptWireVersion` | a shared concept |
| `area` and the area name in camel case, such as `areaJobRuns` | an area |
| `op` and the row's TypeScript name with its first letter upper-cased, such as `opJobsList` | an operation |
| `shared` | what operations have in common |
| `errors` | the table of every error code |
| `shape` and the component name, such as `shapePeer` | a shape |

A heading's slug is the one [lychee](https://github.com/lycheeverse/lychee) 0.24.2 computes when it checks fragments: the heading's text lower-cased, each letter, digit, `_` and `-` kept, each space turned into `-`, every other character dropped, and `-1`, `-2` appended to a repeat. `Generate` refuses a heading on which GitHub's anchors would differ: one holding a combining mark (write the composed form), a white-space character other than a space, or a circled letter, and one whose slug equals a generated heading's or has the form of another heading's slug with a `-<n>` suffix.

## Checking the committed pages

Commit both pages beside the document, `docs/api-reference.html` and `docs/api-reference.md` beside `docs/openapi.json`, and have the CI step that regenerates and diffs the document cover them: a step diffing `docs/` does, and one listing files names both ([Checking the committed files](generated-files.md#checking-the-committed-files)). CI's `markdown` job lints the Markdown page and checks its anchors like any other `.md` file.
