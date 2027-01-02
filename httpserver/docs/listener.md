# The two-port listener

An app on the listener serves two product ports beside its ops port. The HTTPS port answers from the first start, under a serving certificate signed by a local root the app creates once and keeps. The plain HTTP port answers only three things: a trusted proxy's request that its client sent over HTTPS, a redirect to the HTTPS port, and a protocol surface's read routes for a client on the local network. Where you allow it, an [API key from home](#api-keys-over-plain-http-from-home) passes as well. Everything else there is refused before any route runs and before the request body is read.

`OpenPorts` opens all of it with one call, and its `Run` serves and closes it. The pieces are there one by one too, for an app of another shape: `NewTrustedProxies` and `NewAuthorities` read the settings, `OpenCerts` keeps the certificates, `ListenTLS` and `Listen` bind the two ports, and `HTTPSGate` and `HTTPGate` guard them.

## What each port answers

Each product port has one gate, mounted directly below `Logging` and `Recoverer` and above every route, with nothing between them and the gate. The gate decides from the request's headers and never reads its body, so middleware of yours that reads a body or answers a request goes below the gate. Middleware that only adds a context value, such as a client-address resolver, goes above `Logging`. `Logging` takes the matched route for the access line and `RequestMetric.Path` from the request it passed on, which the gate fills in from the mux, so a request replaced anywhere below `Logging` records no route. Inside the gate the order is fixed:

1. The transport is resolved. A request that a trusted proxy hands on counts as HTTPS when it carries exactly one `X-Forwarded-Proto` that says `https` or `wss`. Traefik writes `wss` for a WebSocket. The proxy's own TLS hop does not count, since it says nothing about how its client connected. Any other request counts as HTTPS when its connection is TLS. [Trusted proxies](#trusted-proxies) says which requests a proxy hands on.
2. The response headers are set: `SecurityHeaders` from `GateConfig.Security`, then `Strict-Transport-Security` from `GateConfig.HSTS` when the request counts as HTTPS, then, on a protocol surface's path, `Referrer-Policy: no-referrer` and `Cache-Control: private, no-store`. Every answer from here on carries them, refusals included.
3. The `Host` check. A `Host` the live authority list does not admit is answered 403 `host_not_allowed`.
4. A request that counts as HTTPS has its path checked as [`CanonicalPaths`](requests-and-responses.md#canonicalpaths) checks it, and is answered 400 `non_canonical_path` when the check refuses it, or passed on to the chain. A trusted proxy's request that counts as plain is answered 403 `auth_https_required` when it is a write or carries a credential, and 400 `forwarded_proto_required` otherwise, naming the header the proxy must set. Neither is ever redirected.
5. On the HTTP port only, a direct client's plain request takes the rest of the order: a method other than `GET` or `HEAD` is 403 `auth_https_required`; so is a request with a body, decided from the length the server parsed, which is -1 for a chunked body, but for a key from home where you allow it ([API keys over plain HTTP from home](#api-keys-over-plain-http-from-home)), which is passed on once its path is checked; a path the `CanonicalPaths` check refuses is 400 `non_canonical_path`, which covers a target that is no path, in asterisk or opaque form; a protocol surface's request is served or refused through the surface's own `Refuse`; any other request carrying a credential is 403 `auth_https_required`; and the rest get a 308 to the same path and query at the HTTPS port.

The path check runs on every arm that passes a request on or redirects it, after the `Host` check, so a probe with a foreign `Host` learns nothing about route spellings, and before the surface arm, so a non-canonical path is not sent to the HTTPS port only to be refused there. A hand-typed non-canonical path on an SPA or static route, such as `//settings`, gets the 400 instead of the redirect `ServeMux` would answer.

The `auth_https_required` and `forwarded_proto_required` answers of steps 4 and 5 carry `Connection: close`, so the server closes the connection rather than read on through a body nobody will read. On HTTP/2 the server turns it into GOAWAY. A large upload can therefore see the connection close before it reads the status.

The 308 goes to the authority-list entry the `Host` matched, at the HTTPS port your app passes to `HTTPGate`. It is never built from the raw `Host`, so a page cannot use it to send a browser to a name of its choice, and an owner who types the HTTP address of an IP literal lands on the HTTPS port at the same address. The port is left out when it is 443.

A credential is an `Authorization` header, a cookie whose name is in `CredentialNames.Cookies`, or a query parameter whose name is in `CredentialNames.QueryParams`. Only names are read, never a value. A cookie part with no `=` or a name that is not a token, and a query name that does not decode, count as a credential, since they cannot be proved not to be one.

## Opening it

```go
ports, err := httpserver.OpenPorts(ctx, &httpserver.PortsConfig{
	Name:    "myapp",   // every certificate carries myapp.internal
	DataDir: "/config", // the keys in tls/, the public bundle in tls-public/
	Addrs:   httpserver.PortAddrs{HTTPS: env.HTTPSAddr, Plain: env.PlainAddr, Ops: env.OpsAddr},
	Settings: httpserver.PortSettings{
		PublicURLs: saved.PublicURLs, Aliases: saved.Aliases, TrustedProxies: saved.TrustedProxies,
		OpsHosts: saved.MonitoringNames, Files: saved.Certificate,
	},
	Metrics: metrics, Healthz: healthz, Readyz: readyz,
	Logger:  logger,
})
if err != nil {
	return err
}
// Build your calls here: those for the settings use ports.Check and ports.Apply.
return ports.Run(ctx, &httpserver.Site{
	Handler:         mux,    // your page and your calls
	PagePolicy:      policy, // from SPAPolicy, empty for an app without a page
	Errors:          catalog.Responder(),
	CredentialNames: func() httpserver.CredentialNames { return names },
	Drain:           func(ctx context.Context) { hub.Close(ctx) },
	Inner:           []httpserver.Middleware{httpserver.Gzip()},
})
```

- **What fails a start:** two addresses that would share a socket, a port that is taken, and certificates that do not open. `errors.Is(err, httpserver.ErrPortsCertificates)` tells the last one, for an app that goes on without its ports. A wrong entry in the settings never does: it counts for nothing, the log line `httpserver.settings.refused` names its place, and it is a condition.
- **The log** says once where the app answers: `httpserver.ports.opened`, with `https`, `plain` and `ops`. An app that logs its version as [`lifecycle.Begin`](https://pkg.go.dev/github.com/cplieger/go/core/lifecycle) does needs no such line of its own.
- **Each request** that reaches the app and that `Site.Log` does not skip has one line, `httpserver.request.answered`, with the address of the visitor as `client_ip`. Behind a trusted proxy that is the address the proxy saw. Where the container runtime hands visitors on under an address of its own, the line has that one. So your log holds addresses of people. Say so in your guide, for example: "Each line about a request names the address it came from. The lines stay for as long as Docker keeps the log."
- **The limits** are the same in every app: 10 seconds for the header of a request and 64 KiB for its size, 30 seconds for the body, 60 for the answer. A handler that needs longer, for an upload or an open line, moves its own deadline with `http.NewResponseController(w)`. That does not help a call that waits for another server, since nginx gives up after 60 seconds as well. Give the other server 45 seconds, and make a job of what can take longer. A handler that waits before it answers, for news for example, needs nothing for a wait of up to 55 seconds.
- **A page** also gets `Cross-Origin-Opener-Policy: same-origin`, so that a window which opened it, or which it opens, cannot send it elsewhere. Its `Permissions-Policy` shuts the camera, the microphone and the location. An app that uses one of them says so in `PagePermissions`. A sign-in at another site has to go by a redirect, since the page loses a window it has opened there.
- **Who a request comes from** is `ports.Visitor(r)`: the peer, the visitor whom a trusted proxy names, whether the peer is the visitor, and whether the request came over HTTPS. Give it to whatever counts or limits by address, above all to your sign-in. A sign-in that does not know the visitor's address counts everybody behind a proxy as one, and a stranger's wrong passwords hold up the owner. An app built on [access](https://github.com/cplieger/access) hands it over as it is: `ClientAddr: func(r *http.Request) access.ClientAddr { return access.ClientAddr(ports.Visitor(r)) }`. The answer is what the port judged as the request arrived, so it stays the same while somebody saves other proxies.
- **`Outer`** runs before the access log. A middleware that only adds a value to the context belongs there. **`Inner`** runs between the gate and `Handler`. Nothing in it may replace the request, or the access log loses the route.
- **A stop** calls `Drain` once, for what would hold it up: held requests, open lines and every WebSocket. For the held rows of [httpwire](https://github.com/cplieger/go/tree/dev/httpwire) that is `API.Shutdown`. `Drain` and the open requests have five seconds, side by side. When both are done or the time is over, the connections that are left are cut and their contexts end. `Run` returns when no handler runs any more, so nothing you close after it is still in use. A handler that listens neither to its context nor to `Drain` holds `Run` up.
- **An app that answers `/healthz` before its store is open** opens the ops port itself with `ListenOps` and leaves `Addrs.Ops` empty. Its `HostPolicy` asks `ports.OpsHosts` once the ports are there. Or it opens all ports, serves a page that says why, and opens them again when the store is there.

### When a person changes the settings

Ask `ports.Check(ctx, &settings)` with the context of the request that saves them, before you store anything. Refuse the save when an entry is wrong (`Hosts`, `OpsHosts`, `Proxies.Positions`), and when the person would shut themselves out:

- `LosesName`: they came by a name that is no longer in the list.
- `LosesProxy`: they came through a proxy that would no longer be trusted.

A certificate from outside has a check of its own, `ports.CheckFiles(ctx, settings.Files)`. It reads the files, so ask it before your save begins and not inside it: a share that hangs would hold up every other save. Its answer tells which files the machine has, so give it only to an owner who has just signed in, and never while somebody still types. Refuse the save for either of these:

- `Wrong`: the files cannot be used. Its `Reason` is in the [table below](#a-certificate-from-outside).
- `LosesName`: their browser remembers that this name has a certificate it trusts, and would refuse your app's own.

When the settings are stored, `ports.Apply(ctx, &settings)` puts them in force on every port. It needs no restart, and it fails only when no certificate could be issued, with nothing changed.

`ports.Conditions()` returns what is wrong now with the certificates, the names and the proxies, ready for your app's list. [Conditions](#conditions) explains each code.

## The pieces one by one

The order is the one the gates need: the `Host` check runs before any other check, and the transport answers come before any route.

```go
// 1. Read the settings. A refused entry is a condition, never a failed start.
trusted, proxyRefused := httpserver.NewTrustedProxies(ctx, settings.TrustedProxies, logger)
authorities, hostsRefused := httpserver.NewAuthorities(settings.PublicURLs, settings.Aliases)

// 2. Check the three addresses before anything is built or bound.
https := httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: env.HTTPSAddr}
plain := httpserver.ListenSetting{Name: "PLAIN_LISTEN_ADDR", Addr: env.PlainAddr}
if err := httpserver.CheckListenAddrs(https, plain, httpserver.ListenSetting{Name: "OPS_LISTEN_ADDR", Addr: env.OpsAddr}); err != nil {
	return cleanup(err)
}

// 3. Keep the certificates. This binds nothing, and creates Dir and the
// bundle's directory, so the app makes neither.
certs, err := httpserver.OpenCerts(ctx, httpserver.CertConfig{
	Dir: "/config/tls", TrustBundleFile: "/config/tls-public/bundle.pem", FixedName: "myapp.internal", Logger: logger,
}, authorities)

// 4. Bind the HTTPS, HTTP and ops ports.
httpsLn, err := httpserver.ListenTLS(ctx, https, certs)
plainLn, err := httpserver.Listen(ctx, plain)
ops, err := httpserver.ListenOps(opsCtx, opsConfig)

// 5. One GateConfig for both gates, each below Logging and Recoverer.
cfg := httpserver.GateConfig{
	Certs:           certs,
	Trusted:         trusted,
	CredentialNames: func() httpserver.CredentialNames { return names },
	Security:        []httpserver.SecurityOption{httpserver.WithCSP(policy)},
	HSTS:            httpserver.HSTS{MaxAge: 365 * 24 * time.Hour},
	Errors:          catalog.Responder(),
}
httpsGate, err := httpserver.HTTPSGate(cfg)
httpGate, err := httpserver.HTTPGate(cfg, httpsPort)

// 6. Serve both product ports and ops under one RunWithOps.
err = httpserver.RunWithOps(ctx, ops,
	httpserver.Served{Server: httpserver.New(httpserver.Chain(routes, httpserver.Logging(), httpserver.Recoverer(), httpsGate)), Listener: httpsLn},
	httpserver.Served{Server: httpserver.New(httpserver.Chain(routes, httpserver.Logging(), httpserver.Recoverer(), httpGate)), Listener: plainLn},
)

// 9. After RunWithOps returns, the same cleanup.
return cleanup(err)
```

Write one cleanup function and register each step with it as the step succeeds. On any error before `RunWithOps` is called, it closes every listener bound in step 4 and not yet handed over, ends the ops listener's listen context, then calls `certs.Close()` if step 3 succeeded and `trusted.Close()`, and joins every error. After `RunWithOps` returns, which owns the listeners, it does the same with nothing left to close but the two stores. `Certs.Close` and `TrustedProxies.Close` each stop the goroutine their constructor started and return once it has, so a stopped app leaves no library goroutine behind. The package's `listener_example_test.go` runs this order and fails it at each step.

Only these stop a start: a clash between the three addresses, `OpenCerts` refusing (the fixed name, the directory, a key file that does not load or is refused by the checked open), a bind that fails, `ListenOps` refusing its config, and a gate refusing its `GateConfig`. A refused trusted-proxy entry or host-list entry never does. Each is reported by position, and the app raises its condition.

Mount no `SecurityHeaders`, no `CrossOrigin` and no `CanonicalPaths` of your own on a product port. The gates apply all three, so each header and each refusal has one writer, and no middleware below a gate sets one of them again. Mount nothing between the gate and your mux that replaces the request: the gate copies the matched route back to the request `Logging` holds, so the access line and `RequestMetric.Path` name the route, also for a route that panics.

## The authority list

`NewAuthorities(publicURLs, aliases)` builds the one list every reader shares: the public URLs and aliases the app is reached by, each an `https` URL, an alias being an origin with no path beyond `/`. An entry outside that grammar is refused by position in `AuthorityRefusals`, and a blank one is skipped but keeps its index. The list's `Host` policy admits every listed host and, by themselves, every IP literal and `localhost`, on every product port.

Five readers take the list from the live certificate generation, so one `Certs.Save` moves all of them at once: the serving certificate's names, the `Host` check, the 308 target, the origins `CrossOrigin` admits and the serving fingerprint. On a host-list save, call `NewAuthorities` with the new lists. Ask `authorities.Admits(r)` with the request that saves them, and refuse the save on false: the person would shut themselves out. Then call `Certs.Save(authorities, persist)`. `persist` stores the whole new settings or returns an error having stored none of them. When its write can report an error after it took effect, it reads its own destination back before it answers. `Save` publishes only once `persist` returns nil. An error from `persist` or before it changes nothing. An error after it is the serving certificate file's write: the new settings are saved and served, and the next `Save` with the same list, the renewal or the next start rewrites the file.

Below a gate, `MatchedAuthority(ctx)` answers the entry the request's `Host` matched, its host with its port when the entry keeps one, and `CountsAsHTTPS(ctx)` answers the transport decision above. With no gate they answer `""`, false and false. Build any URL a handler sends back, such as a link in an email, from configuration or from `MatchedAuthority`, never from `Host`. A test of a handler that reads `MatchedAuthority` marks its request as gated with `r.WithContext(httpserver.WithTestAuthority(r.Context(), "app.example"))` instead of building a gate; `CountsAsHTTPS` stays false. Production code never calls it, because the gates set the authority themselves, and a production call marks a request no gate checked as gated.

`MatchedAuthority` says a gate matched the request, not which writes its cross-origin check covered. `CrossOriginCovers(r, names)` answers that: true when the gate ran `r` through a `CrossOrigin` check over every cookie in `names`, matched in any letter case, and, when `names.EveryWrite` is set, over every write. A gate checks the names its `GateConfig.CredentialNames` answered for the live `Certs` generation, so a cookie name it returns after a `Save` is covered from the next one, and a gate whose names hold no cookie and no `EveryWrite` checks no write. Every gate checks each WebSocket that names an `Origin`. Outside a gate it answers false; below one, names with no cookie and no `EveryWrite` are always covered. A library that serves cookie-authenticated writes reads it with its own names before serving one. A test marks its request with `WithTestAuthorityCovering(r.Context(), "app.example", names)`, under which `CrossOriginCovers` answers true for `names` and any names they cover; `WithTestAuthority` covers no cookie and no `EveryWrite`.

## Certificates

`OpenCerts(ctx, cfg, authorities)` keeps three key files in `CertConfig.Dir`, a private directory it creates asking for 0700 and reads as `filepath.Clean` leaves it, so a link or anything but a directory there fails the start: `root.pem`, the root certificate and its key, `leaf.pem`, the serving certificate and its key, and while a rotation is staged, `root.candidate.pem`. Each is written asking for 0600 and opened with a check that it is a regular file, not a link, and owned by the process. The root is an ECDSA P-384 certificate for about ten years, created at the first start and never replaced by the app itself. The serving certificate is ECDSA P-256, valid for 45 days, names the fixed name, `localhost`, the loopback addresses and every host the authority list names, and is re-issued 15 days before it expires and on every host-list save, retried every 10 minutes after a failure. A new certificate is served from the next TLS handshake, so no connection is dropped.

`Dir` is an absolute path, and a `Dir` the start finds must be a directory the process owns. The start opens `Dir`'s parent for reading at every start, so the process needs read and search permission on that parent, and write permission too when the start creates `Dir`.

A key file everybody can reach, by its mode or an access-control entry, is read and logged at each read, except the read-back after a write that reported an error, as a Warn `httpserver.file.reachable` with `file`, its name, `reach`, who else can reach it, as filesafe's `CheckDataFile` reports it, and `detail`, the command that closes it. One that only a user or group you admit can reach logs nothing. A `Dir` others can reach is used too, judged on the handle the store opens, and filesafe logs it. Both lines go to `CertConfig.Logger`, with every other line of the filesafe calls the store makes.

On macOS and the BSDs filesafe reads no access-control list, so every reach there is unproven: each key file read but the read-back logs the line, and filesafe warns at each key file write. Each key file read there opens `Dir` for reading, so the process needs read permission on `Dir`, not only search permission, and a link put at a key file's name between the check and the open is followed only when it reaches the file the check inspected. On Windows `OpenCerts` fails at `Dir`, since filesafe makes no owner-only directory there.

`CertConfig.FixedName` is a name of your choice that no public DNS resolves for you: an ASCII name of at most 64 bytes, such as `myapp.internal`, made of dot-separated labels. Each label is 1 to 63 letters, digits and hyphens and neither starts nor ends with a hyphen. The last label is not all digits, and not `0x` followed by hex digits or nothing. A proxy on another machine sends it as the TLS server name and checks the serving certificate against it.

`CertConfig.TrustBundleFile` is where the public trust bundle is written, as PEM: the live root's certificate, and while a rotation is staged, the candidate's. Each write asks for 0644 without dropping the access-control entries its directory passes on, so the filesystem's own rules decide the final entries. A bundle holding the right certificates is not written again for its mode, and its reach is not logged, since it is public. It holds no key. The bundle's directory is opened once at the start, and every bundle read and write goes through that directory, so replacing it, or pointing a link at its path elsewhere, takes effect at the next start. Point a proxy and every local client at it: it is what they trust, and they trust every certificate in it. It must not name a key file in `Dir`, or the name a refused key file is moved to, in any letter case.

`OpenCerts` creates the bundle's directory at 0755 when it is absent, so an app needs no mkdir of its own, but never that directory's parent: a missing parent fails the start. To create it, the start opens the parent for reading, so a first start needs read, write and search permission on the parent. A bundle directory that already exists needs only search permission on its parent: under a parent the app may not read, create the directory beforehand, owned by the app's user, or give that user write permission on it. A first start that stops after creating the directory and before setting its mode can leave it at the mode the umask allows, and later starts use it as found: give it 0755 by hand.

One known limit comes with the create: it gives back no handle, so the start opens the new directory again by name before it sets its mode. In that instant another user who can replace entries in the parent can put an empty directory the app's own user owns at the name, and the start gives that directory 0755. Keeping the bundle directory's parent writable only by the app's user prevents it. Running the app as a non-root user limits it to an empty directory of that user's own.

`Certs.RootFingerprint()` and `Certs.ServingFingerprint()` are the SHA-256 of each certificate's DER. A host verb prints both, so the operator can compare the one the browser shows before typing anything past its warning. Pin the root, or trust the bundle, never the serving certificate, whose fingerprint changes at every re-issue.

`Certs.RootFinalWindow()` reports whether the root is inside its last 90 days, and the store logs one Warn when it enters them. `Certs.Facts()` gives the facts the app's conditions read.

### A certificate from outside

Another program can hand your app a certificate that browsers trust: certbot, acme.sh, lego or Kubernetes. `CertConfig.Files` names the two files by their full paths, the certificate with those that certify it (certbot's `fullchain.pem`, not `cert.pem`) and its key. An empty `CertFiles` changes nothing.

- A browser that asks for a name in it gets it. For the bare address of the machine, for `localhost`, the fixed name and any other name, once it has run out, and for a client that cannot use its kind of key, the app serves its own certificate as before. So the bare address of the machine works whatever happens to a renewal.
- The store reads both files every minute. A renewed pair is served from the next connection on, without a restart, and it does not matter whether a file or only a link has changed.
- A pair is taken when the key belongs to the certificate, the certificate is valid now and it names a host. Otherwise the last good one stays. certbot changes its two links one after the other, so a fault counts when a second look finds it.
- A pair that cannot be used never stops the start. `CertFacts.FilesError` says why, from the start on. A share that hangs holds the start up for ten seconds at most.
- A fault that is told, and the end of the last good certificate, are two conditions of their own: `tls_files_failing` and `tls_files_expiring`. The second begins with the last fifth of the certificate's life, 18 days of 90 and at most 30, and stays until a new one comes.
- The key is RSA or ECDSA. Browsers take no Ed25519, and get the app's own certificate then.
- The files may belong to anybody. One Warn tells when everybody on the machine can read the key.

`Certs.UseFiles(ctx, files, persist)` changes the pair while the app runs, for two fields on a settings page. It reads and judges the pair, calls `persist`, and serves the pair once `persist` returns nil. A pair that cannot be used is a `*CertFilesError`. Its `File` names the field, `certificate` or `key`, and its `Reason` is the code to show there:

| `Reason` | What to tell the person |
| --- | --- |
| `half` | Only one of the two files is set |
| `bad_path` | It has to be a full path |
| `missing` | Nothing is there |
| `link_broken` | It is a link, and `Target` is missing on its way. Often only a part of the folder is mounted: certbot's `live` needs `archive` beside it |
| `unreadable` | The app may not read it, it is no file or larger than 1 MiB, or its share did not answer within ten seconds |
| `malformed` | There is no certificate, or no key, in it, or the key has a password |
| `mismatch` | The key belongs to another certificate, or the file does not begin with the app's own but with one that certifies it |
| `expired`, `not_yet_valid` | The certificate has run out, or its time has not begun |
| `no_host_name` | The certificate names no host |

Let only an owner who has just signed in reach `UseFiles`, and no API key. The reasons tell which files the machine has, and the pair decides what every browser trusts.

Two things change for a name that the certificate from outside has, so tell them to your operator:

- **A browser remembers that the name is safe.** The gates send `Strict-Transport-Security`, which counts only on a connection without a warning, so it begins to count with this certificate. When the certificate has run out or is taken away, such a browser gets the app's own under that name and offers no way past its warning. Open the app by the address of its machine then.
- **A program that trusts the bundle alone no longer gets a certificate from it under that name.** Let it ask for the fixed name or for `localhost`, as a proxy on another machine does.

### Root rotation

Nothing replaces the root on its own. Two host-only verbs, run against the serving process and never reachable from a product or ops route, rotate it:

1. `Certs.StageRoot()` creates a successor, writes it as `root.candidate.pem`, adds it to the trust bundle and returns its fingerprint. The live root keeps signing. Between the two phases, the operator gets every client and proxy to trust the bundle as it now is.
2. `Certs.ActivateRoot(candidate)` makes that candidate the live root: it writes it over `root.pem`, serves a certificate it signed from the next connection, removes the candidate file and leaves only the new root in the bundle. Given the live root's fingerprint, it finishes an earlier activation that stopped partway.

A refusal from either, and from `OpenCerts`, is a `*RootRefusalError`, read with `errors.As`. Its message is fixed text naming the refusal, with no path and no fingerprint at any `fmt` verb, and the host verb prints the fingerprints from its fields and the file names from its `File` and `Sibling` methods, and `errors.As` reaches the failure underneath. Its `Reason()` says which refusal it is, so the host verb words each one for the operator by switching on it, and logs its `String()` as the reason field, never `Error()`'s text. The set only grows:

| `Reason()` | `String()` | Meaning |
| --- | --- | --- |
| `RootFileUnreadable` | `root_file_unreadable` | `root.pem` does not load |
| `RootCandidateWithoutRoot` | `candidate_without_root` | a candidate root file sits with no `root.pem` beside it |
| `RootCandidateUnreadable` | `candidate_unreadable` | the candidate root file does not load |
| `RootFingerprintUnknown` | `fingerprint_unknown` | no candidate is staged, and the fingerprint given is not the live root's |
| `RootFingerprintNotStaged` | `fingerprint_not_staged` | the fingerprint given is not the staged candidate's |
| `RootFileNotLive` | `root_file_not_live` | `root.pem` and the live generation name different roots |
| `RootStatesDisagree` | `states_disagree` | `root.pem`, the live generation and the candidate all disagree |
| `RootKeyFileMovedAside` | `key_file_moved_aside` | a commit found an unexpected key file and moved it aside, named by `Sibling` |
| `RootKeyFileNotMoved` | `key_file_not_moved` | the same, but the move did not take or could not be confirmed: remove the file at the name by hand, if one is there, before the next call or start |

The operator keeps a copy of `root.pem`, taken at the first start and after every activation. When `root.pem` is gone beside a staged candidate, `OpenCerts` refuses to start: either restore the copy, or rename the candidate to `root.pem`, which makes it the root and costs every client a re-pin.

When a commit write reports an error and its read-back finds another file, the store moves that file aside as `<name>.refused-<fingerprint>`, as `<name>.refused-unloadable-<hash>` when it does not load, or as `<name>.refused-unreadable-<random>` when it cannot be read at all, and refuses with the new name in the refusal's `Sibling`, or as `RootKeyFileNotMoved` with no `Sibling` when the move did not take or could not be confirmed; the host verb prints it in every form, and an app that lists the private directory for the operator lists all three. A move never replaces an earlier unreadable file. The library never reads a `.refused-` file again. The operator inspects and removes it.

## The gates

`HTTPSGate(cfg)` guards the HTTPS port, and `HTTPGate(cfg, httpsPort)` the HTTP port. One `GateConfig` serves both:

| Field | Meaning |
| --- | --- |
| `Certs` | the store whose live generation the gates read. Required |
| `Trusted` | the trusted-proxy set and the host's relay addresses. Required |
| `CredentialNames` | your credential names, called on each request a gate tests for a credential and once per generation for `CrossOrigin`. Required |
| `Security` | the options of the gates' own `SecurityHeaders` step |
| `Surfaces` | your protocol surfaces |
| `HomeKeys` | whether an [API key from home](#api-keys-over-plain-http-from-home) passes the HTTP port |
| `HSTS` | the `Strict-Transport-Security` policy, with a `MaxAge` of at least one year |
| `Errors` | the responder every refusal of the gates' own is written through; nil means `WriteError` |
| `Logger` | the construction warnings; nil means `slog.Default` |

A gate is not built, and the start stops, for a nil `Certs`, `Trusted` or `CredentialNames`, an `HSTS` `MaxAge` under one year, a cookie name that is not an HTTP token (named by its position, never by its text), or a surface with an empty prefix, one not starting with `/`, or two overlapping. `HTTPGate` also refuses a surface with a nil `Refuse` or a credential outside `CredentialNames.QueryParams`, and a port outside 1 to 65535. A `Preload` the header cannot carry is dropped from it and logged.

`CredentialNames` holds your app's cookie names (an app built on access returns `CookieConfig.Names()`), every query parameter name a route takes as a credential, each surface's included, and `EveryWrite`, which you set when a browser attaches another credential to your writes by itself: a cached HTTP Basic login, a TLS client certificate, or network position with no sign-in.

Each gate mounts one `CrossOrigin` per certificate generation, built from `CredentialNames` and the generation's list: its `Origins` are the list's origins, its `Hosts` the list's `Host` policy. With no cookie name and no `EveryWrite`, it checks no write, only the WebSockets that a page opens. A refusal is 403 `cross_origin_refused` through `GateConfig.Errors`. A cookie name your `CredentialNames` starts returning without a settings save or a restart reaches `CrossOrigin` at the next `Certs.Save`, while the gates' own credential tests read the new name at once. A non-token name returned then fails that `Save` with nothing changed.

HSTS goes out on every answer to a request that counts as HTTPS and on no other, so an app behind a TLS-terminating proxy that forwards `X-Forwarded-Proto: https` sends it. A browser that holds the policy for a name switches to `https` and keeps the port it was given, so on an HTTP port other than 80 a name never reaches the 308. Publish the HTTPS port under the same number it listens on, and give the break-glass URL in full with that port. An IP address never matches an HSTS policy, so the address form always reaches the redirect.

## Protocol surfaces

A protocol surface is a path whose clients poll it over plain HTTP with a credential in the query and cannot trust a local root, such as a Torznab feed. Declare each in `GateConfig.Surfaces`:

```go
httpserver.ProtocolSurface{
	Prefix:      "/torznab",
	Credentials: []string{"apikey"}, // also listed in CredentialNames.QueryParams
	Refuse: func(w http.ResponseWriter, r *http.Request, code errcode.Code) {
		writeTorznabError(w, 100, "use HTTPS") // the protocol's own error, answered 200
	},
}
```

On the HTTP port, a bodyless `GET` or `HEAD` from a direct client whose escaped path passes the path check and is under `Prefix` is a surface request. It reaches your routes when the client's address is loopback or private (RFC 1918 or RFC 4193) and is none of the host's [relay addresses](#trusted-proxies), and the request carries no `Authorization` header, no cookie of yours and no credential parameter but the surface's own. Every other surface request goes to `Refuse` with `auth_https_required`, which is recorded as the request's refusal although `Refuse` answers 200. While the relay addresses cannot be read, no client is admitted. Before the surface arm, both gates answer 400 `non_canonical_path` to a path `ServeMux` would clean, such as one with `//`, `.` or `..`. They answer the same to a segment that percent-decodes to `.`, `..` or a string holding `/` or `\`, such as `/torznab/a%2F..%2Fb`. Neither the surface's routes nor its `Refuse` see such a path. A trailing slash is canonical and stays a surface request.

`Refuse` must write an error your protocol's clients treat as a failure, never an empty result; pin it with a test of your own. Neither `Refuse` nor the surface's handler may set `Referrer-Policy` or `Cache-Control`: both gates set `no-referrer` and `private, no-store` on every answer under a surface prefix, on every arm. Both gates refuse a `Prefix` that is `/`, is not a clean path escaped or decoded, or holds an encoded `/` or `\`, such as `/torznab/`, `/feed/%2e%2e` or `/torznab%2Fx`.

The HTTP port's allowance for a surface holds only where each client's source address reaches the app unchanged: host networking, or published ports with Docker's userland proxy off. Otherwise a client arrives from a relay address and is refused, and uses the HTTPS port or the proxy. With host networking, a client on the same host arrives from the host's own address, so it uses `127.0.0.1` or the HTTPS port. A client reaching the app across a network you do not trust uses the HTTPS port or a tunnel.

## API keys over plain HTTP from home

A script or a dashboard at home often cannot trust your app's certificate. With `HomeKeys` in `GateConfig` or `Site`, the HTTP port hands its request on to your routes instead of answering 403 `auth_https_required`. All of this has to hold:

- The one credential is a key: exactly one `Authorization` header, `Bearer` and a value. A cookie of yours or a credential in the address refuses the request.
- The client is one that reaches a [protocol surface](#protocol-surfaces): its address is loopback or private, and none of the host's [relay addresses](#trusted-proxies).
- The request has no `X-Forwarded-For`, `X-Real-IP` or `Forwarded`. A proxy that you have not named sends one of them for a client that can be anywhere.
- The `Host` and the path have passed the same checks as over HTTPS.

Any method passes, also with a body, because a script writes too. A page of another site cannot send such a request: a browser asks first with `OPTIONS`, and the port refuses that. On a surface's path the surface's own rule stays.

**The key has crossed the network in clear.** So your sign-in decides what a key may do that came this way, and `CountsAsHTTPS` answers false for it. Refuse a key there that may manage people or other keys.

A program on the server itself that calls a published Docker port by the host's address arrives from the bridge's gateway, which is a relay address, and is refused. It uses the container's name or the HTTPS port.

In a Docker swarm and in Kubernetes a visitor from the internet can arrive under a private address of the cluster, without a header that tells. Leave `HomeKeys` off there, or keep the HTTP port unpublished.

## Trusted proxies

`NewTrustedProxies(ctx, entries, logger)` builds the trusted-proxy set from your stored entries and returns the positions it refused. An entry is an address or a network. Refused are a text that is neither, an address with a zone and a network that names everybody, such as `0.0.0.0/0` or `::/64`, which holds every IPv4 address in its IPv6 form. A refused entry counts for nothing, and the others stay trusted. With no entry, no proxy is trusted.

A proxy in Docker has no fixed address, so your operator enters the network it shares with your app, such as `172.18.0.0/16`, and never one that its visitors come through. Every machine in that network can then claim to be any visitor, and that a visitor's connection was encrypted. Say so beside the setting. Its machines stay clients of their own as well. A request without a header that a proxy writes is taken for the machine's own, so another app in the network can call yours over HTTPS or poll a surface. A machine entered by its address is a proxy and nothing else. So a proxy that writes no header, as nginx without any `proxy_set_header`, has to be entered by its address: in a network it would pass for a neighbour, and its visitors' plain connections for encrypted ones.

**A network never covers the host's relay addresses.** A container runtime can hand on the visitors of a published port under one of them, and those are strangers:

- Docker uses the default gateway's address for some visitors, for example over IPv6 when the container has none.
- Rootless Podman uses the container's own address on the networks you make with it, before version 6 for every visitor.

`Live()` returns the network in pieces that leave the default gateways and the host's own addresses out. A proxy that runs on the host and not in a container can reach the app under one of these addresses too. For it, your operator enters that address by itself. Whoever reaches the published port may then be able to name any client, so the port must not be open to the internet.

**A proxy can be unable to see its visitors too.** In a container under rootless Podman, every visitor can reach the proxy under the proxy's own address. It then names itself in `X-Forwarded-For`, and what stands before that is the visitor's own text. The app believes nothing from there on and counts the visitor as the proxy, so all its visitors share one limit for wrong passwords. Give such a proxy a network that keeps its visitors' addresses, such as `pasta` or host networking. Two proxies that share one address, such as two programs on the host, have to reach each other over loopback, `127.0.0.1` or `::1`, where a proxy that names itself is believed. The app cannot tell them from one proxy that sees its visitors there, so trust a loopback address only when the front proxy sees where its visitors come from.

In a Docker swarm, visitors of a published port arrive from the `ingress` network. Its addresses are no relay addresses of the host, so your operator enters only the overlay network the proxy is in, never a range that holds `ingress` as well, such as `10.0.0.0/8`.

The set logs one line for the networks and one warning for a relay address entered by itself, at the start and whenever that changes. Their `positions` attribute counts from 1, while `Refused().Positions` stays zero-based.

The set watches the host's routes and interfaces and reads the relay addresses again on each change. While they cannot be read, single addresses stay trusted and networks do not, and a warning says so. `TrustedProxies.Replace(entries)` swaps in a saved set and returns its refused positions. Its error, after `Close`, means nothing was saved to it. `Live()` and `Refused()` answer the current set and refusals. `Refused().Relays` holds the positions of entries that are a relay address of the host, in whatever spelling they were entered. They are trusted all the same.

Before a page saves trusted proxies, ask `Check(r, entries)` with the request that saves them. It judges the entries as `Replace` would and changes nothing:

- **`refused.Positions`** are the malformed entries. Refuse the save.
- **`refused.Relays`** are the default gateways and the host's own addresses. Only a proxy that runs on the host itself needs such an entry, and through it, whoever reaches a published port may name any client. Say so and ask the person before you save it.
- **`refused.RoutesUnreadable`** means that the host's addresses cannot be read now, so nobody can tell whether an entry is one of them. Refuse the save, and say that it can be tried again.
- **`admits`** is false when the request that saves would be refused with the new entries, such as when the proxy it came through is taken away. Refuse the save, or the person shuts themselves out.

## Conditions

`ConditionCodes()` returns the codes this package raises, to append to your own `health.Codes` with `slices.Concat`. Your one condition function derives each condition from the facts `Certs.Facts`, `TrustedProxies.Refused` and the `AuthorityRefusals` and `HostSettingRefusals` you kept, every instant already in UTC whole seconds:

| Code | From |
| --- | --- |
| `tls_root_expiring` | `RootFinalWindowSince`, with the `not_after_at` and `root_fingerprint` facts |
| `tls_reissue_failed` | `ReissueFailedSince` |
| `tls_leaf_file_unwritten` | `LeafFileUnwrittenSince` |
| `tls_candidate_root_invalid` | `CandidateInvalidSince` |
| `tls_files_failing` | `FilesFailedSince`, with the `file` and `reason` facts from `FilesError` |
| `tls_files_expiring` | `FilesExpiringSince`, with the `not_after_at` fact from `FilesNotAfter` |
| `trusted_proxies_refused` | `Positions` and `RefusedSince`, one condition per position, its id the position in decimal |
| `trusted_proxies_unverifiable` | `RoutesUnreadable` and `UnreadableSince` |
| `host_list_refused` | the refused positions and `Since`, ids `public_url.<n>` and `alias.<n>` |
| `host_list_empty` | `Since`, when the list holds nothing valid |
| `host_setting_refused` | `HostSettingRefusals`' positions and `Since`, ids `setting.<n>` and `source.<n>` |

`Ports.Conditions` does all of this for an app on `OpenPorts`. Ship an alert on `tls_root_expiring`, and pin the ids with your own `Check` test.

## The ops listener

Bind the ops listener to loopback, or to a network only your scrapers reach. Its `Host` check is always on: it answers an IP address, `localhost` and the names that `OpsConfig.Hosts` or `OpsConfig.HostPolicy` lists, and refuses every other `Host`, even with nothing listed. An entry no `Host` can match is dropped with a Warn line naming its position, counting from 1, and the check stays on. [Server and shutdown](server.md#the-ops-listeners-host-check) has the details.

## What your documentation tells the operator

An app on the listener documents for its operator:

- the break-glass URL in full, with the HTTPS port, and that its fingerprint is compared with the host verb's before anything is typed past the browser's warning
- the root's two-phase rotation, the operator's steps between and after the two verbs, the copy of `root.pem` taken at the first start and after every activation, and the two ways out when `root.pem` is gone beside a staged candidate, with the re-pin the second one costs
- that a `.refused-` file in the private directory is one the library refused and moved aside, which it never reads again and the operator inspects and removes
- the trust bundle's path, for the proxy and local clients, and that they trust every certificate it holds
- the fixed name, and for a proxy on another machine, that it trusts the bundle and never needs `root.pem`, which holds the root's key, sends the fixed name as the TLS server name and verifies the serving certificate against it with verification on
- that the proxy and local clients pin the root or trust the bundle, never the serving certificate
- that a name holding an HSTS policy never reaches the redirect on an HTTP port other than 80, and that the HTTPS port is published under the number it listens on
- the ops listener's binding
- what a trusted-proxy entry may be, that every machine in a trusted network can claim to be any visitor, and the deployment that keeps a client's source address
- that apps that do not trust each other never share the address the HTTPS port is reached at
- for a protocol surface, the source-address condition above and the HTTPS port or a tunnel for a client on a network the owner does not trust
- a working URL for each way a caller that sends a credential gets in: through the proxy, by trusting the bundle, or on the HTTP port as a surface client
- that a credential cookie name changed without a settings save or a restart reaches the cross-origin check at the next save
