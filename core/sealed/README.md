# sealed

Encrypts the few values an app stores and must not lose to somebody who gets only its data: passwords for other services, second factors, tokens.

```go
keys, err := sealed.OpenKeyFile("/data/keys/app.key")
if errors.Is(err, fs.ErrNotExist) && noDataYet {
	keys, err = sealed.CreateKeyFile("/data/keys/app.key")
}
s := keys.Sealer()
text, err := s.Seal("settings/smtp.password", []byte(password)) // store text
password, err := s.Open("settings/smtp.password", text)         // the same purpose, else ErrInvalid
```

- **It protects** a copy of the data without the key: a lost backup, a database file somebody was sent. It does not protect against who runs as the app's user or as administrator; they can read the key.
- **Keep the key file apart from the data, and keep a copy of it.** Without it the values are gone; there is no way back.
- **A purpose** names what the value is for. A value does not open for another one, so nobody who can write to the data can put one field's value into another.
- **`ErrInvalid` never means "empty".** An app that takes a second factor it cannot open for "none set" lets the password alone in.
- **`KeyFile.Change`** gives the app a new key: everything is written anew, then the old key is removed. A stop anywhere loses nothing. `parts/stopped` makes a command of it. After a key was stolen, change the key and then the secrets themselves, since the thief may have read them.
- **`ID`** of a `Sealer` or `KeyFile` is a number to write into each data file; at the start ask `Has` for it (`bolttable.Options.Key` does both). A foreign key is then told from a damaged value. Never compare with `ID`: a change of the key that was cut short leaves two keys, and either may be in the data.
- **The log says so** once at the start when every user of the computer can read the key; `KeyFile.Exposed` is for a page that shows it.

The formats and test vectors are in [docs/format.md](docs/format.md).
