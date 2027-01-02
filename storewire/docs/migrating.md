# Upgrading

This page lists, newest first, each change of storewire that asks you to edit your code, and the edits. To find the steps between your version and the new one, run `git diff storewire/<your version>..storewire/<new version> -- storewire/docs/migrating.md` in a clone of cplieger/go, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## A code that only stands at a field says so

Your document listed a code such as `mail_no_password` as an answer with a status of its own, although it only ever stands at a field of a 400, and it said nothing about the meaning of `save_deletes`. Both have a place of their own now ([the steps of httpwire](../../httpwire/docs/migrating.md)).

1. In the catalog of your table, write each code that your `Rule`, your section's `Check` or your `Saved` refuses a field with as `httpwire.Spec{Finding: true, Remediation: "..."}`, without `Status` and `NoEffect`. Keep the `Status` of a code that one of your calls answers by itself as well.
2. Add such a line for each code in the `Warns` of a section. Your program refuses to start without it. The document lists these codes for `settings.import.check` too. `settingsapi` brings the one for `save_deletes`, so take out a line of your own for it.
3. The codes of `reachapi.Specs` are findings now. If a call of your own answers with one of them alone, answer an `invalid_body` that names the field in place of it.

## An API key with the right to save a section can read it

Somebody gives an API key the right for your settings and nothing else. Where `Read` and `Save` of your set ask for two rights, such a key could read no section, got no tag and could save nothing. Each `.get` of a section now opens with the right of its save as well. So a `ReadRight` no longer keeps the values of a section from whoever may save it. The check of a save warns such a key that something would be deleted, and says how much only to whoever has the right to read. A section that only a person may save stays as it was.

1. Let your guard ask for any one of `a.Scopes()` where it asked for `a.Scope` ([the steps of httpwire](../../httpwire/docs/migrating.md)). Do this first: your document will say that such a key may read, and a guard that asks for `a.Scope` refuses it.
2. On the reads of your own tables, name the rights that change them in `Access.Or`.
3. Raise the second number of your table's `Version`, then generate your document again.

## The store keeps the backups on a day without a sign-in or without the key file

