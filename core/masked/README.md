# masked

A secret that prints as `[redacted]` wherever it ends up: in a log, an error, JSON, or deep in something somebody prints while looking for a fault.

```go
token := masked.NewSecret(text)
req.Header.Set("Authorization", "Bearer "+token.Reveal()) // the one place that needs it
```

It guards against mistakes, not against who can read the app's memory.
