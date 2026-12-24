# api

api turns one list of calls into a checked HTTP API, its OpenAPI description and the TypeScript code a web page uses to call it.

**Early test version: names and behaviour still change with every release.**

A call is written once: its address, the permission it needs, one sentence, and its handler. The handler is an ordinary Go function; its types are the request and the answer.

```go
type titleRef struct {
	ID int `path:"id" min:"1"`
}

func (a *App) title(ctx context.Context, in titleRef) (Title, error) { ... }

calls := []api.Call{{
	Name: "titles.get", Method: "GET", Path: "/api/titles/{id}",
	Needs: "titles.read", About: "Reads one title.",
	Handle: api.Do(a.title),
}}
h, err := api.New(api.Config{Title: "My app", Version: "1.0", Permissions: permissions, Calls: calls, Guard: guard})
```

`New` names every mistake at once and starts nothing that lacks a permission. `internal/trial` is a small app that uses every part.

## What it holds to

- The caller is known before anything of the request is read. A refusal before that closes the connection.
- Whatever the types do not name is refused, and every faulty part is named by its path, at most 100 of them.
- Every error has one form: `code`, `message`, `request_id`, and where they help `fields`, `detail` and `retry_after_ms`. The code decides; the message is for people.
- A write from a browser must come from the app's own page, whatever it carries. A program sends neither `Origin` nor `Sec-Fetch-Site` and passes.
- No value a caller sent is answered back or logged by this library; a fault names the field and what would be allowed. The text of an error your handler returns is logged, so keep sent values out of it.

## The version of an app's calls

Two numbers, such as `3.4`, served with every answer as `Api-Version`. The first changes when something was removed or changed its meaning, the second when something was added. `Compare` reads two descriptions and says which it must be.

A client may send the version it needs in the same header. It is served when the first number is the same and the second is not higher than the server's, and refused with `other_version` otherwise. A client that sends nothing is served, and finds out about a missing call only when it uses it. New words may come in answers at any time.

## Not in it

It listens on nothing itself: put it behind a server that checks the host name and encrypts. Files, uploads and event streams are not built yet.

## License

Apache-2.0. See [LICENSE](LICENSE).
