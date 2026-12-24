# Reading a bearer credential

This page is for a server that takes a bearer token in the `Authorization` header, and for the config check that validates a token an operator sets. It gives the exact grammar `BearerCredential` and `IsToken68` accept and the reason for each rule.

## The reader

`BearerCredential(r.Header)` returns the credential and true, or `""` and false. Answer false as a missing credential, for example with 401 and a `WWW-Authenticate: Bearer` challenge:

```go
token, ok := textsafe.BearerCredential(r.Header)
if !ok {
    w.Header().Set("WWW-Authenticate", "Bearer")
    http.Error(w, "unauthorized", http.StatusUnauthorized)
    return
}
// compare token with subtle.ConstantTimeCompare, or look up its digest
```

It returns the credential as the header holds it and never logs it, wraps it or puts it in an error. Keep it out of your own logs too.

It takes the whole header, as a `map[string][]string`, rather than one line, so a caller cannot hand it only the first `Authorization` line. `r.Header` and a `textproto.MIMEHeader` pass as they are. It reads only the canonical key `Authorization`, the one an `http.Header` stores, so a map you build by hand must use that key. textsafe does not import `net/http`, so a program that uses only its sanitizers links no HTTP stack.

## What it accepts

True needs all of these, and anything else answers false:

- Exactly one `Authorization` line. RFC 9110 section 5.3 lets a sender repeat a field line only for a comma-separated list field, and credentials are not one, so a second line, even an identical one or a `Basic` line, never picks the credential.
- The scheme `Bearer` in any ASCII case, so `bearer` and `BEARER` match (RFC 9110 section 11.1). A scheme with a non-ASCII look-alike letter does not.
- One or more spaces after the scheme, the `1*SP` of RFC 6750 section 2.1. A tab is not a space there, so a tab after the scheme answers false.
- A credential that `IsToken68` accepts, with nothing after it. An empty credential, a trailing space, a second credential, a comma list and the `key=value` auth-param form all answer false.

| `Authorization` | Answer |
| --- | --- |
| `Bearer abc.DEF-123` | `abc.DEF-123`, true |
| `bearer abc` | `abc`, true |
| `Bearer`, two spaces, `abc` | `abc`, true |
| `Bearer abc==` | `abc==`, true |
| `Bearer`, a tab, `abc` | false |
| `Bearer` and one space | false |
| `Bearer abc` and a trailing space | false |
| `Bearer abc def` | false |
| `Bearer token="abc"` | false |
| `Basic YWxhZGRpbjpvcGVu` | false |
| two `Authorization` lines | false |

## Checking a configured token

`IsToken68(s)` reports whether `s` is a token68: one or more of `A-Z a-z 0-9 - . _ ~ + /`, then any number of `=` (RFC 9110 section 11.2, the same grammar as RFC 6750's b64token). A client cannot send a token outside it as RFC 6750 defines, so `BearerCredential` never returns one.

Check a token the operator configures with `IsToken68` when the app starts, and refuse one that fails with a message naming the allowed characters. Without the check, such a token fails later as a silent 401 on every request.

```go
if !textsafe.IsToken68(cfg.Token) {
    return errors.New("AUTH_TOKEN: use only A-Z a-z 0-9 - . _ ~ + / and trailing =")
}
```

Keep the token itself out of that error, as the example does.
