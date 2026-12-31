# Settings

This page shows how your app keeps its settings in its store with the package `settings`. It is for the developer of an app.

## A section

Values that a person saves with one button are a section. Your app describes it with a struct.

```go
type Mail struct {
    Host string `json:"host"`
    Port int    `json:"port"`
}

mail := &settings.Section[Mail]{
    Name:    "mail",
    Default: func() Mail { return Mail{Port: 587} },
    Check:   checkMail,
    Secrets: []settings.Secret{{Name: "password", For: []string{"host", "port"}}},
}
all, err := settings.New("notes", sealer, httpwire.FieldsRefused, mail)
```

`httpwire.FieldsRefused` is the check of the types that your page sends, such as a number of days with a least and a most. What is stored is held to it as well, because an update can have moved a limit. Without httpwire write `nil`.

"notes" is the name of your app. An exported file has it, so no other app takes that file. Put `all.Part()` into the `Parts` of your file, before your own. The sealer comes from [`sealed`](https://pkg.go.dev/github.com/cplieger/go/core/sealed) and seals the secrets.

## Reading and saving

```go
err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
    saved, err := mail.Set(ctx, tx, "Alice", settings.Input[Mail]{Tag: tag, Mark: mark, Value: value})
    if err != nil || saved.Repeated || len(saved.Changed) == 0 {
        return err
    }
    return planDeliveries(ctx, tx, saved.Value)
})
```

`Set` is a part of your own save. What follows from a setting is saved together with it, or nothing is. Only that hangs on `Changed`. What else the same button saves, you save also when `Changed` is empty.

A page can send a save again by itself when no answer came. `Mark` tells you: a text that is equal for two sendings of one save and for nothing else. Make it from who sends the save and from everything they send. Use a key for it, because it is stored and a save can hold a password. When `Repeated` is set, that save has already landed with everything beside it. Save nothing then, and answer with what `Set` returns. Without a mark such a save gets `ErrStale`.

A section that nobody has saved has a tag too, so two people who both save it for the first time do not write over each other. Every `Set` gives a new tag, also when nothing of the section is new. So two people who change only your rows beside it do not write over each other.

| `Set` returns | What happened | What your app does |
| --- | --- | --- |
| `ErrStale` | somebody else has saved the section since the page was loaded | shows the stored values, which `Set` returns too |
| `errcode.FieldErrors` | a value is not right, or a key such as `Authorization` holds a secret in the open (`FieldOpenSecret`) | marks the fields |
| `Repeated` | the page sent the same save once more after a broken connection | saves nothing, and answers as if it had |
| an empty `Changed` | nothing of the section is new | nothing that follows from the section |

`Check` has to take the default, for example a mail server that nobody has named yet. `New` refuses a struct with `omitempty`, because a chosen "off" would then read as the default. It also refuses the option `string`, and a password in the open.

A switch that saves by itself uses `Change`, which reads the section inside the save. Two people with two switches never get in each other's way.

Make a field a pointer when "never chosen" has to stay apart from "off": it follows your default until a person chooses. Setting it to `nil` in `Change` goes back to never chosen.

A path names a field as the page has it: a field of a struct after a dot, the key of a map in brackets. So `Changed` says `retry.times`, `headers[X-App]` or, in a section that is a map, `[medium].memory`. Let `Check` answer in the same form. A key that cannot stand in the path of an error, such as `/config`, is told at its map.

A check of two sections runs in the same save, after `Set`. Return `errcode.FieldErrors` with the name of the section before each path: `settings.Join("profiles", "[medium].memory")` is `profiles[medium].memory`.

A stored value that a stricter version no longer takes does not keep a person from saving another field. For that, each finding of your `Check` names the fields it rests on:

```go
func checkMail(f settings.Findings, m Mail) {
    if m.Port < 1 || m.Port > 65535 {
        f.RefuseRange("port", errcode.Range{Min: new(int64(1)), Max: new(int64(65535)), Of: errcode.RangeValue}, "port")
    }
    if !m.TLS && !local(m.Host) {
        f.Refuse("tls", "needs_tls", "tls", "host")
    }
}
```

When none of these fields has changed, the finding was there before, and the save goes through. In the example, a person who enters another host is asked about `tls` again. A finding that names no field, or one that does not exist, always stands. So what you forget to name annoys somebody and lets nothing dangerous pass.

Read a section with `Get` where your app acts by it, each time anew. A copy in memory can show what a save has taken back. Name the fields that this place rests on:

```go
h, err := history.Get(ctx, tx, "days")
if errors.Is(err, settings.ErrInvalid) {
    return nil // delete nothing until a person has saved the days again
}
```

After an update a stored value can be one that your app no longer takes, or that it cannot read at all. `Get` gives `ErrInvalid` then, and never the default in its place, since nobody has chosen that. Stop the one thing that rests on it, and go on with everything else. Another field of the section does not matter to this call. Without a name all of them have to be valid. A section that nobody has saved is valid and has its defaults.

Your page takes `Stored`. It has the values with everything that is wrong with them, so that a person can repair it.

## Secrets

A page never gets a secret. `Stored.Secrets` says how each one is:

- `not_set`: nobody has given one.
- `usable`: it is there.
- `again`: a person has to give it again, after a restore or because the key of the sealer is lost.

`For` names the fields a secret was given for. It is `settings.Always` for a service with one fixed address. An empty field changes nothing. A secret that is typed counts as changed, also when it is the same, so nobody can find out by trying whether a guess is right. `settings.Clear()` removes a secret. When a person changes the host, the password goes on with the new one, and the history says so.

No value may have a name like `password`, `token` or `Authorization`. `New` looks at the names of your fields, and `Set` at the keys of your maps. The key of a struct or of another map is the name of a row, such as a profile, and may be any.

`Try` is for a button such as "test the connection". It returns the values and secrets as a save would leave them, and saves nothing. As with a save, the stored password goes with another host.

A list of things that each have a secret, such as connections, is a table of your own. `Seal` and `OpenSealed` are for its column, and `Part.Secret` keeps that column out of a backup.

### When the key file is missing

Without its key no secret opens. A disk that comes late at one start looks the same as a lost key, so do not make a new key while something sealed is stored:

```go
n, err := settings.Sealed(ctx, tx, "connections.token") // the sections, and your own columns
if err == nil && n == 0 {
    // nothing would be lost, so a new key can be made
}
```

`OpenKeyFile` of `sealed` makes no key. So open the store with its sealer first, then count, and only then call `Create` of the key file. When `OpenKeyFile` gives an error, the file is there and cannot be read: go on with `&sealed.Sealer{}`, which has no key, and do not call `Create`. Count in each file of your store that has secrets, for one key seals them all.

With an error nobody knows, so make none then either. Otherwise go on without the secrets, and say which file is missing. When it is back, everything opens as before. Only a person decides that the key is lost. Leave the old values where they are, since a key can turn up later: the secrets of a section are `again` until somebody has given them, and `OpenSealed` answers `ErrDoesNotOpen` for those of your own. `n` is how many have to be given again.

## After an update

- A new field of a struct has its default. A list or a map is taken as it was stored, so a new field in its entries is empty.
- A field that is gone is dropped at the next save.
- A value that `Check` or its type no longer takes stays, and `Stored.Invalid` names it. `Get` gives `ErrInvalid` to whatever rests on it, until a person has looked. An app that deletes by such a setting would otherwise delete by a value nobody has chosen.
- `Settings.Conditions` has one condition for each section with such a value, `settings_invalid`, so a person hears of it before they open the page. Put `settings.ConditionCodes()` into the list of your app, see [Conditions](conditions.md).
- A field that has another type now has its default in `Stored`, and `Stored.Invalid` and `Stored.Unread` name it. So does an entry of a list or a map, but it is empty. The next `Set` keeps these values, since a person has seen them on the page, and `Changed` and the history name them. `Change` leaves them as they are stored, so a switch or one machine of a list never settles what belongs to another. Name the paths a person had on the page, such as `"[a]"`, and what they saw there counts from then on, also when they changed nothing.
- A field that changes its meaning, or a section or secret with a new name, needs a step of your own on `settings_sections` and `settings_secrets`. A secret stays usable under its new name.

## After a restore

The settings of the backup hold, with these exceptions:

- A section with `Local` belongs to this installation: its address, the mail server, the sign-in service, the trusted proxies. It stays as it is today. What the backup has stands in `Stored.Offered` and has no effect. Show both to an owner, and let only an owner take them, after signing in once more. The next `Set` ends the offer, whether it takes the values or not. Without this, a backup from somewhere else could send the next link for a new password through its own mail server.
- A secret of today stays where all fields in its `For` say the same. The others have to be given again, also those that only the backup knows of.

Going back with `sqlitestore.Back` brings the secrets of then, each with the address of then. One that a person has cleared since is there again. A section with `Local` keeps today's values and today's secrets.

## Export and import

`Export` writes the sections as one JSON text, with the tables you name and without a secret:

```go
text, err := all.Export(ctx, db, map[string]settings.GiveRows{"connections": nil})
```

A section or a field that your app no longer has stays out. The file says which secrets there were, so an import on a new machine asks for them. `Import` takes it in a save, all of it or nothing. The file has to be of the same app with the same steps, because the same number can mean minutes in one version and hours in the next. So call `Update` first, with the same tables as for `Export`:

```go
text, err = all.Update(ctx, db, text, map[string]settings.GiveRows{"connections": nil})
```

It takes a file of an older version of your app through the steps that came since, in an empty file of its own, and answers it in the form of today. A file of today comes back as it is. Rows of a table that a step has replaced move along, as in an update. What a step puts into every new file stays out, unless the file says something of it: it would take the place of what a person has today. So an empty table that was replaced since clears nothing, unless new files have rows in it. A library that your app no longer uses is left out too.

A file that cannot come in is `ErrOtherForm`, and often a second error says what a person can do:

| Also | What it means | What a person can do |
| --- | --- | --- |
| `sqlitestore.ErrNewer` | a newer version wrote it | update this app first |
| `sqlitestore.ErrEdited` | it is from too long ago: this version has given up or changed a step since | bring it into a version in between, and export it there |
| `sqlitestore.ErrRule` | something in it does not fit a table or a later step | choose another file |
| none of these | it is of another app, or no file of settings | choose another file |

No step reaches rows that a function of yours has given, so your `TakeRows` also has to read the form of the version before.

When the person who moves the settings may not see or save some sections, use `all.Without("address")` for both calls. The export leaves them out. The import leaves them as they are and offers nothing of the file for them.

A table goes out with its own columns. Give a function in place of `nil` when those say nothing on another machine, such as the number of a row in another table. It answers the rows as the file has them, with texts, numbers and lists. It cannot give out a column that is secret, so say in a field of your own whether there was a secret.

For a table of your own, your function takes the rows. Only your app knows which of them keeps the secret it has today. Such a row keeps today's binding too, or the secret no longer opens.

A form that is only known while the app runs is a `Section[map[string]any]`. Its numbers are `float64`, so they are exact up to 2^53.

## The history

`Changes` returns who has changed which field and when, the newest first. It never has a value. The newest 1,000 changes stay.
