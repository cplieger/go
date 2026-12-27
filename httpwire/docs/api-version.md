# The version of an API

This page is for whoever changes an API built on httpwire. It says which change raises which number of `Table.Version`. What a client does with the number is in [The wire version](concepts/wire-version.md).

`Table.Version` is an `APIVersion{Major, Minor}`, and its zero value is 1.0. A program built for a version fits a server when the first numbers are the same and the server's second number is not lower.

## Which number to raise

Ask one question: does everything that worked yesterday still work, and can yesterday's program still read every answer? If so, raise the second number, and otherwise the first. Of several changes in one release, the highest decides. Raising the first number sets the second to 0.

| Change | Number |
| --- | --- |
| A row, a field or a value in a request is gone, has another name or must now be sent, or a limit on a request is stricter | first |
| A row asks for another right, a recent sign-in, an `Idempotency-Key` or an `If-Match` that it did not ask for | first |
| A new row takes a path that a row with a `{name}` answered before, as `/jobs/stats` does beside `/jobs/{id}` | first |
| Something means something else, a field that is left out has another default, or a list comes in another order than was promised | first |
| A field of an answer is gone, or can now be missing or `null` | first |
| An answer's limit is wider, or a list has a new value, a union a new case, or a row another success status or media type | first |
| A list of an answer that was closed is declared open | first |
| One code answers in place of another, or a code's status or `no_effect` changes | first |
| A repeated write is recognised for a shorter time | first |
| A new row, a new field in an answer, a new event of a stream, or a new value in a list of an answer that declares `Open` | second |
| A new optional field, a new value or a wider limit in a request | second |
| A new code for a case that did not exist | second |
| Texts, examples and the order inside the document | none |

Two rows of the table surprise people. A generated client checks each answer against the document it was built from, so a wider limit or a new value in an answer stops it. A type that a request and an answer share counts for both, so a new value in it raises the first number unless the type declares `Open`. A list that will grow, such as why a job stopped, declares [`Open`](binder.md#building-the-api) from the start: a client then takes a value it does not know and shows it as it is.

A client skips an event whose name it does not know, as the browser's `EventSource` does, so a new event stops nothing.

A new optional field in a request that saves a whole thing with `PUT` raises only the second number under one rule: a field that is missing leaves the stored value as it is, and `null` sets it back. An open page of the version before does not send the field, and must not clear it.

## Between two stable releases

A version is a promise from one stable release to the next. Two development builds can both be 3.5 and differ.

## The app's own version

The answer of `document.version` names the API's version alone, because the version of the app tells a stranger which of its holes are open. An app whose installed client has to know which release to fetch gives it out with `WithAppVersion("v1.2.0")`, and the answer then has it as `app` beside `api`. A client below the floor of `WithClientFloor` can still read this row.
