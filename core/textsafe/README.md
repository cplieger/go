# textsafe

Text from somebody else, fit to show and to log.

```go
title := textsafe.Line(entry.Title, 200)                     // one line, nothing that moves the cursor or turns the writing
note := textsafe.Text(entry.Notes, 4000)                     // line ends stay
why := textsafe.Line(textsafe.Redact(answer, token), 300)    // first the secret, then the length
```

It does not make text safe for HTML, a shell or SQL: those have their own ways.
