# Recorded answers

This page describes the `fixtures` package, for a developer whose upstream client tests against answers recorded from the real upstream, or who is reading a failure. It covers the answer file format, the replay server and the check that no committed answer carries a credential.

## The answer file

Each recorded answer is one JSON file, UTF-8, holding one object:

```json
{
  "source": "Example upstream 1.0, the library scan recording",
  "read": "2026-12-08",
  "request": "GET /System/Info with an administrator API key",
  "status": 200,
  "headers": {
    "Content-Type": [
      "application/json; charset=utf-8"
    ],
    "x-upstream-protocol": [
      "1.0"
    ]
  },
  "body": "{\"Version\":\"1.0\"}"
}
```

| Member | Holds |
| --- | --- |
| `source` | Required. What answered: the upstream, its version and the recording the answer was cut from. |
| `read` | Required. The date the answer was read, as `2006-01-02`. |
| `request` | Required. What was asked and with which kind of credential, never the credential itself. |
| `status` | Required. The response status, 200 to 599. |
| `headers` | The response headers, each name to its list of values, in the case they arrived. `Content-Type` is optional, like any other header. |
| `body` | The body bytes, as a JSON string or a `base64` object. A missing body is an empty one. |

A body that is valid UTF-8, such as JSON, HTML or XML, is a JSON string, so it stays readable. Any other body, such as a gzip, zip or rar file, is `{"base64": "..."}` in standard padded base64.

`Encode` writes this form with the members in the order above, two-space indentation and a trailing newline. `Decode` reads it back, and `Load` reads one file from an `fs.FS`, failing the test with the reason. That failure gives only the error's class, such as `file does not exist` or `permission denied`. It never names the file or quotes the file system's error, which can carry a path or a URL.

### What Decode refuses

`Decode` refuses a file that:

- is not valid UTF-8, is not a JSON object or holds a second value after it
- holds a member outside the six above, spelt in another case, or holding the wrong type
- repeats a member in any object, since only the last value would be read and checked while the first stays committed
- lacks `source`, `read` or `request`, or holds an empty one, or a `read` that is not a real date in `2006-01-02` form
- holds a status outside 200 to 599, or a body with status 204 or 304, which HTTP never sends
- holds a header name that is not an HTTP token, or the same name twice in different cases
- holds a header with no value, or a value holding a control character other than a tab
- holds `Content-Length` or `Transfer-Encoding`, which the replay server writes from the bytes it sends
- holds `Content-Type`, in any case, with status 304, since Go's server drops it from a 304
- holds a body that is neither a string nor an object whose only member is `base64`, or base64 that is not strict standard base64.

Its error never quotes the file, so a refused file that holds a credential does not print it. Where one applies, it names the member, the header by its number or a byte offset counting from 0 at the file's first byte. A JSON syntax error names the byte where Decode tried to read the next token, past white space and the comma or colon expected there: the fault is in the token that starts at that byte. When no byte is left there, the error says the file ends early. A member of the wrong type is named with no offset, and an empty object or a top-level array gets its reason alone.

`Encode` refuses the same answers, and also a source, request or header value that is not valid UTF-8, which the file cannot hold.

## Replaying answers

`NewReplay` takes a map from a route, `"METHOD URI"` such as `"GET /Items?limit=1"`, to the answer for it. A request matches on its method and its request URI, the path and query as it arrived. `ReplayAll` answers every request with one answer, unless the replay refuses the request's body (below). `Server` starts an `httptest` server for the replay, closes it at the test's cleanup and fails the test for each miss: a request no route answered or whose body the replay refused.

That failure names the request by its number in `Requests`, counting from 1, and why it was missed. `Requests` records each request once the read of its body ends, a failed or capped read included. It never quotes the request's method, URI, headers or body, because the code under test chose them and they can hold a credential:

```text
fixtures: request 2 has no recorded answer: no route is its method and URI
```

```go
func TestSystemInfo(t *testing.T) {
	answers := os.DirFS("testdata/answers")
	p := fixtures.NewReplay(t, map[string]fixtures.Answer{
		"GET /System/Info": fixtures.Load(t, answers, "system-info.json"),
	})
	srv := p.Server(t)
	// point the client under test at srv.URL, then read p.Requests()
}
```

The replay hands Go's server each answer's recorded status, headers and body:

- its status
- each header under the name as recorded, so a lowercase name goes out lowercase
- no `Date` header and no sniffed `Content-Type` unless the answer carries one, and never a `Content-Type` on a 304
- the body bytes as they are, with no compression added or removed.

Go's server controls the framing and connection headers: it adds `Content-Length` or `Transfer-Encoding` where the status allows a body, and it can replace a recorded `Connection` header with `Connection: close`. It also trims spaces around a header value and sends no body to a `HEAD` request. A request no route answers gets a 404 with no recorded header and no body, unless its body is refused first, as the next paragraph says.

`Requests` returns every request in the order the replay recorded them, each once the read of its body ended, so requests sent at the same time come in no set order. Each has its method, URI, headers and body, and `Misses` returns those given no recorded answer. A replay keeps at most `MaxRequestBody` bytes (1 MiB) of a request body. A longer request gets a 413 and counts as a miss, even when the read of its body also failed. Any other request whose body cannot be read gets a 400 and counts as a miss too.