The page on backups told you to write down for `KeepAll` that nobody can sign in, and to go on saying true for 24 hours. The store does both now ([Who may do what](backups.md#who-may-do-what)).

1. Let `KeepAll` say only whether nobody can sign in now. The store asks it while `Nights` runs, so do not stop the nights for it, and begin them also when the accounts did not open at the start, or call `Backups.Next` once there.
2. Take out the 24 hours and the note that you keep for it. If you leave them in, the backups stay one day longer.
3. If your app has a key file, give `KeyGone` in the `backup.Config`, by what your condition `key_file_gone` rests on. `KeepAll` does not speak for a key file that goes while your app runs, since people can still sign in then. Without `KeyGone` a restore at that time starts your app again, and the key is lost for good ([Bringing one back](backups.md#bringing-one-back)). Take out a check of your own for it in `Before`.

## An API key can have the right for the backups and for the way in

`backupapi.New` and `reachapi.New` take an access for API keys too, with a right of its own. Nothing changes for an app that leaves its access as it is. To let somebody give a key such a right:

1. Make `Restore` of the `backupapi.Config` a `Scoped` access whose `Schemes` name your keys, without `PersonOnly` and with `RecentFullSignIn` as before ([Who may do what](backups.md#who-may-do-what)). The same goes for `Save` of the `reachapi.Config`. Name a right that no other call of your app asks for and no key has yet: whoever has a key with it can do all of this at once. Let your guard, and the `May` of your set, give this right to the people who could do it until now.
2. If your app has held `Settings` of the `backupapi.Config`, or `SaveAccess` and `ReadRight` of `calls.Row()`, to the access of `Restore`, take that out. An API key with the right for your settings then chooses the folder and the hour and keeps more backups, and keeping fewer takes the right of `Restore`.
3. Give each section with a `RemoveAction` a `RemoveRight` and `RemoveByKey` where a key may delete as well. `settings.confirm` refuses every key as long as one section has none.

## A check says what a file of settings would change

`settings.import.check` takes the file that `settings.import` takes and says what it would change ([What a file would change](settings.md#a-file-of-settings)). It says what is stored, so it asks whether whoever may save the settings may read them.

1. Name `settings.import.check` in the `Mount` of your adapter, or in its `Skip`. With `accesswire/signin` name `signin.import.check` in one of them as well: `Skip` is right there, since a file changes nothing of the sign-in.
2. Where `Read` and `Save` of your set ask for two rights, give the set `May`. `Adapter` refuses one without it.
3. See that `Take` of each table writes through its `tx` alone. A check runs it too and takes everything back.

## The way back to an earlier state is asked about

`settingsapi.Part` takes the yes of then back when somebody goes back to an earlier state, such as by `store back`. What was new in that state is old by now, so the next run would have deleted it.

1. If a part of yours calls `settingsapi.AskAgain` in its `WentBack`, take the call out.
2. If `settings.reach` stands in your app's own set, move it into the set of the sign-in ([The way into an app](reach.md#set-it-up)). Its calls are `signin.reach.get`, `signin.reach.save` and `signin.reach.save.check` then. What was saved in the old place stays behind.
3. If your data lies in another file than the settings, name the table by whose row you know a restore of that file alone in `Part.NotBack` too, so that the way back asks as well ([Settings that nobody has looked at](settings.md#settings-that-nobody-has-looked-at)).

## A section is sent back as it is answered

`settingsapi.Adapter` refuses a section with a field that is a pointer, at the start of your app, unless the section has `OwnCalls`. Such a field is answered as `null` while it is nil, and a save that sends this `null` back was refused.

1. Make each such field a `httpwire.Null`: `Limit httpwire.Null[Days]` in place of `Limit *Days`. What is stored stays as it is, and so does the type in the answer. A pointer in a list or a map can stay.
2. In Go it has `Valid` and `V`, and `V` is 0 where the value is `null`. So look at `Valid` first, above all in `Removes` and in the job that deletes: from "for ever" to 30 days is a shorter time, though 30 is more than 0.
3. A save has to send the field now, as `null` where nobody has chosen. Until now it was left out. Generate your client again, and change the pages and scripts that leave it out. Where a script of your users does, make the field a `*httpwire.Null[Days]`: one that is left out goes on to be `null`. In Go it is a nil then, so ask `d != nil && d.Valid`.

Do not use `httpwire.Null` in a section with an older release. It takes `sqlitestore` v1.0.0-dev.44 and `httpwire` v1.0.0-dev.140, which this one brings. Before them a stored `null` reads as your start value, so "for ever" becomes a number of days.

## A stored setting that is not valid gives no value

This release goes with `sqlitestore` v1.0.0-dev.42 and `httpwire` v1.0.0-dev.138. An older `httpwire` does not find a wrong value in a map, and refuses a default that is a nil pointer. Do [its steps](https://github.com/cplieger/go/blob/dev/sqlitestore/docs/migrating.md) in the same change: `Section.Get` answers the value or `settings.ErrInvalid`, and `Section.Stored` what `Get` answered before.

1. Give `httpwire.FieldsRefused` to each `settings.New`, as its third argument. `settingsapi.Adapter` refuses a set without it at the start of your app.
2. Where a job acts by a setting, call `Get` with the fields it rests on, as the example in [Settings that nobody has looked at](settings.md#settings-that-nobody-has-looked-at) does.
3. Hand `Shorter` of a section with `OwnCalls` what `Stored` has given you.

## A lost store is told by the store itself

`sqlitestore.Create` answers `ErrLost` when there is no store and the key of your app, or a backup beside the live folder, says that there was one. Keep the question for `calls.Found` before it, which also finds the backups on a mounted share ([Backups over the API](backups.md)).

1. End your start with `ErrLost`, as the page shows it.
2. Make a new key only after `Create`, when the file with it is in `Config.Signs`.
3. If your app has a setup that offers "from a backup", call `sqlitestore.CreateAnew` in place of `Create` where `calls.Found` says yes and on `ErrLost`, and show the setup.

When a save finds that its file has gone while your app runs, `sqlitestore` returns `ErrGone` and keeps nothing, and the call answers `store_unavailable`. You have to do nothing for it here. The condition `store_gone` needs its words in your page ([sqlitestore's steps](https://github.com/cplieger/go/blob/dev/sqlitestore/docs/migrating.md)).

## What is there stays for a day after a save that shortens it

A person who types 3 days in place of 30 loses what is older within the hour. `settingsapi.SparedBefore` gives the job that deletes the moment before which everything stays for now ([Who may do what](settings.md#who-may-do-what)).

1. In each job that deletes by a section with `Removes`, delete only what is newer than `SparedBefore`, as the page shows it. A section with `OwnCalls` calls `Shorter` of its row in its own save.
2. If you want the check to say how much goes, give the section `Losses`.
3. If you have built such a wait yourself, you can take it out.

## The app asks once whether its settings are right

An app that has data from before its settings, or has been restored, deletes, trusts and shares nothing before somebody has confirmed the settings ([Settings that nobody has looked at](settings.md#settings-that-nobody-has-looked-at)). Without the first step the list of the sections answers an error.

1. Add `settingsapi.Part()` to the parts of the file that your settings are in.
2. Call `Begin` of your `settingsapi.Set` at each start, after the store is open and before `calls.Apply` and every job.
3. Ask `settingsapi.Confirmed` with the effect before a job deletes by age or number, before your app trusts or shares something, and before it starts work that changes something outside.
4. Name in `Effects` of each section what your app does by it, and by which fields. A section with `Removes` is refused without it.
5. Register `settingsapi.Effect` with `wiregen.StringEnum`.
6. Add `settingsapi.ConditionCodes()` to your list of codes, and `settingsapi.Conditions` to the conditions of your status.
7. In your page, show a line while `confirmed` of `settings.sections` is false, read the values after that list, and call `settings.confirm` with its `tag`.

## The document lists what can wait for you

The answer of `needs.list` has your own type for its codes, so the API document names each of them. On the wire nothing changes.

1. If your list has only conditions in it, take the type that your `status.get` has for its codes. Otherwise write a second type, `NeedCode`, as [What waits for you](needs.md#set-it-up) shows it. Its `Values` are the codes of your conditions and those of your own. The type of `status.get` stays as it is.
2. Register it with `wiregen.StringEnum` where you call wiregen.
3. Write `needsapi.New[NeedCode]` in place of `needsapi.New`, and `*needsapi.Needs[NeedCode]` where you keep it.
4. If you serve `needs.list` yourself, embed `needsapi.Need[NeedCode]`. `needsapi.List` and `needsapi.Row` take the type too.
5. A `needsapi.Marked` or `needsapi.Which` has a plain `needsapi.Code`, as before. Where you fill one from a row, write `needsapi.Code(row.Code)`.
6. In a client that wiregen writes, the types of the package's own list are `List_NeedCode` and `Row_NeedCode` now. `TSNames` gives them other names.

## A check says what a save deletes

Where a section has `Removes`, the check of its save warns with `save_deletes` at each field that would delete something.

1. Give that code its words in your page.
2. If a `Rule` of yours warns of the same deletion, take that out, or the page says it twice.
3. If a set with `Removes` has no `May`, and reading takes another right than saving, give it one.

## What waits for you remembers when it first saw a condition

`needsapi.Config.Conditions` returns three values. The second one has the codes of which nobody can tell now, such as those of a disk that does not answer.

1. Return `nil` as the second value of your function, or the codes that could not be asked. For a file of `sqlitestore` they are `State.Unasked`.
2. If you serve `needs.list` yourself, take the conditions from `needs.Conditions(ctx)` in place of your own function, so that a mute fits them after a restart. Let `status.get` take them from there too.
3. If you kept the beginning of a condition over a restart for the mutes, you can take that out.

## A settings file of an older version comes in

`settings.import` takes a file that an older version of your app has written. Three cases that were `settings_file_foreign` have a code of their own now: `settings_file_newer`, `settings_file_too_old` and `settings_file_breaks_rule`.

1. If your page or your program looks for `settings_file_foreign`, give the three new codes words of their own. [A file of settings](settings.md#a-file-of-settings) says what a person does in each case.
2. If a table has `Give`, let its `Take` read what your version before has given.

## A save that deletes names its fields

`Section.Removes` answers the names of the fields that delete something, in place of a yes or no. A refusal stands at these fields. A file of settings is asked by the same rule now, so a section with a `RemoveAction` need not be `Local` any more.

1. If you have a `Removes`, answer the fields as they are named in JSON: `[]string{"days"}`.
2. If a key with the right may delete as well, and a person only after a recent sign-in, set `RemoveByKey`.

## The settings are at one address in every app

`Set.Name` is `settings`, also when you leave it out, or `signin` for the set of the sign-in. `Adapter` refuses any other.

1. Leave the name of your app's own set out, or write `settings`. Its calls are at `/settings/`.
2. If the settings of the sign-in are a set of their own, name it `signin`. Its calls are at `/signin/`.
3. Where an address has changed, change your page and your programs.

## The time zone comes with the library

`settingsapi.General` is a section `general` with the field `time_zone`, and `settingsapi.TimeZone` the type for a section of your own. If you have written one by hand, you can use this one. The names stay as they are, and a wrong name is refused with `malformed`.

## An entry can wait for one person alone

`needsapi.Entry` has the new field `Person`. An app with one person has nothing to do.

1. If an entry is for one person alone, name them there. Nobody else can mute it then. Where several people are asked for the same, give each an entry with an `ID` of its own.
2. Give `Judge` only the entries that the caller may see, those with another `Person` left out, and count only these.
3. When an entry of one person begins or ends, call `Changed` with that person, so nobody else's page hears of it.
4. `needsapi.Rename`, which was in v1.0.0-dev.19 alone, is gone. A mute belongs to the `ID`, so give an entry one that does not change.

## A table says what its rows look like in a settings file

`settingsapi.Table` has the new field `Give`. Without it a table goes out as before, so there is nothing to do for it. With it, a file from before still has the table's own columns: let `Take` take both, or refuse a row without the fields it needs. `Importer.Import` gives its function a map of the tables in place of their names, as `Settings.Export` of sqlitestore takes them.

1. If you call `Importer.Import` yourself, change the function you give it: its last argument is `tables map[string]settings.GiveRows`, and you pass it on as it is.

## The nightly backup is made in the app's time zone

`backupapi.Calls` has `Night` in place of `Hour`. It gives the hour and its time zone, as `Backups.Nights` of sqlitestore takes them.

1. Start the nights with `go backups.Nights(ctx, calls.Night)`.
2. Set `Zone` in the `backupapi.Config` to a function that gives your setting `general.time_zone` as a `*time.Location`. Without it the hour stays one of the container's clock.
3. Show `time_zone` of the state beside the hour.

## Who may choose the folder for the backups

`backupapi.Config` has the new field `Settings`, and `backupapi.New` refuses a `Config` without it. An API key with the right for your settings can set the backups up now, but for keeping fewer of them ([Who may do what](backups.md#who-may-do-what)).

1. Set `Settings` to the access that is the `Save` of your `settingsapi.Set`.
2. Let the `Person` of your guard ask for a full sign-in of a moment ago for the action `keep_fewer_backups`.
3. Give the right for the settings to everybody who has the one of `Restore`. The calls for the folder ask for it now, and so does saving the section `backups`.
