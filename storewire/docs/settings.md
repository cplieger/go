# Settings over the API

The package `settingsapi` gives the settings of your app its calls: read a section, save it, ask what a save would refuse, the history, a file to take away and a file to bring in. The values lie in [sqlitestore/settings](../../sqlitestore/settings), and the calls are rows of your [httpwire](../../httpwire) table.

## What a person does

Somebody opens "Mail", changes the port and saves. It is saved, or the port is marked with the reason. When somebody else has saved "Mail" since they opened it, they are told and lose nothing they typed. The password shows as "is set", never as text. A program does the same with the same calls.

## Describe a section

A section is a struct of your app. Its secrets stand in a struct of their own, one `httpwire.Secret` for each, by the names that the section of the store gives them.

```go
type Mail struct {
	Host Host `json:"host"`
	Port Port `json:"port"`
	User Name `json:"user"`
}

type MailSecrets struct {
	Password httpwire.Secret `json:"password,omitzero"`
}

mail := &settings.Section[Mail]{
	Name:    "mail",
	Default: func() Mail { return Mail{Port: 25} },
	Secrets: []settings.Secret{{Name: "password", For: []string{"host", "port", "user"}}},
}
set, err := settings.New("notes", sealer, httpwire.FieldsRefused, mail, scan)

adapter, err := settingsapi.Adapter(settingsapi.Set{
	Name: "settings", Settings: set,
	File: func() (*sqlitestore.DB, error) { return files.DB("app") },
	Read: readAccess, Save: saveAccess, May: may, // where they ask for two rights
	Who: func(ctx context.Context) string { return account.Name(ctx) },
	Rows: []settingsapi.Row{
		&settingsapi.Section[Mail, MailSecrets]{Section: mail, Title: "Mail", Codes: []errcode.Code{"mail_no_password"}},
		&settingsapi.Section[Scan, settingsapi.NoSecrets]{Section: scan, Title: "Scan"},
	},
})
```

