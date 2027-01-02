# The way into an app, as settings

The package `reachapi` is one section of settings, the same in every app: the reverse proxies your app trusts, a certificate that another program renews, and the names your monitoring calls it by. A save takes effect at once, on every port and without a restart. It stands on [settingsapi](settings.md) and on [`httpserver.OpenPorts`](../../httpserver/docs/listener.md#opening-it).

## What a person does

Somebody puts Caddy in front of the app. They open "Security", enter Caddy's address, and save. From then on the app takes a visitor behind Caddy for themselves and no longer for Caddy.

Somebody else has a certificate from certbot. They enter the paths of `fullchain.pem` and `privkey.pem`. When a path is wrong, that field says why: the file is missing, the key belongs to another certificate, or the link leads out of what is mounted. When certbot renews the files, the app takes the new ones by itself.

Nobody shuts themselves out. A save that would close the way its page came by is refused, with the way around it: open the app by its IP address, and change it there.

A proxy in Docker often has no fixed address, so a person can enter the network it shares with the app, `172.20.0.0/16`. Every device in that network can then claim any address, and the page says so before the save.

## Set it up

The section belongs into the file of the accounts, in the set of the sign-in ([`accesswire/signin`](https://github.com/cplieger/access/tree/dev/accesswire/signin)). When your app's own file is damaged, the owner still comes in through the proxy, signs in and brings the backup back.

```go
var signIn *signin.Set
reach, err := reachapi.New(&reachapi.Config{
	File: accountsFile, // func() (*sqlitestore.DB, error), the file of the accounts
	Save: httpwire.Access{
		Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "sign_in",
		RecentAuth: httpwire.RecentFullSignIn,
	},
	Names: func(ctx context.Context) (public, aliases []string, err error) {
		db, err := accountsFile()
		if err != nil {
			return nil, nil, err
		}
		err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
			at, err := signIn.Address(ctx, tx)
			public, aliases = []string{string(at.Address)}, furtherNames(at)
			return err
		})
		return public, aliases, err
	},
})
signIn, err = signin.New(signin.Config{
	App: "notes", Title: "Notes", ReadRight: "settings_read", Sealer: sealer,
	Sections: []settings.Definition{reach.Definition()},
	Rows:     []settingsapi.Row{reach.Row()},
	Landed:   reach.Apply,
})
catalog, err := httpwire.NewCatalog(reachapi.Specs(), yourSpecs)
```

The calls are `signin.reach.get`, `signin.reach.save` and `signin.reach.save.check`, the same in every app. `Landed` runs after a save of the app's address too, so the ports know the new name before the answer goes out.

`Save` is an owner after a recent full sign-in, and an API key that an owner has given the right for it. `New` refuses an access without a right or without that sign-in. Name a right that nothing else in your app asks for, or a key from before could save the section too. It decides whom your app believes and which certificate every browser gets, and its answers tell which files the machine has. If no key is to save it, make it a `Session` with `PersonOnly`.

`reach.OpenPorts` is `httpserver.OpenPorts` with what is saved. Call it once the file of the accounts is open and `signIn.Open` has run, or the ports open without what is saved:

```go
ports, err := reach.OpenPorts(ctx, &httpserver.PortsConfig{Name: "notes", DataDir: "/config", Addrs: addrs /* ... */})
```

**The sign-in has to know the proxies too.** Give `access.New` a `ClientAddr` that asks the ports:

```go
ClientAddr: func(r *http.Request) access.ClientAddr {
	return clientAddr(r, httpserver.ResolveClient(r, ports.TrustedProxies().Live()...))
},
```

`clientAddr` is the function on [the page of access](https://github.com/cplieger/access/blob/dev/docs/configuration.md#authenticator-configuration) that turns the one answer into the other. Without it everybody behind the proxy counts as one visitor, so ten wrong passwords of a stranger hold up the owner as well. And a sign-in that the proxy hands on over HTTP is refused. The proxy has to write `X-Forwarded-Proto` itself, in place of what a visitor sends, as Caddy does.

When the file is damaged and the settings or the names cannot be read, the ports open without them and the log says `reach.settings.unreadable`. Your app then answers by its IP address and can say what is wrong. Call `reach.Apply` when they can be read again.

A program that keeps its people without `accesswire/signin` puts the section into its own set: `reach.Definition()` into `settings.New`, `reach.Row()` into the `Rows` and `reach.Apply` into `Landed` of its [`settingsapi.Set`](settings.md). It calls `reach.Apply` after each save of its names as well.

## What a save answers

| Code | Where | When |
| --- | --- | --- |
| `pattern` | an entry of `trusted_proxies` or `monitoring_names` | It is no address or network, it names everybody, or it is no name of a host |
| `duplicate` | such an entry | It is there twice |
| `reach_shuts_this_page` | `trusted_proxies` | The page came through a proxy that would no longer be trusted, or from an address that would count as a proxy |
| `reach_addresses_unread` | `trusted_proxies` | The app cannot read its machine's own addresses now, so it cannot judge a new proxy. Every other change is saved |
| `reach_certificate_needs_number` | `certificate_path` | The page was opened by a name of the certificate that would go. A browser that knows the name does not accept your app's own |
| `certificate_<reason>` | `certificate_path` or `key_path` | The files cannot be used. The reasons are those of [`CertFilesError`](../../httpserver/docs/listener.md#a-certificate-from-outside) |

The check while somebody types asks for no recent sign-in. So it says nothing of the files but that one of the two paths is missing, or that the page was opened by a name that goes with them. The save says the rest. The save reads the files before it has its turn, so a share that hangs holds up nobody else.

Two warnings stop no save. They count the entries that are new, so a person hears each once:

- `reach_gateway_trusted`: the proxy is an address of the machine itself or of its gateway. Whoever comes through it can claim any address, so it is right only for a proxy that runs on the machine and not in a container. The app takes nobody at this address for a visitor of its own any more: where a container runtime hands on all visitors under it, nobody can open the app without the proxy, and `Reset` is the way back.
- `reach_network_trusted`: the entry is a whole network, and every device in it can claim any address.

What breaks later, such as a certificate that nobody renews, is a condition of [`Ports.Conditions`](../../httpserver/docs/listener.md#conditions).

## From the server

Two functions are for commands on the server, for an app that nobody can open:

- `AddProxy(ctx, "172.20.0.5")` trusts one more proxy, before anybody has set the app up behind it. It answers the codes of the two warnings, so your command can print their sentences from `Specs`. The app also has to know the name that the proxy passes on, so set the app's address in the same command.
- `Reset(ctx)` empties the section. The app then answers by its IP address on its HTTPS port, with its own certificate, so that port has to be reachable.

With [`access`](https://github.com/cplieger/access/blob/dev/docs/server-commands.md) you write no command of your own: give both to its `accessadmin.Config`, as `AddProxy: reach.AddProxy` and `ResetReach: reach.Reset`. Then `notes admin set-address https://notes.example.org --proxy 192.0.2.5` and `notes admin reset-reach` call them.

Both take effect at once, also over settings that nobody can read any more. `AddProxy` begins with an empty section then, and the new proxy is all that your app trusts. With `ErrNotInForce` the change is saved and the ports go on with what was before, until the next start. Its method `Saved() bool` says the same to a program that does not import `reachapi`.

## A backup that comes back

The section belongs to one installation (`Local`). A backup or a file from another server leaves it as it is, and the page offers the old values.
