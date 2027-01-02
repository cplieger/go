# Backups over the API

The package `backupapi` gives the backups of your app its calls: see them, make one, delete one, bring one back, and go back to what an update has replaced. It also brings the settings for them: the hour of the nightly one, and how many of each kind stay. The backups are those of [sqlitestore/backup](../../sqlitestore/docs/nightly-backups.md), and the calls are rows of your [httpwire](../../httpwire) table.

## What a person does

Somebody opens "Backups" and sees one line for each night: when it was made, by which version, how much is in it, and what is not. "Make a backup now" makes one. "Bring back" says what will be gone, asks for the sign-in once more, and starts the app again with the old data. What was there before stays for 30 days, and they can go back to it in the same way. "Bring back the settings only" keeps the data of today, and the app goes on running.

No call hands out a file. A backup leaves the server only through the folder it lies in.

## Set it up

```go
section := backupapi.Section()                        // the hour, and how many stay
sections, err := settings.New("notes", sealer, httpwire.FieldsRefused, section, mail)

var calls *backupapi.Calls
backups, err := backup.New(backup.Config{
	Store: config, App: "notes", Dir: "/data/backups",
	Open:    func() *sqlitestore.Set { return app.store() },
	Changed: func() { calls.Changed() },              // tells the open pages
	KeepAll: app.nobodyCanSignIn,                     // then none is removed
	KeyGone: app.keyFileGone,                         // then none comes back, and none is removed
	// The command "store restore" ends with the settings that count then.
	Settings: map[string]*settings.Settings{"app": sections},
})
calls, err = backupapi.New(backupapi.Config{
	Backups: backups, Store: config, Open: func() *sqlitestore.Set { return app.store() },
	Section: section, SettingsFile: "app",
	Place:   "/backups",                              // people choose a folder below Place
	Read:    readAccess, Make: makeAccess,
	Settings: settingsAccess,                         // the Save of your settings
	Restore: adminAccess,
	Who:     func(ctx context.Context) string { return account.Name(ctx) },
	Restart: app.Restart,
	Zone:    app.TimeZone,                            // the setting general.time_zone, as a *time.Location
	Counts:  map[string]backupapi.Table{"notes": {File: "app", Table: "notes"}},
	Changes: "backups",
})
```

Then the start, each time in this order:

```go
_ = backups.CarryOut(ctx)                             // what a person wants back; the state says how it went
store, err := sqlitestore.Open(ctx, config)
if errors.Is(err, sqlitestore.ErrMissing) && !errors.Is(err, sqlitestore.ErrLogAlone) {
	if calls.Found(ctx) {
		return errors.New("the data is gone and backups are there: see them with store backups --from=FOLDER") // or see "At the first start"
	}
	store, err = sqlitestore.Create(ctx, config)      // a new app, or ErrLost
}
if err != nil {
	logger.Error("store.open.failed", "detail", storecmd.Explain("myapp", err), "error", err)
	return err
}
// app.store() has to return the store from here on, and set.Begin of the settings comes first
err = calls.Apply(ctx)                                // takes the saved settings over
go backups.Nights(ctx, calls.Night)
```

An app that has lost its data and begins with an empty store beside its backups looks like a new one to everybody. So two things ask before there is a new store:

- **`calls.Found` looks for backups,** also in each folder that is mounted below `Place`. It finds the ones on your share when the whole data folder is new.
- **`Create` answers `ErrLost` when the key of your app is still there,** or a backup beside the live folder. Name the file with the key in `Config.Signs`, `Dir` when it is another folder than `backups` there, and with a star the folders that are mounted below `Place`: `/backups/notes-*.db` and `/backups/*/notes-*.db`. Make a new key only after `Create`, or the first start of all takes it for one from before.

`storecmd.Explain` says which command brings the data back. `--from=FOLDER` names a folder that a person has mounted.

Make the `Config` for the server and for the command in one function. A part that only the server names, such as `settingsapi.Part()`, makes each backup one of a newer version for the command, and it brings none back. And where a section has secrets, `settings.New` refuses to go without a sealer: the command opens no secret, so give it `sealed.NewEphemeral()` and leave `KeyID` empty there, or its backups have the name of a key that nobody has. Try it once with your built program and data that you can lose, and stop the app before each command: `store backup`, change something in the app, `store restore`, look, `store back`, look again.