An answer built in code needs only a status, because the provenance members are required in a file and not in a replay. `NewReplay` fails the test on a malformed route, and both fail it on an answer whose status, headers or body `Encode` would refuse. `NewReplay` names the route by its number in key order, counting from 1, never the key itself.

## Checking committed answers

`Check` decodes every file under the root of an `fs.FS` as an answer and holds each one to a `Policy`, the upstream's rules passed in as data:

| Field | Refuses |
| --- | --- |
| `Markers` | a credential name, such as the header or parameter a credential travels under, in any part of the answer and in any case |
| `Shapes` | a match of a `Shape`'s `Pattern` in any part, unless the match also matches its `Placeholder` |
| `Fields` | a member of a JSON body, at any depth, whose value is not a string matching its placeholder form |
| `Headers` | a header whose name, compared canonically, is not in the list. A nil list admits any header |
| `Source` | a source that does not match the pattern, when one is set |

`Markers` and `Shapes` read every part of an answer, that is the source, the request, each header name and value, and the body. Text matching a shape's `Cut`, such as a random trace id, is blanked before its pattern runs. With `Fields` set, a body whose `Content-Type` is `application/json` or ends `+json` must be empty or JSON, or it is a `body` finding.

A JSON body is read with its string escapes undone, so `https:\/\/` reads as `https://`, `\u0030` as `0` and a member name as its decoded text. A marker or shape cannot hide behind the body's own escapes. JSON held inside a string keeps its own escapes after that one pass, so a policy for such a body adds a shape for the escaped form, such as `https?:\\/\\/`. Any other body is read as its bytes.

A policy must name at least one marker or shape, so a check that refuses nothing cannot pass for the wrong reason. A nil pattern, an empty marker or one that is not UTF-8, a shape with no name or one whose pattern matches the empty string also fail the test.

A client that scrubs ids to placeholders below 0x1000 and sends its key in a header might pass:

```go
func TestRecordedAnswers(t *testing.T) {
	fixtures.Check(t, os.DirFS("testdata/answers"), fixtures.Policy{
		Source:  regexp.MustCompile(`^Example upstream 1\.0\b`),
		Markers: []string{"x-example-token", "api_key", "authorization"},
		Shapes: []fixtures.Shape{{
			Name:        "an unscrubbed id",
			Pattern:     regexp.MustCompile(`(?i)[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}`),
			Placeholder: regexp.MustCompile(`(?i)^0{8}-?0{4}-?0{4}-?0{4}-?0{9}[0-9a-f]{3}$`),
			Cut:         regexp.MustCompile(`(?i)"traceId":"[0-9a-f-]+"`),
		}},
		Fields:  map[string]*regexp.Regexp{"ServerName": regexp.MustCompile(`^server-test$`)},
		Headers: []string{"Content-Type", "Server"},
	})
}
```

A client whose answers carry URLs and 40-character hex keys lists those as shapes with no placeholder:

```go
fixtures.Policy{
	Shapes: []fixtures.Shape{
		{Name: "a URL", Pattern: regexp.MustCompile(`https?://`)},
		{Name: "a 40-hex key", Pattern: regexp.MustCompile(`\b[0-9a-f]{40}\b`)},
	},
	Headers: []string{"Content-Type", "X-Application-Version"},
}
```

`Scan` returns the same findings as values, for a recorder that checks answers in memory before it writes them. A recorder can hold those answers as a tree in an `fstest.MapFS`.

### What a finding looks like

Each finding is one test error, sorted by file in walk order (depth first, names sorted in each directory) and by place in the file:

```text
fixtures: answers/items.json: header 2: a header outside the allowlist
fixtures: answers/items.json: body byte 812: an unscrubbed id
fixtures: answers/items.json: body byte 1040: field ServerName is not its placeholder
fixtures: answers/session.json: request: marker api_key
fixtures: answers/stale.json: file: not an answer: read is required
```

The file is named relative to the checked root. The place is `file`, `source`, `request`, `header N`, `body` or `body byte N`. A header is named by its number among the answer's header names sorted canonically, counting from 1, because the name itself is recorded content. The rule names only what the policy spells, that is the marker, the shape's name or the field name. No finding quotes recorded text.

A body offset counts bytes of the body itself, so it points into a base64 body's bytes too. In a JSON body it points at the first character of the match, or at the backslash of the escape that wrote it. A zero-width match at the end of the body, such as `\b` after a final `true`, points one past its last byte.

A file that is not a regular file, such as a symlink, is a `file` finding. An empty tree, an invalid policy or a tree the walk cannot read stops the test with `t.Fatalf`. Those errors name a marker or a shape by its number in the policy and a field by its number in name order, all counting from 1. They name a directory or a file by its number in walk order, depth first with names sorted in each directory, counting directories and files apart from 1. Every entry that is not a directory counts as a file, a symlink too. The root is directory 1: a root whose stat fails is `the root`, and a root whose listing fails is `directory 1`. An I/O error keeps only its class, so `errors.Is(err, fs.ErrPermission)` still holds on what `Scan` returns.

## What it does not do

The package does not record answers or scrub them. The client that records owns that pipeline, because the fields it scrubs and the values it puts in their place are its upstream's. It does not route like an upstream either. A fake that matches path templates or GraphQL operations stays with its client and serves `Answer` values. The check does not open a compressed or archived body, so a recorder scrubs a body before it compresses it.
