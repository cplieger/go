# Addresses from a setting

This page describes `ParseBaseURL`, for a developer whose app asks for the address of a server, such as `http://nas.example:8989/sonarr`, and joins its own paths to it.

```go
base, err := httpclient.ParseBaseURL(setting, httpclient.AllowPlaintext(true))
if err != nil {
    return err
}
url := base.JoinPath("api", "v3", "series").String()
```

## One form

These spellings of one address come back the same, so you can store and compare the answer:

- The scheme and the host are in lowercase. A name outside ASCII is written as a browser sends it, so `http://sönarr` is `http://xn--snarr-jua`.
- Port 443 of `https` and port 80 of `http` are left out. A zero in front of a port is dropped, and so is a colon with no port behind it.
- Slashes at the end are dropped, and several in a row become one, as `JoinPath` makes them anyway. `https://nas.example/` and `https://nas.example` are one address.
- A character in the path that a request cannot hold is escaped, such as the space in `/tv shows`.
- An IPv6 address is written as a browser writes it.

A dot at the end of the host stays, as in `http://sonarr.:8989`. It says that the name is whole, so that no search domain of the home is added to it. Without it the key could go to another server.

The path stays as it is written otherwise. Hand `String()` of the joined address to `http.NewRequest`, as above, and not the `*url.URL`: where the setting had no path, its path has no slash in front. `JoinPath` resolves `..`, so look at a part that comes from outside with `urlform.CheckSegments` before you join it.

## What is refused

The error is a `*BaseURLError`. Its text says what to change and never holds the address, so you can log it and show it. `Advice()` is the part that says what to change, for a message of your own, such as `"the address of the server: " + e.Advice()`. Its `Reason` is a word for your own sentence:

| `Reason` | The setting |
| --- | --- |
| `malformed` | is no full address, such as `nas.example` without `https://`, holds a line break, or begins or ends with a space. An IPv6 address without brackets and a port that is no number read so too |
| `scheme` | has a scheme other than `https` and `http`, as `sonarr:8989` has |
| `plaintext` | begins with `http://`, and you did not pass `AllowPlaintext` |
| `user_info` | holds an `@`. Ask for a user name and a password in their own setting, and send them in a header. An `@` in a path is written as `%40` |
| `host` | has a host that is neither a name nor an IP address. A name with an underscore, such as `my_sonarr`, is fine. One that ends in a number, such as `sonarr.1`, is not, since a browser takes it for an IP address |
| `port` | has a port outside 1 to 65535 |
| `query` | holds a `?` or a `#` |
| `path` | has a path with a part that is `.` or `..`, a backslash or an encoded slash, which servers read in more than one way |

A password can hold a `/`, a `?` or a `#`. The address then looks as if its host were the user name, and a request would go there. That is why every `@` counts, wherever it stands.

`AllowPlaintext` is for a server on a network that the user trusts. Everything sent to it, a key included, can be read on the way.

`ParseBaseURL` does not look where an address leads. A server at home has a private address, and that is fine for a setting of the person who runs the app. For an address that a stranger can set, use [ssrf](../../ssrf/README.md).
