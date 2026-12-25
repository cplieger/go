# slogx

An app's log the way all our apps write it: to standard error, as text or JSON, in UTC.

```go
level, err := slogx.Setup(env.String("LOG_LEVEL", ""), env.String("LOG_FORMAT", ""))
if err != nil {
	return err
}
level.Set(slog.LevelDebug) // later, while it runs
```

- `Panic` is what a recovered panic is logged with: Go's own words or only the type, since a value can hold a key, and where it happened.
- `Rarely` keeps a line that somebody outside could cause again and again from filling the log.
- One line of Go's own HTTP client repeats what a server sent unasked, which can be a password; it is cut short.
