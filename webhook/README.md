# webhook

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/webhook.svg)](https://pkg.go.dev/github.com/cplieger/go/webhook) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=webhook%2Fgo.mod)](https://github.com/cplieger/go/blob/main/webhook/go.mod)

webhook sends one message from your Go service to a chat, a phone service or a program of your user's own, as one web request that a JSON file describes. It supports Linux only.

It replaces the code you would otherwise write for each service. A service is a template file with the fields a person fills in and the request they fill, so a new service is a new file. At run time it uses the standard library, five modules by the same author, and through them `golang.org/x/net` and `golang.org/x/text`. It is licensed under Apache-2.0.

## Why use it

webhook is built for self-hosted apps whose users type in where a message should go.

- Twelve templates come with it: Discord, Notifiarr, ntfy, Gotify, Telegram, Pushover, Slack, Mattermost, Rocket.Chat, Apprise, Home Assistant, and Generic, which shows every part of the request.
- Whoever runs your app can add a template, or replace one, by putting a file into a folder.
- Your app can bring templates of its own, and choose which of the twelve it offers.
- A template tells your settings page which fields to show, so the page needs no code for any service.
- The words of a message cannot break the request, call everybody in a channel or hide where a link leads.
- A text that is too long for the service is shortened, and the link behind it stays whole.
- A user who is not an admin cannot reach your home network through the app. The address is judged when the connection is made.
- Keys never appear in a preview, an error or a log line.

Consider [Apprise](https://github.com/caronc/apprise) if you want one tool that speaks to over a hundred services, e-mail included. webhook can send to an Apprise server.

## Install

```sh
go get github.com/cplieger/go/webhook@latest
```

## Usage

```go
templates, problems := webhook.Load(ctx, "/config/webhooks")
for _, p := range problems {
    log.Printf("template %s: %s at %s", p.File, p.Reason, p.Place)
}

discord, ok := templates.Get("discord")
if !ok {
    return errors.New("the discord template is broken")
}
values := webhook.Values{"address": masked.NewSecret(address)}
if err := discord.Check(values, webhook.Reach{}); err != nil {
    return err // an errcode.FieldErrors that names each field
}

result := webhook.NewSender(webhook.Config{}).Send(ctx, &discord, values, webhook.Message{
    Title: "Backup is late",
    Text:  "The last one ran two days ago.",
    App:   "myapp",
    Level: webhook.Important,
}, webhook.Reach{})
```

`result.Outcome` is `Accepted`, `Again` or `Never`. webhook sends once: trying again is your code's part, and `result.After` says how long the service asked to wait. [What an answer means](docs/results.md) has the table.

## API

- Templates: `Load` with `WithTemplates` and `WithShipped`, `Templates` with `All` and `Get`, `Template` with its `Fields` method, and `Problem` for a file that is left out.
- A person's input: `Values`, `Template.Check`, `Template.Shown`, `Template.Preview` and `Template.Opened`, the same template with every part of the request as a field.
- Sending: `NewSender`, `Sender.Send`, `Message`, `Result`, `SendTimeout`, `Sender.Check`, which finds an address that may not be reached and sends nothing, and `Reach` with `CheckServer`, which say how far a webhook may go.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/webhook).

## Storing what a person typed

webhook stores nothing. Keep the template's `ID` and the values. Seal the values of a field whose `Kind.Sealed()` is true: an address counts, because most services put the key into it. Give your settings page `Template.Shown`, which leaves those values out and shows only the server of an address.

A stored webhook names its template and holds no copy of it. So a corrected template reaches every webhook with your next release.

## Who may reach what

The zero `Reach` allows public addresses by `https` alone. `Reach.Home` allows any server on a private network, with or without encryption. Use it for an admin's own webhook, or for a tool without users. `Reach.Servers` lists how an address at home may begin, such as `http://ha.lan:8123/api/webhook/`. A server on the machine webhook runs on is reached only when an entry of `Reach.Servers` names it, `Reach.Home` alone does not allow it. No setting lets webhook connect to a cloud's metadata address.

With a proxy, webhook looks a name up itself, checks the address and asks the proxy for that address. Under `Reach.Home` it hands the proxy the name as it stands, so a network where only the proxy can look names up works, and so does a proxy that allows by name. The proxy then decides which address the name leads to, a public one over plain `http` too, and none of the rules above holds for it. Over plain `http` a proxy also reads the whole message, with the key in its address. `127.0.0.1` is the proxy's own machine.

If your app runs in a container, webhook cannot tell the public IPv6 address of a device at home from any other public address. Such a device can be reached by `https`.

## Unsupported by design

webhook has no queue, no second try, no answers from a chat, no buttons, no file uploads, no edits of a sent message and no signed requests. Its templates have no conditions and no loops.

## Documentation

- [Template files](docs/templates.md) describes the form of a file, for whoever adds a service.
- [What an answer means](docs/results.md) lists every outcome and reason.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
