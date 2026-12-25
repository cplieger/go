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

The permissions are the app's own list, and a refusal of its own is a value the call names in `Codes`:

```go
permissions := []api.Permission{
	{Name: "titles.read", About: "See titles."},
	{Name: "titles.wipe", About: "Delete all titles.", Grave: true}, // no key holds it by accident, and none sends it unencrypted
}

var NoTitle = api.Code{Name: "no_such_title", Status: 404, About: "No title has this number."} // return api.Refuse(NoTitle, "")
```

`Fresh` asks a person for a new sign-in, `PeopleOnly` keeps every key out.

The guard says who sent a request, if they hold the permission, else it refuses. A sign-in library brings it; for a first try:

```go
func guard(r *http.Request, need string) (*api.Who, error) {
	if r.Header.Get("Authorization") != "Bearer "+key {
		return nil, api.Refuse(api.SignInNeeded, "")
	}
	return &api.Who{Context: ctx, ID: "key:1", Name: "robot"}, nil // everything it opens ends with ctx
}
```

`New` names the mistakes of all calls at once and starts nothing that lacks a permission. A type that goes over the wire needs a name no other has, across the app and every library that brings calls: `JobList`, not `List`. Its Go name may be private: `title` is `Title` in the description. [`internal/trial`](internal/trial) is a small app that uses every part.

Besides JSON a handler can answer a `File` (also in parts, for a video), a `Stream` of messages, a `Socket` for a two-way protocol, a `Redirect` to a page of the app, or a `Form`: a small page whose one button sends a prepared form to another site. It takes a `Page` of a list, an `IfMatch` for a save that must not overwrite somebody else's, `Once` for work that must not run twice when a caller got no answer and asks again, an `Upload`, and `After`, the place where a returning caller goes on. These are types in the handler's input and answer, not switches.

Every app describes itself: at `/api/openapi.json` for programs and at `/api/reference` as text, with every call, its permission, its types and its refusals. Both begin with what holds for all calls. An agent needs the address of the app and a key, nothing else; `/.well-known/api-catalog` leads there. With `?mine=true` both show only the calls the caller's permissions open, with the types, permissions and refusals they name: for a key with a few permissions that is a small part of the whole.

## What stands where

**In a `Call`,** beside the six above:

| Field | For |
| --- | --- |
| `Codes` | the refusals of its own; any other goes out as `internal_error`, with its text in the log |
| `MayNeed` | permissions it asks for with `May`, only for some requests |
| `Status` | another success than 200, or 204 for `api.None` |
| `MaxBody` | a body larger than `Config.MaxBody` (64 KiB) |
| `Types` | the content types of a `File` answer |
| `Hold` | it may wait so long for something to happen. When the time is over return an empty answer, or the context's error, which becomes `took_too_long`. A proxy in front may cut a silent line after a minute, so rather let the caller ask again |
| `Shows` | the kinds of `Changes` that make its answer old |

**In the input type:** `path:"id"`, `query:"sort,optional"` and `header:"X-Name"` for the parts of the address and the headers, `Body` for the rest. `json:"note,omitempty"` may be left out. `min` and `max` hold a number, the length of a text or the count of a list; `types:"image/png"` an `Upload`; `from:"revision"` says where an `IfMatch` comes from. Text types that write and read themselves can stand in an address. A string type with `Values() []string` allows only these words; a filter that takes several at once is a list of it, `State []State`. The first paragraph of a comment becomes the description; what follows an empty line stays with whoever writes the app.

**Refusing:** `api.Refuse(code, "")` with a code of the call; `Error.Detail` carries the values the code names. `api.Faulty("sites[2].url", "twice")` for a part only the handler can judge; words of your own stand in `Config.FieldCodes`. `Config.Translate` turns the errors of your other packages into refusals.

**One thing to many entries:** take `IDs []int` with a `max` in the body, answer `api.Many[int]`, and let `api.Each` go through them. What the call refuses for one entry stands beside its id in the answer, and the rest is done.

**An input that judges itself** has `Check(ctx) error` and `Codes()`. It runs before the handler, for "one of these two must be sent" and for a header every call takes: put the header and its check into one small struct and embed it.

```go
type asAgent struct {
	Agent string `header:"X-Agent"` // Which agent speaks.
}

func (a asAgent) Check(ctx context.Context) error { ... } // known to the app, else api.Refuse(NoSuchAgent, "")
func (asAgent) Codes() []api.Code                 { return []api.Code{NoSuchAgent} }
```

`May` asks for a second permission inside a call. `Request` and `SetCookie` are for libraries that need them, such as a sign-in.

## Something changed

`Changes` tells open pages and agents what to read again, never what it is now.

```go
changes := api.NewChanges(version)
titles := changes.Kind("titles", "titles.read") // only who may read titles hears of them
// Config.Changes = changes, and after each save:
titles.Changed("42")
```

The call `changes.watch` comes with it. It says `ready` first and after every break: read again what you show. Many changes in a moment are one message, and a kind that never comes to rest is told at most every five seconds. `Shows` in a call names the kinds that make its answer old.

## The description and the page code

`Generate` gives both files as bytes, and the app writes them when it is started with a flag of its own. It reads the comments of your types from the source, so it runs when the app is built. `Reference` turns the first into the text, to keep beside your code. Embed the description, and the running app hands it out with every comment; when it is out of date the log says so and the comments are left out.

```go
//go:generate go run . -generate

//go:embed openapi.json
var description []byte // Config.Description
```

