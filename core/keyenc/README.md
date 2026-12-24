# keyenc

Several values in one key that no other list of values can give.

```go
key := keyenc.Join("gitea", "git.example.com:3000") // gitea:git.example.com\:3000
parts, err := keyenc.Split(key)
```

`kind + ":" + name` gives one key for `"a:b", "c"` and for `"a", "b:c"`: a cache then answers with the wrong thing, and nothing says so. Values without `:` and `\` stay as they are, so most keys look the same as before. A list inside a list is a key inside a key.

More than 8 KiB of values become `sha256:` and a digest, which `Split` cannot take apart.

The key of a list never changes, since keys are stored. The package `@cplieger/keyenc` gives the same ones in a page's code.
