# Upgrading

This page lists, newest first, each change of sqlitestore that asks you to edit your code, and the edits. To find the steps between your version and the new one, run `git diff sqlitestore/<your version>..sqlitestore/<new version> -- sqlitestore/docs/migrating.md` in a clone of cplieger/go, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## Conditions come as those of health

`State.Conditions` of a file is a field in place of a method, and it has a `health.Condition` for each with its level, its beginning and its facts. `State.Conditions` of the backups has the same. The codes are the ones from before, so your alert rules and your words for them stay. See [Conditions](conditions.md).

1. Put `sqlitestore.ConditionCodes()` and `backup.ConditionCodes()` into the list of your app's codes. They take the place of the functions `Conditions()` of both packages.
2. Take `State.Conditions` as it is where you made a condition of each code yourself. Where you need the code alone, it is the field `Code`.
3. Do not say that a condition is over when its code is in `State.Unasked`.
4. The name of a `File` stands in its conditions, so it has lower case letters, digits, `-` and `_` alone. With another one the store does not open. If yours is another, rename the file and its log while your app is stopped.