The first time an empty `openapi.json` must be there, or the embedding fails.

This run needs the whole list of calls, also those of libraries that keep a store, such as a sign-in with its accounts and its key. Give them an empty folder that goes away again, and end before a port opens:

```go
if *generate {
	dir, err := os.MkdirTemp("", "generate")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	*data = dir // from here on as always: open the stores, make the calls, api.New
}
// ...
if *generate {
	description, pageCode, err := h.Generate() // write both files
	return
}
```

The page code is one file without any package: every type with its comment, `call` for the calls, `watch` for the streams, `address` for pictures, links and WebSockets, and `CALLS`, `WORDS` and `CODES` as data. Nothing in it throws. An answer that is not as described names the faulty field.

**Two people, one browser.** Every answer says whose it is (`Api-Caller`), and the page code sends that back by itself. When somebody else signs in in another tab, a save of the first page is refused with `other_caller` instead of going out in the wrong name. Load the page anew then.

## What it holds to

- The caller is known before anything of the request is read. A refusal before that closes the connection.
- Everything that stays open ends when the caller's key or sign-in ends or its rights change, and when the server stops.
- A cookie set by a handler that then fails is not sent. Half an answer is broken off, never finished with something else.
- Whatever the types do not name is refused, and every faulty part is named by its path, at most 100 of them.
- Every error has one form: `code`, `message`, `request_id`, and where they help `fields`, `detail` and `retry_after_ms`. The code decides; the message is for people.
- A write from a browser must come from the app's own page, whatever it carries. A program sends neither `Origin` nor `Sec-Fetch-Site` and passes.
- A GET changes nothing, that is the app's part: a link on another site can trigger it. Anything else a browser sends from there is refused.
- No value a caller sent is answered back or logged by this library; a fault names the field and what would be allowed. The text of an error your handler returns is logged, so keep sent values out of it.

## The version of an app's calls

Two numbers, such as `3.4`, served with every answer as `Api-Version`. The first changes when something was removed or changed its meaning, the second when something was added. `Compare` reads two descriptions and says which it must be.

A client may send the version it needs in the same header. It is served when the first number is the same and the second is not higher than the server's, and refused with `other_version` otherwise. `Config.Update` adds where to get the right one. A client that sends nothing is served, and finds out about a missing call only when it uses it. `serve.Config.Retired` tells clients of an address you no longer have what to install. New words may come in answers at any time.

## Serving an app

Package `api` listens on nothing and builds everywhere; `serve` builds on Linux only. `serve.Open` puts the ports, the certificates, the host name and the origin in front of the calls and the page:

- An encrypted port for everybody, and a plain one that sends pages to the encrypted one. A key passes there only when it comes straight from the home network.
- **The app makes its own certificate.** Programs and proxies check it with the file `tls-public/bundle.pem` in the data folder, which holds no secret: `curl --cacert bundle.pem https://...`, in Caddy `tls_trust_pool file /path/bundle.pem` with `tls_server_name <name>.internal`. It names the public addresses, `localhost`, `127.0.0.1` and `<name>.internal`. Whoever switches the check off instead sends their key to anybody who answers.
- `Files` is the folder of the built page. An address inside the page, such as `/settings/log`, gets the page when somebody opens or reloads it; a script or picture that is not there stays missing. The files go out packed (gzip) when that is smaller; an answer of a call never does, because the length of what is packed can give a secret away.
- Every page may load, run and send to nothing but the app itself, and nobody can show it in a frame.
- "Straight from the home network" is judged by the address. **Whatever stands in front and does not say so looks like home itself:** a relay that passes raw connections on, or an HTTP proxy that adds no `X-Forwarded-For`, as some do unless told. Put a proxy into `Proxies` and let it send both headers, or set `NoHomeKeys`, which closes the plain port for keys and feeds. A proxy in `Proxies` must not also pass raw connections on to these ports.
- **Docker often hides the proxy:** it reaches the app as the gateway everybody stands behind, and a gateway in `Proxies` is refused. There, give proxy and app the same `ProxySecret`. In Caddy: `header_up X-Proxy-Secret {env.APP_PROXY_SECRET}`; every other proxy can set a header too. Between two machines let the proxy use the encrypted port.
- When a browser comes and nobody can see from where, the log says so and `Blind` hears it. Put `CallersUnseen` into your list of what is wrong.
- A caller in a second Docker network is known once that network stands in `Home`. So is one in a home network without private addresses, such as NetBird or Tailscale (`100.64.0.0/10`) or IPv6: let the person who runs the app name it in a setting.
- The page's rules are put on at the last moment; `PageRules` changes them, in one place everybody can see.
- Nobody holds an answer for ever: a piece that is not taken within 30 seconds ends the connection.
- The log names the address of a call as the call has it, `/api/titles/{id}`, never what stood in it. The path of a page is logged as it came, so keep secrets out of it.
- `Foreign` is for programs with a protocol of their own, such as Sonarr reading a feed: any host name, plain HTTP from the home network, a secret of its own in the address. It only reads, and takes no key or cookie of the app. With `Unseen` a feed is also served where Docker hides who asks; then its secret alone protects it.
- Health, readiness and metrics have a port of their own. `Health` lets the app say that only a new start helps, such as after a job that hangs; without it the answer is always 200. `Count` hears of every request by its route.

`Bare` is for tests and for a front of your own. `For` serves the same calls to callers known in another way: behind a socket only the app's own user can open, they are its commands (`process/command` of this repository does that).

## License

Apache-2.0. See [LICENSE](LICENSE).
