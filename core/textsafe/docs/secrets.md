# Taking a known secret out of a text

An error of another service can quote the key you sent it, and that text ends up in a log or on a page. Every function that gives back text takes the secrets your program knows as its last arguments, and writes `[redacted]` in the place of each one:

```go
reason, cut := textsafe.SanitizeSingleLineCapped(body, maxReasonBytes, "...", apiKey, token)
slog.Warn("upstream refused", "reason", reason, "reason_truncated", cut)
```

`Sanitize`, `SanitizeSingleLine`, their `Capped` and `Bounded` forms, `ReadCapped`, `CapBytes`, `CapBytesTail`, `SanitizeError`, `NewBudget`, `NewSingleLineBudget` and `Untrusted.SingleLine` all take them. Without a secret nothing is searched.

The other forms of an `Untrusted` take none, since an interface fixes how they are called. For a text that can quote your key, use `Sanitize(u.Raw(), apiKey)` in their place. `Raw` and `BearerCredential` give back the exact bytes, which is what they are for.

## What is found

- **A secret as it is**, also where two secrets overlap. A run of them becomes one `[redacted]`.
- **A secret as JSON or a URL writes it**, such as `a\"b`, `a\u0022b` or `a%22b` for `a"b`, and `a+b` for `a b`. Writers differ in what they escape, so each character may stand in any of its forms.
- **A secret that cleaning puts together or changes.** A key with a line break in it stands with a space in a text that was cleaned before, also where that text was escaped afterwards, and a key with a space can come from two lines.
- **A secret that crosses the cap.** The capped functions look past the cap for the end of a secret that begins before it. They read no more than the cap and twice the length of the longest secret in its longest form, so the mark of a long key does not push the reason behind it out of the text. Where a text quotes several keys, it can end before the cap. Where `...` would complete a secret, the text ends without it.
- **What `[redacted]` and the letters beside it spell.** For a secret that is part of the word `[redacted]` itself, `***` stands in its place.

## A text you have yet to read

The body of an answer is read up to a limit, since nobody knows how long it is. `ReadCapped` does that and gives back what `SanitizeCapped` gives for the whole text:

```go
reason, cut, err := textsafe.ReadCapped(resp.Body, maxReasonBytes, "...", apiKey)
```

It reads twice as far past the cap as a secret can reach, and one byte that tells whether the text goes on. A read that fails gives no text with its error, because half a secret could be the last thing that came. For a log line or a title, take the text to one line with `SanitizeSingleLine`.

## What is not found

- **Another encoding**, such as Base64, hexadecimal or HTML. Pass that form as a secret of its own.
- **A secret that was escaped twice**, such as JSON inside a JSON string. It matters for a key with a line break, a quotation mark or a character that a URL escapes. Pass that form as a secret of its own.
- **Half a secret.** If you cut a text yourself before you pass it, its last bytes can be the beginning of a secret. An `io.LimitReader` cuts like that. Let the capped functions cut, and read with [`ReadCapped`](#a-text-you-have-yet-to-read).
- **A secret split over two values of a `Budget`.** Each value is searched by itself.

An empty secret is passed over. A short one is taken out wherever its letters stand, so a password of two letters leaves holes in many words.