List `calls.Adapter()` in the `Adapters` of your table and mount its rows. Put `calls.Row()` among the rows of your settings and `calls.Apply` into the `Landed` of that set, so that a saved setting takes effect at once:

```go
settingsapi.Set{Rows: []settingsapi.Row{calls.Row(), mailRow}, Landed: calls.Apply, /* ... */}
```

`Changes` is the name of the list for [live lists](../../httpwire/docs/live-lists.md). Leave it out if your app has none.

## Who may do what

`Read` and `Make` are what you like, and an API key may make a backup, for a script that does so before an update. It makes one in five minutes. A person is not held back. While the nightly run is at work the call may refuse with `backup_running`. After a 202 the attempt waits for its turn, up to an hour. `backups.attempts.get` says how it went.

`Settings` chooses the folder. Give it the `Save` of your settings, an API key among them: the hour and how many backups stay are a section there, so an agent can set all of it up. **Fewer backups take the right of `Restore`.** A day after such a save the next run removes the older ones, so whoever may only save the settings could spoil the data and have every good backup pushed out by a bad one. The same goes for a kind that is switched off or on again: while none is made, the old ones stay, and the first run a day after it is on again removes all but the number it is told. Without the right such a save is refused with `right_missing` at each number that is too low, and changes nothing. A person also needs a full sign-in of a moment ago for it, as for deleting a backup. Your guard's `Person` answers that for the action `keep_fewer_backups`.

Another folder can have backups of this app from before, more than the numbers of now allow. The next run there keeps the newest ones and removes the rest, as in every folder.

When this version of your app cannot read a saved number any more, such as after an update, no backup of that kind is removed until a person has set the number again. The same holds for all of them while `calls.Apply` has not gone well since the start. They need room meanwhile, and a backup for which there is none is not made. The list of the sections shows `backups` as `invalid`, and the log has the line `backup.settings_unreadable`.

**After a save with fewer, all backups stay for a day.** Whoever has typed 3 in place of 30 sets it right and has lost none. Whoever needs the room at once deletes single backups by hand, so say that where your page warns of a full disk.

