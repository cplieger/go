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

- The scheme and the host are in lowercase.
- Port 443 of `https` and port 80 of `http` are left out.
- One slash at the end is dropped. `https://nas.example/` and `https://nas.example` are one address.
- An IPv6 address is written as a browser writes it.

The path stays as it is written, apart from its last slash. Hand `String()` of the joined address to `http.NewRequest`, as above, and not the `*url.URL`: where the setting had no path, its path has no slash in front. `JoinPath` resolves `..`, so look at a part that comes from outside with `urlform.CheckSegments` before you join it.

## What is refused

The error is a `*BaseURLError`. Its text says what to change and never holds the address, so you can log it and show it. `Advice()` is that sentence without the name of this library in front, for a message of your own, such as `"the address of the server: " + e.Advice()`. Its `Reason` is a word for your own sentence:

| `Reason` | The setting |
| --- | --- |
| `malformed` | is no full address, such as `nas.example` without `https://`, or holds a space, a line break or a letter outside ASCII. An IPv6 address without brackets and a port that is no number read so too |
| `scheme` | has a scheme other than `https` and `http`, as `sonarr:8989` has |
| `plaintext` | begins with `http://`, and you did not pass `AllowPlaintext` |
| `user_info` | holds an `@`. Ask for a user name and a password in their own setting, and send them in a header. An `@` in a path is written as `%40` |
| `host` | has a host that is neither a name nor an IP address, or one with a dot at its end. A name with an underscore, such as `my_sonarr`, is fine |
| `port` | has a port outside 1 to 65535, an empty one or one with a zero in front |
| `query` | holds a `?` or a `#` |
| `path` | has a path with `..`, a double slash, an encoded slash or a character such as `{` that has to be escaped |

A password can hold a `/`, a `?` or a `#`. The address then looks as if its host were the user name, and a request would go there. That is why every `@` counts, wherever it stands.

`AllowPlaintext` is for a server on a network that the user trusts. Everything sent to it, a key included, can be read on the way.

`ParseBaseURL` does not look where an address leads. A server at home has a private address, and that is fine for a setting of the person who runs the app. For an address that a stranger can set, use [ssrf](../../ssrf/README.md).
