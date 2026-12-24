# link

Addresses from somebody else.

```go
// siteAddress is a *url.URL that a relative link counts from, nil for none.
u, err := link.Web(entry.URL, siteAddress) // http or https with a host, no user name or password before it
if err == nil && link.Within(u.Hostname(), "nyaa.si") { ... }
```

`Web` reads an address the way a browser does, so nothing hides behind a tab, a backslash or a strange scheme. It says that a link may be shown. Before the server itself fetches an address from outside, use `outbound/ssrf`, which also checks where the name leads.
