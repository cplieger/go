# hook

One message to a chat, a phone or another program: a POST with JSON, in the form that service wants. A person gives the address and the form; there is no code for any service.

```go
sender := hook.New("knell", proxy) // proxy may be nil
way := hook.Way{
	Address: address, Key: key, // masked.Secret, both
	Header:  "Authorization: Bearer {key}",
	Body:    `{"topic": "home", "title": "{title}", "message": "{text}", "priority": "{priority}"}`,
}
if err := way.Check(); err != nil {
	return err // a *hook.FieldError: the field and what is wrong with it, never what stands there
}
err := sender.Send(ctx, &way, &hook.Message{Title: "Backup", Text: hook.Plain(name) + " did not run last night.", Priority: 5})
if e, ok := errors.AsType[*hook.Error](err); ok && e.Again() {
	// try later, after e.RetryAfter at least
}
```

- **What can stand in `Body`:** `{title}` `{text}` `{app}` `{level}` `{priority}` `{link}` `{time}` `{kind}` `{state}` `{values}` `{key}`. It must be JSON, and the names stand in its texts, so no message can break it. A text that is only `"{priority}"` becomes a number, only `"{values}"` an object.
- **`{key}`** may also stand in the address and in the header. A key that stands nowhere is a fault, and so is `{key}` without one.
- **`hook.Ready`** has texts to begin with, for Discord, Slack, Mattermost, ntfy, Gotify, Telegram, Pushover, Apprise and Home Assistant. `CHANGE-ME` is what only the person knows; it is not sent.
- **`hook.Plain`** goes around everything somebody else wrote, such as the title of a file: a chat would take `@everyone` or `<!channel>` in it for a call to all.
- **One try, no redirect, fifteen seconds.** The caller keeps what was not taken and tries again.
- **What the other side answers is never shown,** only its status: who may set an address could else read what only this app reaches. Addresses at home are allowed, since ntfy and Gotify run there. So let only those set one who may change the app's settings.
- `way.Unencrypted()` says when the key crosses the network in the clear.