List the adapter in the `Adapters` of your table and mount its rows. Register `settingsapi.SecretState` and `settingsapi.Effect` with `wiregen.StringEnum`, so that your document names their words. The file of the settings needs `settingsapi.Part()` beside the part of the sections, for [what an app does before anybody has looked](#settings-that-nobody-has-looked-at).

A field that can be without a value is a `httpwire.Null`, as in `Limit httpwire.Null[Days]`. Its `null` says what your page says with it, such as "for ever" or "nobody has chosen", and a program can send the section back as it was answered. Look at its `Valid` before its `V`, which is 0 beside a `null`: in `Removes` a step from "for ever" to 30 days is a shorter time. A `*httpwire.Null[Days]` may be left out of a save as well. It is `null` then, and in Go a nil, so ask `d != nil && d.Valid`. `Adapter` refuses any other field that is a pointer, since a save does not take its `null`. An entry of a list or a map can be a pointer.

Each section of `settings.New` needs a row, and `Adapter` refuses a set where one has none: the file of the settings holds every section, so it would bring one in with no right and no rule in front of it. Where your app reads and saves a section by calls of its own, such as one machine out of a map, set `OwnCalls` in its row: then it gets none of the three calls, and its rights and its `Rule` still hold for the file.

Every field but a `*httpwire.Null` is sent with each save, so leave `omitempty` out. A field that is sent as empty is empty then.

## The calls

| Call | Address | What it does |
| --- | --- | --- |
| `settings.mail.get` | `GET /settings/mail` | The section, its tag, and how each secret is |
| `settings.mail.save` | `PUT /settings/mail` | Saves it whole, under its tag |
| `settings.mail.save.check` | `POST /settings/mail/check` | What the save would refuse now, what is closed, what it warns of |
| `settings.sections` | `GET /settings/sections` | Every section that you may read, without its values: never saved, no longer valid, a secret is missing, and what the app does by it that nobody can take back. And what the app lacks to work, and whether somebody has confirmed the settings |
| `settings.confirm` | `POST /settings/confirm` | Says that the settings are right, under the tag of `settings.sections`, so that the app goes by them in everything, and deletes by them a day later |
| `settings.changes` | `GET /settings/changes` | Who changed which fields and when. Never a value |
| `settings.export` | `GET /settings/export` | One JSON file with every section, less those of the installation that you may not read, and the tables that belong to them. No secret |
| `settings.import` | `POST /settings/import` | Takes such a file, all of it or nothing |
| `settings.import.check` | `POST /settings/import/check` | What such a file would change, and saves nothing |
| `settings.all` | `GET /settings/all` | Every section with its values. Only with a `settingsapi.All` among the rows |

A section looks like this, and a save sends the same `value`:

```json
{
  "value": { "host": "mail.example.org", "port": 25, "user": "ada" },
  "tag": "K3JQ7WZ2M5T8R4X6N9P1C0VBAD",
  "secrets": { "password": "usable" },
  "saved": { "at": "2026-12-28T05:12:09Z", "by": "ada" }
}
```

```json
{
  "value": { "host": "mail.example.org", "port": 587, "user": "ada" },
  "secrets": { "password": "a new one" }
}
```

- **A secret** is `not_set`, `usable` or `again`, which means that a person has to type it again. One that is left out of a save, or empty, stays. `"clear": ["password"]` removes it. While your app runs without a key it can use, a save with a secret answers `secret_without_key` and saves nothing. One without is judged and saved as always.
- **The tag** goes into `If-Match`. A save under an old one answers `stale_version` and changes nothing. There is a tag before the first save too, so two people who both save for the first time do not write over each other.
- **A repeat** after a broken connection is known. It saves nothing and answers the section as it is now.
- **`offered`** is what a backup or a file says of a section that belongs to this installation, such as its address. It has no effect until a person saves it.
- **`invalid`** names what a newer version no longer takes of what is stored.
- **A field that is refused** begins with `value` or `secrets`, in the save as in the check, or with `clear` for a name in that list.

## Rules that need more than the section

The section's own `Check` sees its values. `Rule` sees the rest: another section, the rows of your app, whether a secret is there.

```go
Rule: func(ctx context.Context, q sqlitestore.Queryer, f *settingsapi.Findings, was *Mail, now Mail) error {
	if now.User != "" && f.Secret("password") == settings.NotSet {
		f.RefuseSecret("password", "mail_no_password", "user")
	}
	return nil
},
```

A rule runs in the turn of the save, and all other saves wait for it. So look at everything outside of the store before, in `Look`: whether a file is there, or a folder on a share that can hang. `Rule` finds the answer with `settingsapi.Looked(ctx)`. A check and an import do not run `Look`, and `Looked` is nil then: a check runs while somebody types and asks for no recent sign-in, so it must not tell what your server has. The person reads it when they save.

The codes you refuse with, here `mail_no_password`, stand in the `Codes` of the row and in the catalog of your table, and those you warn with in `Warns`. That goes for the section's own `Check` too. A code that is missing there fails the call with `internal_error`, and the log says which row it was.

It runs in the save, in the check and in an import, so all three say the same, but for what `Look` finds. It reads and changes nothing. It finds the rows of your app as they were, since every `Saved` runs after it, also in an import. `was` is the section from before, nil the first time. `q` holds the new one already during a save, so compare with `was`.

The names at the end say what a finding rests on. When none of them has changed, the finding was there before and only warns. So a rule that is new after an update keeps nobody from changing something else. A limit in a type, such as `Range`, has no such mercy: a stored value that is outside of it has to be put right with the next save. Refuse with `RefuseRange` where stored values may break the limit.

`Saved` writes what has to be saved in the same step, and gets the fields that are new. Its error takes the whole save back. What has to happen afterwards, such as starting a source anew, hears of it by `DB.OnSaved` with the name `settings.mail`.

Two functions of the `Set` stand around every write:

- **`Saving` is asked first,** inside the write: for a save, for one that is sent again, and for a file, also one that changes nothing. Use it for what has to be true in the moment of the write, such as that the caller is still an owner. It reads with the write's own `tx` and writes nothing. Its error takes the write back. Name its codes in the set's `Codes`, or map your errors in its `Owners`. A section with `OwnCalls` is saved by your own calls, so ask the same there.
- **`Landed` runs when a save or a file is on the disk, before the answer goes out.** Read the values there and take them over: the app then goes by them when the page hears that they are saved. When it fails, the page reads `internal_error` and the save stays. The same save sent again, or the next one, runs it again. One runs at a time, so keep it short. A section with `OwnCalls` takes its values over in your own calls, under a lock that your `Landed` holds too. What may come after the answer belongs into `DB.OnSaved`.

## Who may do what

`Read` and `Save` say it for all sections. A section that asks for another right names it in `ReadRight` or `SaveRight`, and a table of yours likewise. The set then needs `May`, which says whether whoever makes the call has a right. A section that belongs to the installation (`Local`) can name its whole access in `SaveAccess`, such as only a person who has just signed in.

**A save that deletes something asks for what the deletion asks for.** A shorter time for a history is such a save. `Removes` names the fields that delete something, and none when nothing is deleted. The words beside it say what that takes:

```go
Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"days"}}},
Removes: func(was, now History) (fields []string) {
	if now.Days < was.Days {
		fields = append(fields, "days")
	}
	return fields
},
RemoveRight:  "history.delete",
RemoveAction: "shorten_history",
```

| Who may delete it | `RemoveRight` | `RemoveAction` | `RemoveByKey` |
| --- | --- | --- | --- |
| Whoever has a right, a key among them | the right | | |
| A person, and no key | the right, if it takes one | the action | |
| A key with the right, or a person with the right and a recent sign-in | the right | the action | `true` |

With a `RemoveAction` your guard's `Person` says whether the sign-in is recent enough. All other saves need the section's own right alone. The refusal has the code `right_missing`, `person_required` or the one of your guard, and it stands at each field that would delete something, such as `value.days`. Nothing of the save is taken, so whoever sends it leaves these fields as they were and sends it again. A field whose stored value this version cannot read any more counts as one that deletes, since nobody knows what it was.

**A page can say it before anybody saves.** The check of the save, `settings.<name>.save.check`, warns with the code `save_deletes` and the `field` of each, such as `value.days`. It warns everybody who may read the section, also those who may delete, once nothing else in the form is wrong.

**Whoever mistypes a number has a day to set it right.** Give the job that deletes one more condition: what was there before `settingsapi.SparedBefore` stays for now.

```sql
delete from runs where ended_at < :limit and ended_at > :spared
```

It is the moment of the last save, or file, that deletes something by `Removes`, or of the last yes to `deletes`, for 24 hours. The first start of your app after that gives one more day, once for each save, since the server can have been off meanwhile. After that it is the zero time, and everything goes by the new number. What is newer than the save goes by the new number at once. A longer time counts at once too. A section with `OwnCalls` calls `Shorter` of its row in its own save.

Say how much goes, so that nobody has to guess what fewer days mean. `Losses` counts for one of these fields, and the warning then has a `count` and an `oldest_at` for the page: "In a day this deletes 212 runs, the oldest from 3 March. Until then you can set it back".

```go
Losses: func(ctx context.Context, q sqlitestore.Queryer, now History, field string) (settingsapi.Loss, error) {
	loss, _, err := sqlitestore.One(ctx, q, func(r *sql.Rows) (l settingsapi.Loss, err error) {
		var oldest sql.NullInt64 // no rows, no oldest
		if err = r.Scan(&l.Count, &oldest); oldest.Valid {
			l.OldestAt = time.UnixMilli(oldest.Int64)
		}
		return l, err
	}, "select count(*), min(ended_at) from runs where ended_at < ?", keepsSince(time.Now().Add(settingsapi.SpareTime), now.Days).UnixMilli())
	return loss, err
},
```

Count by the same condition as the job that deletes, here `keepsSince`, for the moment at which the day is over: what is not old enough yet can be by then. Where nothing would go, the check does not warn, and the save still asks for its right. A check runs while somebody types, so count by an index. Everybody who may read the section learns the number. If your history asks for a right of its own, give the section that `ReadRight`, or leave `Losses` out.

Two entries of a map whose keys no path can hold are told at the map, as one warning without a number.

A file of settings is asked in the same way, at `history.days`: only when a value in it really deletes something. In a set whose `Save` is `PersonOnly` every save asks for its action and every file for those of all sections, since a row that only a person may call asks first.

The calls over the whole file ask for every right that anything in it asks for. So whoever brings a file in changes nothing that they could not save by hand. A section that belongs to the installation (`Local`) is the exception, because a file never changes it: whoever may not read it gets a file without it, and from somebody who may not save it nothing is offered, nor from an API key where a person has to save it or a part of it. The answer names it in `kept`, and the list of the sections says whether something is offered. The list of the sections and the history leave out what the caller may not read.

`Adapter` takes two sets: `settings`, and `signin` for those of the sign-in, over a file of their own.

## Settings that nobody has looked at

An app can have data that is older than its settings. The version before kept them in a file, or somebody has brought a backup back. The app then goes by start values that nobody has chosen: a history that was to stay for ever is cut to 90 days in the first hour, and a folder that somebody had marked as unsafe counts as safe.

So an app does four things only once somebody has confirmed the settings: it deletes by age or number, it trusts, it shares with others, and it starts work that changes something outside of it. Everything else goes on.

Say it to the store first at each start, before any job runs:

```go
err := db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
	return set.Begin(ctx, tx, hasData) // set is the settingsapi.Set that Adapter gets
})
```

`hasData` is whether there is anything that the settings could delete, trust or share. A new app without any is confirmed from then on, so nobody is asked at a first start. When all your data is in the store, it is whether you have opened the store and not created it.

Ask before each of the four things, a deletion in the save that deletes. An error counts as no:

```go
err := db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
	if ok, err := settingsapi.Confirmed(ctx, tx, settingsapi.Deletes); !ok {
		return err // nothing is deleted yet
	}
	h, err := history.Get(ctx, tx, "days")
	if err != nil {
		return err // settings.ErrInvalid among them: nobody knows what somebody had chosen
	}
	spared, err := settingsapi.SparedBefore(ctx, tx, "history") // see above
	if err != nil {
		return err
	}
	return deleteOlder(ctx, tx, h.Days, spared)
})
```

Read the number there too, as the example does, and not from memory: somebody can have saved another one a moment ago. For a stored value that this version cannot read, or does not take any more, `Get` answers `settings.ErrInvalid` and no value. Name the fields that this place rests on, so that a wrong one elsewhere in the section stops nothing here. Such a value waits until somebody has saved another one, also after a yes.

An app that waits says so, and goes on with the rest. One that runs jobs elsewhere gives them no key before the yes, lets the running ones end and starts none. The package `backupapi` asks by itself and removes no old backup before.

**The status of your app says it too.** `settingsapi.Conditions` answers the condition `settings_unconfirmed` for your [`status.get`](../../httpwire/docs/binder.md), with what waits in its fact `effects` and since when. Add `settingsapi.ConditionCodes()` to your list of codes. The store has `settings_invalid` beside it, for a section with a value that is not valid any more: take `settings.ConditionCodes()` and `Settings.Conditions` in too. So an agent that asks what is wrong meets it, and so does the page "What waits for you".

**A page shows one line above everything** while `confirmed` of `settings.sections` is false, and `waits` has what the app leaves alone until then. The line leads to the settings in question, and "These are right" there calls `settings.confirm` with the `tag` of that list in `If-Match`. **Read the list first and the values after it.** Whenever you read the list again, read the values again too and show them. When one of them has changed since, or a restore has come between, the call answers `stale_version` and confirms nothing. So nobody says yes to what they have not seen. Whoever may not read every section gets no `tag`: show them "Ask its owner". Each section says in `effects` what the app does by it, and by which fields:

```json
{ "name": "history", "effects": [{ "effect": "deletes", "fields": ["days"] }] }
```

With `Losses` in the section it also says how much goes, as `deletes`, so that nobody says yes to a number of days without knowing what it means. The member is there while `deletes` waits, and it is empty where nothing goes:

```json
{ "name": "history", "effects": [{ "effect": "deletes", "fields": ["days"] }], "deletes": [{ "field": "days", "count": 212, "oldest_at": "2026-03-03T08:00:00Z" }] }
```

**After a yes to `deletes` everything stays for a day,** as after a save that shortens: `SparedBefore` has the moment of the yes. Nobody has chosen these values, and the version before can have kept everything for ever. `Losses` is asked for each field that `Effects` names for `deletes`, so name these as `Removes` does. An effect that names no field gets no number here, and the member is left out. A `Losses` that counts for a day later, as above, says here what is gone by tomorrow.

Name them in `Effects` of the section. In a section that is a map the fields are those of each entry, such as `hours` of each machine, and without `Fields` the whole map counts. A section with `Removes` has to name `deletes`. **What is in no `Effects` is never asked about,** so name each one.

**One yes is for all that waits, and it holds until something is new:**

- After a restore each effect that your app names is asked about, also when somebody had confirmed the settings of today.
- A file of settings that is brought in, and the settings of a backup, can be older than what somebody has chosen since, or lack a field. What they change is asked about. A program that brings a file in looks at what has changed before it calls `settings.confirm`.
- When a new version of your app goes by another value, such as fewer days, or by a field that is new, the effect that rests on it is asked about. The others go on. A field that has more below it, such as `retention`, counts with all of that.
- What somebody has saved is not asked about again. Whoever has chosen 400 days goes by 400 before and after an update.

`Begin` finds this out by itself, from `Effects` and from the values that the app goes by. A `Default` therefore gives the same each time: a number of days, and never the day that it means now.

When your data is in another file than the settings, a restore can bring that one back alone. What it brings can be older than the settings allow, so it would be gone within the hour. Give that file a table with one row that no backup has (`Part.NoBackup`). When the row is missing at a start and there is data, call `settingsapi.AskAgain` before `Begin`, and write the row again once the save of the settings has gone through. Delete the row in the `WentBack` of that file's part too: the way back can return that file alone as well.

The way back to an earlier state, such as by `store back`, is asked about too. What was new in that state is weeks older now, so a yes of then would let it go at once.

To confirm a start value that deletes is the same as to save it. So the call asks for what reading and saving every section asks for: their rights, a person where one of them takes a person, and a recent sign-in where a deletion does. Whoever lacks one of these is refused. After it `Landed` runs, as after a save. A save of one section confirms nothing, since it says nothing of the others.

The settings of the sign-in are no part of this.

## What the app cannot work without

Some apps can do nothing until somebody has told them something, such as the address of Sonarr or of Radarr. Say it once, in the set:

```go
Needs: [][]string{{"sonarr", "radarr"}, {"languages"}},
```

One of each group is enough. The names are sections and tables of the set. For something that is neither, such as a first machine that joins by itself, name it in `Needs` and say in `Has` whether your app has it. `settings.sections` answers in `missing` the groups of which nothing is set, and `[]` when this set has all it needs. It names a section or a table also for somebody who may not read it. A section is set when somebody has saved it, its values still pass their types and the section's own `Check`, and no secret has to be typed again, so a restored backup can bring it back into `missing`. A table is set with its first row. One with an `IsSet` goes by that alone, such as for a tick "all repositories" that needs no row, so it looks at the rows too. The page of a first start asks for these and lets a person skip the rest, and a program that sets the app up reads the same field.

## A file of settings

The file has every section that somebody has saved, less those of the installation that whoever takes it may not read, and the tables you name in `Tables`, with no secret, only which ones there were. The version of your app that wrote it takes it, and so does every newer one: the file goes through the steps of your tables that came since, as the store itself does in an update. Nothing of a file is saved when it is refused:

| Code | The file | What the person does |
| --- | --- | --- |
| `settings_file_newer` | is of a newer version | updates the app first |
| `settings_file_too_old` | has gone through a step that reads differently now | brings it into a version that still reads it, and takes a new one from there |
| `settings_file_breaks_rule` | has something that breaks a rule of a table. The message names the rule where the store knows it | changes it in the app that has written the file, and takes a new one |
| `settings_file_foreign` | is of another app, or no file of settings | chooses another one |

A file counts as newer when it has gone through more steps than your app has. So never take a step out and never put two together.

An import puts the sections of the file in the place of what is there and asks for no tag. It is held to the same types and rules as a save, and a field that is refused is named by its section, such as `mail.port`. A field that the file lacks stays as it is here, or has its default in a section that nobody has saved. What was wrong here before and is the same in the file passes. `Saved` runs for each section that was taken. An import is never refused at a secret, because a file has none. The answer says which sections were taken, which belong to this installation and were kept, which the file does not hold, and which secrets a person has to type. Show the ones that the file does not hold: whoever wrote it may have lacked the right to read them.

**Ask `settings.import.check` first,** with the same file, and show the person what it says before they press the button:

| Field | What it says |
| --- | --- |
| `changed`, `after` | The fields that would be new, by section, and the values that each such section would have. A map or a list is taken whole, so an entry that the file lacks is named here as well. The values of now are those of `settings.mail.get` |
| `tables` | How many rows of each table would go and come by the file. One that would have another value counts in both. What a `Saved` writes there is not counted |
| `warnings` | `save_deletes` at each field by which the app deletes something once somebody has confirmed the settings, with the number where the section has `Losses`. And what the rules warn of, at the name of their section |
| `fields` | What the import would refuse, by its path in the file, as `mail.port`: first what the types and each section's own `Check` refuse, and once that is right what a `Rule` does |
| `tag` | The file, and what it was compared with. Send it with the import, as `POST /settings/import?tag=...`. For another file, and when anything has been saved since, the import answers `stale_version`: check once more, and show what it says now |
| `secrets_missing`, `kept`, `absent`, `unknown` | As in the answer of the import |

A file that is refused as a whole, such as one of another app, is refused here in the same way. The check asks for the right to read each section beside the right to save it. At a field with `save_deletes` the import also asks for the right, the person or the recent sign-in that the deletion takes, and the check does not say whether you have them. It brings the file in and takes everything back, so `Take` of a table writes through its `tx` alone. `Saved`, `Saving` and `Landed` do not run.

## The time zone of your app

The time zone stands in every app at `general.time_zone`, so one page and one program can set it anywhere. An app that has nothing else to say there takes the section as it is:

```go
general := settingsapi.General()
&settingsapi.Section[settingsapi.GeneralSettings, settingsapi.NoSecrets]{Section: general, Title: "General"}
```

One with more fields writes a section `general` of its own with a `settingsapi.TimeZone` in the field `time_zone`, and calls its `Check` in that of the section. A name that is no time zone is refused with `malformed`. An empty one is the clock of the container.

`Location` gives the zone, for the nightly backup and for the days of a chart. Import `time/tzdata` in your app when its image has no time zones, or every name is refused.

Say in the answer of `status.get` which zone your app goes by, so that a page shows its times and not those of the browser. The member is `time_zone` in every app:

```go
type Status struct {
	TimeZone string `json:"time_zone,omitempty"` // settingsapi.ZoneName(zone)
	// what else your app says
}
```

`ZoneName` is the name of your setting or else of `TZ`. It is empty where the container has only a clock without a name, and then a page keeps the time of the browser.

## The address of another service

`settingsapi.Address` is the address of a service that your app talks to, in a section or in a row of your own. Call its `Check` in that of the section, or in the rule of your call, and let `http://` through where people run the service at home:

```go
&settings.Section[Sonarr]{
	Name:  "sonarr",
	Check: func(f settings.Findings, v Sonarr) { v.Address.Check(f, "address", httpclient.AllowPlaintext(true)) },
}
```

Put `settingsapi.AddressCodes()` into the `Codes` of the section or the call, and `settingsapi.AddressSpecs()` into your catalog once.

| Code | What is wrong |
| --- | --- |
| `address_malformed` | it is no full address, such as `192.168.1.20` alone, or it has a space, or a port with something else than digits |
| `address_scheme` | it begins with something else than `https://` or `http://` |
| `address_plaintext` | it begins with `http://`, and you have not allowed that |
| `address_user_info` | a name or a password stands in it, which belongs into a setting of its own |
| `address_host` | the host is no name and no IP address |
| `address_port` | the port is not from 1 to 65535 |
| `address_query` | it holds a `?` or a `#` |
| `address_path` | its path has a part that is `.` or `..`, a backslash or an encoded slash |

The document of your API has `format: uri` at such a field. The shared pages draw a field for an address there: when somebody types `192.168.1.20:8989` and leaves the field, the page writes `http://` in front, where they see it, and `https://` in front of an address that is not at home. A program sends the whole address.

`Check` looks at the text alone and changes nothing. Whether the service answers there is for your "Test" button. An empty address is none, so refuse it yourself where your app needs one. One of more than 2,048 bytes is refused with `range` before that. Your client reads the address with `httpclient.ParseBaseURL` and the same options, here `AllowPlaintext(true)`, or it refuses what a person has saved.

## Calls of your own

- `ViewOf` makes the answer of a section, and `Save.Input` what the store takes, with the mark by which it knows a repeat.
- **"Test the connection"** is a call of your own with the same `Save` as its request and the right of the save. `Section.Try` of the store gives it the values and secrets as they would be after the save, and saves nothing. Its error can be an `errcode.FieldErrors`, whose paths stand inside the section: answer `invalid_body` with `value.` in front of each.
- **A file from elsewhere,** such as out of a backup, comes in by an `Importer`: put one into the `Importer` of a row and call its `Import`. `May` says whether the caller has the rights for it. When a section has a `RemoveAction`, let only a person call it whose sign-in is recent enough: `Import` cannot ask for that any more. [`backupapi`](backups.md) does this for the settings of a backup.
- `settingsapi.Owner` answers the errors of the store for the `Owners` of such a call, beside `storewire.Owner`.

**A table that points into another one** says itself what its rows look like in a file. The number of a row means nothing on another machine, so give the thing itself in `Give`, and take it in the same form in `Take`:

```go
settingsapi.Table{Name: "connections", Give: app.giveConnections, Take: app.takeConnections}
```

`Give` reads with its `tx` alone, because the file can be made of a backup. A value is a `string`, an `int`, an `int64`, a `float64`, a `bool`, `nil`, a `[]byte`, or a `[]string` or `[]any` of these. The name of a column that a backup leaves out is refused. Never give what stands in it under another name: a file has no secret. Say in a field of your own that there was one, such as `"secret": true`. No step reaches these rows, so `Take` also gets those that your version before has given. A file from before you had `Give` has the table's own columns, so let `Take` refuse a row without the fields it needs.

A list whose entries have secrets of their own, such as connections, is no section. Give each entry a row, an id and calls of its own, seal its key with `settings.Seal`, and name the table in `Tables`.