No backup is removed either before somebody has [confirmed the settings](settings.md#settings-that-nobody-has-looked-at). Somebody keeps 30 backups, the store is damaged, and they bring the newest backup back. The number belongs to the installation, so it is only offered then, and the start value 7 would remove the other 23 at the next run. After the yes they stay for one more day.

And none goes by the numbers while nobody can sign in, if your app says so with `KeepAll` of its `backup.Config`. Say true while the accounts are lost or cannot be read, and while your app runs without its key, since a second factor does not work then. A script with an API key can still make backups on such a day, and would push the older ones out. `KeepAll` says only what is so now: the store writes it down and keeps every backup for 24 hours after it says false again, over a restart of your app too. Only `Nights` and `Next` write it down. So let the nights go on meanwhile, and begin them also when the accounts did not open at the start, or call `Next` once there. Say true then too.

Give `Settings` to everybody who has `Restore`, or somebody who brings a backup back cannot choose the folder it lies in.

**Whoever may look at your app may also see when backups are made and how many stay.** If your settings ask for a right of their own to be read, name the right to look for this section. Put this `row` among the `Rows` of your set in place of `calls.Row()`, which makes a new one each time. The set then needs `May`:

```go
row := calls.Row().(*settingsapi.Section[backupapi.Settings, settingsapi.NoSecrets])
row.ReadRight = "view"
set := settingsapi.Set{Rows: []settingsapi.Row{row, mailRow}, May: app.may, Landed: calls.Apply, /* ... */}
```

`Restore` brings a backup back and deletes one. It replaces everything people have made, so `New` refuses an access that names no right of its own, or that does not ask for a full sign-in of a moment ago (`RecentFullSignIn`). That sign-in is asked of a person alone. An API key that somebody has given the right does the same as they could, without it:

```go
Restore: httpwire.Access{
	Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "backups",
	RecentAuth: httpwire.RecentFullSignIn,
},
```

**Name a right that nothing else asks for.** A key that somebody has made for a script that makes backups could bring one back otherwise. `New` refuses a right that `Read`, `Make` or `Settings` has too. If no key is to do any of this, make it a `Session` with `PersonOnly`. A key that saves fewer backups is then refused with `person_required` and the reason `keep_fewer_backups`.

**Write down who did it.** `Before` in the `Config` runs before somebody brings a backup, its settings or an earlier state back, takes that back, deletes a backup or chooses another folder. An error in it stops the call, and nothing is done.

```go
Before: func(ctx context.Context, a backupapi.Act) error {
	return securityLog.Add(ctx, string(a.Does), fmt.Sprintf("%+q", a)) // "restore", and what it is about
},
```

**A restore and a way back replace the log too when it lies in the store.** Keep it outside, carry it over, or write the line again at the start after it, from `change` in the state.

Write it as something that was asked for: a damaged backup, for example, is refused only afterwards, and the state says how a restore went. It runs during the setup too, where nobody is signed in. Old backups that go by the numbers in the settings are no act of a person, and it hears nothing of them.

## The calls

| Call | Address | What it does |
| --- | --- | --- |
| `backups.runs` | `GET /backups/runs` | Every backup, the newest first |
| `backups.state` | `GET /backups/state` | The last good one, what runs now, what is wrong, how the last way back went |
| `backups.make` | `POST /backups/make` | Begins a backup and answers the name of the attempt |
| `backups.attempts.get` | `GET /backups/attempts/{attempt}` | Whether that backup is made, or those settings are back, or why not |
| `backups.runs.delete` | `DELETE /backups/runs/{run}` | Deletes a backup with all its files |
| `backups.restore` | `POST /backups/restore` | Brings a backup back, or some of its files |
| `backups.settings` | `POST /backups/settings` | Begins to bring the settings of a backup back, and answers the name of the attempt |
| `backups.replaced` | `GET /backups/replaced` | What an update, a restore or a reset has replaced |
| `backups.back` | `POST /backups/back` | Goes back to such a state |
| `backups.withdraw` | `POST /backups/withdraw` | Takes back the wish of the time `asked`, if it still waits because the app has not started again |
| `backups.folders` | `GET /backups/folders` | The folders to choose from, and the chosen one |
| `backups.move` | `POST /backups/move` | Sends the backups to another folder from now on |

A backup is one line, also when your app has several files. `counts` says how many notes are in it, and `counts` of the state how many there are now, so your page can say "1,204 notes now, 1,180 then". Of a file of today that cannot be read the state has no number. `without` names what no backup holds, and `missing` a file of your app that this one does not have.

The hour of the nightly backup is one in your app's own time zone, which `Zone` gives. Without it the hour follows the clock of the container, which is UTC in most images. Take a new zone over before you call `calls.Apply`, which tells the open pages, and call it too where the zone is saved by another set or by a call of your own. A change of the zone or the hour holds within an hour, and on the days when the clocks change one backup is made as on every other day. The state names the zone in `time_zone`, such as `Europe/Paris`, so show it beside the hour. Embed `time/tzdata` in your app when its image has no time zones.

`last_good` is since when every file of your app has a good backup. It is left out while one has none.

## Bringing one back

1. The page shows what will be gone, and sends `backups.restore` with the run and a `wish`, a random name of 16 to 64 characters that it makes up for this one try. It notes what `change` in the state was before.
2. Where the list has something in `asks`, or the call answers `backup_not_agreed`, the page asks the person and sends what they agreed to in `agreed`. For a restore of some files it asks `today_unreadable` about those alone.
3. The call writes the wish down, calls your `Restart` and answers 202 with the time of the wish. `Restart` begins to end the app and returns at once. An app that ends its process needs somebody to start it again, such as `restart: unless-stopped` in its compose file.
4. At its start the app carries the wish out before it opens the store.
5. The page asks `backups.state` until `change` has the time of step 3 and an `ended`. Without `refused` it was done. With it nothing has changed, and the word says why. A later time means that somebody else has asked for another one since.

**A page often never hears the answer of step 3,** because the app starts again right after it. It then asks for the state:

- `change` has its `wish`: the app has heard it, and `ended` and `refused` say how it went.
- `change` is what it was before: the app has not heard it. The page may send the same request again. The same wish sent twice runs once, and is answered with the time of the first.
- `change` is another one: somebody else has asked for something since. The page shows that and asks the person anew, because its own restore would replace the data of theirs.

After a refusal the next try needs a new name.

`today_unreadable:<file>` in `asks` is a question: today's file cannot be read, so what only it has would be lost. Ask the person, and send it back in `agreed`. It counts for a restore alone, and only for the files that this one takes. Without it the call is refused with `backup_not_agreed` and the reason `today_unreadable`, before your app ends: read the list again, and `asks` names the file. When a file turns out to be damaged only at the next start, the state says `today_unreadable` in `refused` and names the `file`. Ask then, and send the call again with a new `wish`.

While a backup is made or a wish waits, a second one, a backup and a deletion are refused with `backup_running`. A wish waits for an hour at most. `backups.withdraw` takes it back before that, for an app that did not start again. It names the wish by its time, `asked`, as the page got it, with all its digits. If that one does not wait any more, it is refused with `backup_unknown`, so an old page never takes back what somebody else has asked for since.

`RestartNote` is your own sentence for the page before the button, such as how many jobs a restart ends.

**Say when your app has its key in memory alone.** Somebody deletes the folder with the key file while the app runs, and brings a backup back to repair it. The app starts again for that, finds no key, and no stored password opens any more. So give `KeyGone` in the `backup.Config`, by what your condition `key_file_gone` rests on. While it says true, a restore and a way back are refused with `backup_key_file_gone`, in the first setup too, and no run removes a backup. The settings of a backup alone still come back, since nothing starts again for them.

## Bringing the settings back alone

Somebody has changed many settings and wants those of last night back, but not lose what the app has collected since. Or they begin with a new server and want only the settings of the old one.

1. The page sends `backups.settings` with the run, and with `other_store` in `agreed` where the list has that in `asks`. A `today_unreadable` there is about a restore alone, since this call replaces no file. The call answers 202 with the name of the attempt.
2. The app copies the backup to its own disk, reads the settings out of it and saves them as [a file of settings](settings.md#a-file-of-settings), all of it or nothing. The data of today stays, and nothing starts again. With some gigabytes that takes minutes.
3. The page asks `backups.attempts.get` until it has an `ended`. This needs the right of `Make`, so give it to everybody who has that of `Restore`.

| The attempt has | What it means |
| --- | --- |
| `settings` and no `failed` | It is done. `settings` says what `settings.import` says: what changed, what belongs to this installation and is only offered, and in `secrets_missing` what a person has to type, since no backup has a secret |
| `failed` with `refused` | Nothing has changed. `fields` names what this version does not take, such as `mail.port`, and what deletes something without the right for it. It is left out when the reason is none of a field, and the log has it |
| `failed` with `damaged` | Nothing has changed. The backup cannot be read, or somebody has changed it, so choose another one |
| `failed` with `unknown` | The disk has failed in the moment of the save, so nobody knows whether they are saved. Read the settings once the app has opened its store again |
| `failed` with another word, and no `settings` | Nothing has changed. The log says why |
| `failed` and `settings` | They are saved, but your `Landed` has failed, so the app may not go by all of them yet. It does after its next start, or when somebody saves a setting |

It asks for the access of `Restore` and for the rights that bringing in a file of settings asks for. Your `Saving`, the rules of the sections and `Landed` run as for such a file, after the answer of the call: their `ctx` still says who made it.

There is no such call during the setup. The settings bring no account, so the person makes theirs first and is signed in then.

`calls.Row()` among the rows of your settings is all it needs. A second attempt, a backup and a restore beside it are refused with `backup_running`, and `running` in the state says since when. The save has five minutes, so a rule of yours that asks another service ends by its `ctx`. After a restart of the app the attempt is gone, and the history of the settings says what was changed.

## At the first start

Somebody who moves to another server, or has lost their data, begins with "from a backup". There is nobody with a right yet, so these calls ask for something else: whatever your setup asks for, such as a code that a command on the server prints.

Give that as `Setup` in the `Config`. Then the adapter has five more calls, `backups.setup.runs`, `.state`, `.folders`, `.move` and `.restore`, under `/backups/setup/`. They do what those without `setup` do, and their state has no `restart_note`:

```go
Setup: httpwire.Access{Class: httpwire.Key, Schemes: []string{"setup"}},
```

The scheme stands among the `Schemes` of your table, with the header that carries the code. Two things are up to you, because `backupapi` cannot check them:

- **Only the setup has this scheme.** `New` refuses one that `Read`, `Make`, `Settings` or `Restore` has too, and does not know the other rows of your app. Somebody's own key or sign-in must not open these calls.
- **Your guard refuses this scheme as soon as the app has an owner.**

1. The app makes its new, empty store and shows its setup. Where the start above ends because there was a store, or on `ErrSilent` because a folder with backups does not answer, it calls `CreateAnew` in place of `Create`. As long as there is no owner, ask `calls.Found` and `store.Lost()` at every start, and let the setup say first that backups are there, or that a folder does not answer. The store remembers that it was begun anew after a loss, also over a restart, and makes no backup until the person has chosen. An attempt by hand ends with `store_lost` in `failed`. Else one of the empty store would stand above those they choose from.
2. The page asks for the code, then "fresh" or "from a backup". For "fresh" call `store.StartFresh(ctx)`, and the nights begin. A restore needs no such call.
3. For a backup it shows the folders, moves to the chosen one, lists what is there and sends the restore. The backups are of another store, so `other_store` stands in their `asks`.
4. The app starts again with the data of the backup. If your setup keeps its code in the store, the old one is gone and the command prints a new one. Say so before the person presses the button.
5. The page asks `backups.setup.state` with the code it has until `change` has its `wish` and an `ended`. With `refused`, nothing has changed, and the word says why. If the code itself is refused, the data is another by now: ask for the new code, and read the state with that.
6. If that `change` has ended without `refused`, say that the data is back, and ask only who the owner is.

An app that asks for no code at home as long as it is empty asks for one as soon as there is a backup of another store. Otherwise the first visitor sets it up and then reads the backups of everybody. `calls.Found` answers that, for the `Copy` of accesswire's `Locality`. It looks into the folder for the backups, into the app's own one, and into each one that is mounted below `Place`, also when nobody has chosen it yet. It says yes too for a file or a folder that it cannot read, for an earlier state that a restore or a reset has left, and when a folder does not answer within five seconds, and leaves out the backups of the app's own new store, whose first one is made at once.

## The folder

A person chooses the folder from a list and never types a path, so nobody finds out which folders your server has, or writes files elsewhere. The list has the folders directly below `Place`, but for hidden ones, and the place itself, as `.`. An empty name is the app's own folder, `Dir`, which is `backups` beside the live folder of the store when you leave it out. When the list has no folder of a person's own, let the page say in one line how to mount one: `-v /mnt/nas/backups:/backups/nas`. `same_disk` says that a folder lies on the disk of the data, where one broken disk takes both, `others_can_change` and `others_can_read` beside the list say that somebody else than the app can do that with one of the backups, or that this cannot be told. Show them as one line: they stop nothing, because who may use the folder is the choice of whoever runs the server.

The folder is not among the settings, because the store remembers it itself, beside `Dir`. So your app still knows its share after it has lost its data. A folder that the app cannot write into is refused with `backup_folder_closed`, and the backups go on where they were.

When the share is gone or does not answer, the app starts all the same. `backups.folders` says `gone`, the list and each backup are refused with `backup_folder_gone`, and the state has that word after the next try. The store knows its share by a small file in it, so an empty folder in its place is not taken for it. After you have replaced a share by a new one, choose the folder once more.

**Two servers can use one folder.** Each counts and removes only its own backups, and the list shows both. One of the other server, or of a store that is gone, has `other_store` in `asks`: say so beside it, before somebody deletes it or brings it back. A backup that your app may not read has `backup_no_access` and no `other_store`, since nobody can tell whose it is. It can be one of the other server, when the two apps run as different users. So say that before somebody gives it to another user or deletes it.

## The codes

| Code | Status | When |
| --- | --- | --- |
| `backup_running` | 409 | one is being made, or one is about to come back |
| `backup_recent` | 429 | an API key made one less than five minutes ago |
| `backup_unknown` | 404 | there is no such backup, attempt or earlier state, or the wish does not wait any more |
| `backup_folder_gone` | 409 | the folder is not there, or does not answer |
| `backup_folder_closed` | 409 | the app cannot write into the folder |
| `backup_newer`, `backup_older`, `backup_damaged`, `backup_other_app` | 409 | this version cannot take it, as the list says already |
| `backup_no_access` | 409 | the app may not read this backup, for example one that somebody has copied with `sudo`, and the list says so already |
| `backup_key_file_gone` | 409 | the key file went away while the app runs, and the restart would lose the key |
| `backup_not_agreed` | 409 | a person has to agree first, to what `reason` names |

Each of them says that nothing was done.
