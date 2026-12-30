# What an answer means

`Sender.Send` sends a message once and returns a `Result`. This page is for the developer who decides what to do with it.

| What happened | `Outcome` | `Reason` | `Unsure` |
| --- | --- | --- | --- |
| Status 200 to 299 | `Accepted` | | no |
| Status 408, 425 or 429 | `Again` | `busy` | no |
| Status 500 and above | `Again` | `busy` | yes |
| Status 401 or 403 | `Never` | `forbidden` | no |
| Status 404 or 410 | `Never` | `not_found` | no |
| Status 300 to 399 | `Never` | `redirected` | no |
| Any other 4xx status | `Never` | `rejected` | no |
| No connection | `Again` | `unreachable` | no |
| The connection ended after the request had begun to leave | `Again` | `unreachable` | yes |
| The TLS connection failed, such as for an unknown certificate | `Never` | `certificate` | no |
| The address may not be reached | `Never` | `not_allowed` | no |
| The proxy failed, or did not get through to a server it was given by name | `Again` | `proxy` | when the request had begun to leave |
| The proxy wants a password | `Never` | `proxy` | no |
| A value or the template does not fit any more | `Never` | `setup` | no |
| Your context ended | `Again` | `canceled` | when the request had begun to leave |

- `Never` is about this message. Send the next one as usual, because a key or an address can be right again by then.
- `Accepted` is what the service answered. It does not prove that somebody sees the message. Home Assistant, for example, answers with 200 to an unknown webhook. After a test, ask the person to look whether the message arrived.
- `Unsure` means that the message may have arrived already. A second try can then post it twice. Send the same `Message.ID` each time, so that a receiver can tell.
- `After` is what the service asked for in `Retry-After`. It has no upper limit, so set your own.
- An address that may not be reached is refused for every message. `Sender.Check` finds one before a message is lost, for example when your app starts or a setting is saved. It can take as long as a send, so do not let your start wait for it. Its answer holds for that moment, since a name can lead elsewhere an hour later. Show a warning and keep the service on. No error is no promise: the name server may not answer yet, or a proxy decides.
- `Cause` says more exactly what `Reason` sums up, for a log line or a page. It is empty when nothing more is known. For an answer it holds the service's own error code and the fields that the service blames, such as `50035, embeds.0.title BASE_TYPE_MAX_LENGTH` from Discord. That one tells the author of a template that the title is too long. Without an answer it is one fixed sentence, such as `Nothing answers at the server's address and port.` It never holds a sentence of the service, because a service can repeat the address or a key in one. Of its words only the names of errors and fields are shown, such as `invalid_payload`. Compare `Reason` in your code, since the words of `Cause` can change.
- `Err` holds the reason, the status, the server and the cause. It never holds a value or a path. For a send without an answer, `httpclient.CauseWord(r.Err)` is a short word such as `refused`. An app that starts its log with `slogx.Options{Cause: httpclient.CauseWord}` has it as `cause` beside each `error`.

One send takes 10 seconds at most, which is `SendTimeout`. It follows no redirect. It reads the body of an answer from status 400 on, up to 64 KB, for the codes in `Cause`, and no other body.
