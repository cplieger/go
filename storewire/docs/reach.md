# The way into an app, as settings

The package `reachapi` is one section of settings, the same in every app: the reverse proxies your app trusts, a certificate that another program renews, and the names your monitoring calls it by. A save takes effect at once, on every port and without a restart. It stands on [settingsapi](settings.md) and on [`httpserver.OpenPorts`](../../httpserver/docs/listener.md#opening-it).

## What a person does

Somebody puts Caddy in front of the app. They open "Security", enter Caddy's address, and save. From then on the app takes a visitor behind Caddy for themselves and no longer for Caddy.

Somebody else has a certificate from certbot. They enter the paths of `fullchain.pem` and `privkey.pem`. When a path is wrong, that field says why: the file is missing, the key belongs to another certificate, or the link leads out of what is mounted. When certbot renews the files, the app takes the new ones by itself.

Nobody shuts themselves out. A save that would close the way its page came by is refused, with the way around it: open the app by its number in your network, and change it there.

## Set it up

```go
reach := reachapi.New(reachapi.Config{
	Names: func(ctx context.Context, q sqlitestore.Queryer) (public, aliases []string, err error) {
		at, err := signIn.Address(ctx, q) // the app's address, which another section holds
		return []string{string(at.Address)}, furtherNames(at), err
	},
})
all, err := settings.New("notes", sealer, httpwire.FieldsRefused, reach.Definition(), mail)
```

Then the rows and the codes, beside those of your other sections:

```go
adapter, err := settingsapi.Adapter(settingsapi.Set{
	Name: "settings", Settings: all, File: file, Read: readAccess, Save: ownerAccess,
	Rows:   []settingsapi.Row{reach.Row(), mailRow},
	Landed: reach.Apply,
})
catalog, err := httpwire.NewCatalog(reachapi.Specs(), yourSpecs)
```

Let an owner alone save it, who has just signed in. The section decides whom your app believes and which certificate every browser gets, and its answers tell which files the machine has.

`reach.OpenPorts` is `httpserver.OpenPorts` with what is saved:

```go
ports, err := reach.OpenPorts(ctx, db, &httpserver.PortsConfig{Name: "notes", DataDir: "/config", Addrs: addrs /* ... */})
```

Call `reach.Apply` after every save of the app's names as well, before the answer goes out.

## What a save answers

| Code | Where | When |
| --- | --- | --- |
| `pattern` | an entry of `trusted_proxies` or `monitoring_names` | It is no address or network, it names everybody, or it is no name of a host |
| `duplicate` | such an entry | It is there twice |
| `reach_shuts_this_page` | `trusted_proxies` | The page came through a proxy that would no longer be trusted |
| `reach_addresses_unread` | `trusted_proxies` | The app cannot read its machine's own addresses now, so it cannot judge a proxy |
| `reach_certificate_needs_number` | `certificate_path` | The page was opened by a name of the certificate that would go. A browser that knows the name does not accept your app's own |
| `certificate_<reason>` | `certificate_path` or `key_path` | The files cannot be used. The reasons are those of [`CertFilesError`](../../httpserver/docs/listener.md#a-certificate-from-outside) |

`reach_gateway_trusted` is a warning and stops no save: the proxy is the address of the machine's own gateway, so whoever comes through it can claim any address.

What breaks later, such as a certificate that nobody renews, is a condition of [`Ports.Conditions`](../../httpserver/docs/listener.md#conditions).

## From the server

Two functions are for commands on the server, for an app that nobody can open:

- `AddProxy(ctx, "172.20.0.5")` trusts one more proxy, before anybody has set the app up behind it.
- `Reset(ctx)` empties the section.

Both take effect at once.

## A backup that comes back

The section belongs to one installation (`Local`). A backup or a file from another server leaves it as it is, and the page offers the old values.
