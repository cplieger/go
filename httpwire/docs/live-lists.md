# Live lists

A page shows a list, and somebody else changes it. With this part of httpwire the page reads the list again at once, in a background tab too, and after a lost connection, sleep, an update or a restored backup it is right again a moment later.

Each list has a version. A read says which version it is of, and one open line tells the page at which version each list is now. When that is another version than the one shown, the page reads the list again. Nothing is numbered, kept or caught up on, so a break loses nothing.

## In the table

Name the lists of each read in `Changes`, and say in `Lists` who may open the line:

```go
table := &httpwire.Table{
	// ...
	Lists: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}},
	Endpoints: []httpwire.Endpoint{
		{Name: "tasks.list", Changes: []string{"tasks"} /* ... */},
		{Name: "inbox.list", Changes: []string{"inbox"}, Personal: true /* ... */},
	},
}
```

- `Derive` makes the rows `lists.live`, the line, and `lists.now`, the same words as one answer. `New` binds them.
- `Lists` takes the same callers as the reads. On a `Public` line everybody is anonymous, so a signed-in person would hear of `Public` lists alone.
- Every 2xx of a read with `Changes` carries `List-Version`, and so do its 404 and 410, since what is not there can come back. It is taken before the handler runs, so it is never above what the answer shows.
- **Name every list the rows depend on.** When a right to one project decides which tasks somebody sees, `tasks.list` names `projects` as well, or a list of its own for that, such as `task_rights`. Take one of its own where one read is `Personal` and the other is not: `Derive` refuses a list that is one person's in one read and everybody's in another.
- **Read the rows after the handler began.** A handler that joins a read already under way would send old rows under a new version.

## When a list changes

Call `Moved` once everybody can read the change:

```go
api.Moved("tasks")
api.Moved("inbox", accountID)
```

With a store on sqlitestore, one listener says it for all of them:

```go
stop := db.OnSaved(func(saved []sqlitestore.Change) {
	for _, c := range saved {
		if c.Kind == "inbox" { // whose keys are the persons
			api.Moved(c.Kind, c.Keys...)
			continue
		}
		api.Moved(c.Kind)
	}
})
defer stop()
```

What stands in no database, such as a queue, calls `Moved` where it changes. A kind no read names is ignored.

The listeners of a store run beside each other. If your app keeps a copy of a setting in memory and a list is built from it, call `Moved` where that copy is new, and not from the store's listener. Otherwise a page can read the old value under the new version.

A list is one person's when its reads are `Personal`. Then `Moved` takes the persons who may see the change, and nobody else hears that something happened. Without persons, everybody hears of it. The key of a row in place of a person reaches nobody, and that page stays as it was. On any other list the names say nothing.

Versions are counted in memory and start under a new random name with each process. After a restart each open page reads its lists once.

An adapter library says what moves through `Adapter.Watch`, so an app that mounts it has nothing to wire. One that has to know who has a page open sets `Adapter.PageOpen`. An app can list an adapter of its own that holds nothing else, such as `&httpwire.Adapter{Name: "toasts", PageOpen: toasts.PageOpen}`.

The reads of one table name at most 64 lists.

## Who hears of a list

Whoever could make one of the reads that name it. The guard answers that as a `ListGuard`:

- `MayRead` is asked when a line opens and every 15 seconds while it is open. It looks up what the caller may do now and records nothing. When it answers an error, the line says nothing until it can answer, and the page keeps its rows with their time.
- `PersonOf` names the person a session or a key acts for, by the name `Moved` takes.

A line ends with the credential, like every stream. A list the caller may not read is missing from what the line says.

What a handler decides by itself, such as one project of many, the table does not know. A list then tells everybody who may call the read that something in it changed, never what. Where even that says too much, make it one person's list.

## In the page

`@cplieger/httpwire/lists` holds the line, one for all tabs of the browser, and reads again:

```ts
import { liveLists } from "@cplieger/httpwire/lists";
import { listsLiveEndpoint, listsNowEndpoint } from "./api/client.gen.ts";

const live = liveLists({
  live: listsLiveEndpoint.path,
  now: listsNowEndpoint.path,
  worker: LISTS_WORKER_URL,
  onAccount: () => location.reload(),
});

const tasks = live.show({
  read: (options) => api.tasksList({ limit: 50 }, options),
  draw: (data) => render(data.items),
  clear: () => render([]),
});
```

[The package's README](../web/README.md) has the rest: a list with more than one page, reading at once after a save, and saying since when a list may be out of date.

A read that your app refuses clears the list. An answer that has no `code` is not from your app but from a proxy, for example while the app starts again, and the list stays as it is. A read that you write without the generated client hands the `code` on.

While a list keeps changing, the page waits longer from one read to the next, from a quarter of a second up to 4 seconds. The last change is always read.

Where a proxy holds a stream back, or a browser has no shared worker, the page asks `lists.now` every 3 seconds instead.

## In a script

A script can wait for a change in the same way, with an API key where `Lists` and the read take one. It hears that the list has changed, never which entry, so it asks:

```sh
#!/bin/sh
# Runs ./deploy once pull request 45 is merged.
key="Authorization: Bearer $APP_KEY"
while sleep 1; do
  curl -sN --speed-limit 1 --speed-time 40 -H "$key" "$APP_URL/api/lists/live?kind=pulls" |
    grep --line-buffered '^data:' |
    while read -r versions; do
      [ "$versions" = "$last" ] && continue
      last=$versions
      curl -s -H "$key" "$APP_URL/api/pulls/45" | grep -q '"state":"merged"' || continue
      ./deploy
      exit 3
    done
  [ $? = 3 ] && exit
done
```

- The line says every 15 seconds at which version the list is, also when nothing has changed. So the script asks only when the version is another one.
- After a lost connection the line opens again and says the version at once. The script asks then, so it misses nothing that happened in between.
- `--speed-time` ends a line that has gone silent.
- `./deploy` runs at once. The script itself ends with the line's next word, up to half a minute later.

A script that follows every entry reads the whole list each time, and remembers which entries it has seen.

## When the server stops

Call `API.Shutdown` beside the server's own `Shutdown`. It ends the open lines, which that would wait for.
