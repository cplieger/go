# envx

The few settings an app takes from its environment, with everything that is wrong said at once.

```go
env := envx.New(os.LookupEnv)
listen := env.String("LISTEN_ADDR", ":8080")
workers := env.Int("WORKERS", 4, 1, 64)
every := env.Duration("SCAN_EVERY", 6*time.Hour) // "off" is 0
token := env.Secret("GITHUB_TOKEN") // or the file GITHUB_TOKEN_FILE names; MustSecret if the app needs it
if err := env.Err(); err != nil {
	return err
}
```

For what it does not know, such as a list, take `String` and put your own error beside its own: `errors.Join(env.Err(), err)`.

A secret given empty, given twice, or in a file that cannot be read is an error: an app must not start without the protection somebody meant to give it. A message shows a wrong value only when it looks like a short number or word, since people paste passwords into the wrong line. It never shows what stands in a `_FILE` setting.
