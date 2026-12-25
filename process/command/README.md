# command

An app's calls as commands on its server. Nobody writes commands: every call the app has is one, with its name, its fields and its refusals from the app's own description.

```text
$ docker exec subflux subflux calls
jobs.list    jobs.read    Lists the background jobs and when the timed ones start again.
...
$ docker exec subflux subflux calls people.first        what it takes, what it answers, how it refuses
$ docker exec subflux subflux call people.first '{"name": "ann"}'
$ docker exec -i subflux subflux call people.password - < input.json      nothing secret in the command line
$ docker exec -i subflux subflux call pictures.save '{"id": 7}' < picture.png
$ docker exec subflux subflux run scan.start             starts a job, waits for its end and gives the ended job
```

The answer is the call's own, as JSON on standard output; words about the command go to standard error. After reading something that is saved with `If-Match`, such as a section of the settings, one of them says what to send along: `to save it, send along "If-Match": "\"7\""`. The exit code is 0 done, 1 refused or failed, 2 wrong use, 3 app not reached, 4 not sure: look before you repeat. So `run` is what a timer outside the app calls, such as cron or Ofelia. It needs `parts/jobs`.

```go
socket := filepath.Join(data, "run", "app.sock") // a folder of its own, made for the app's user alone

if len(os.Args) > 1 { // "calls" or "call"
	os.Exit(command.Run(ctx, command.Env{
		In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
		Socket: socket, Describe: description, // the file api's Generate wrote, embedded; or handler.Describe()
	}, os.Args[1:]))
}
...
err := command.Serve(ctx, socket, handler.For(serverGuard), log) // beside the ports, until ctx ends
```

`handler` is `api.New`'s; `For` gives the same calls behind another guard, which says that the caller is the server itself.

**An app that runs foreign code as its own user must not call `Serve`:** that code could use every call. It sets `Env.Open` instead of `Socket`: the command then locks and opens the app's files, runs the one call itself and ends, and it works only while the app is stopped.

```go
Open: func(ctx context.Context) (http.Handler, func() error, error) {
	a, err := openApp(ctx) // your own: takes the lock, opens the files
	if err != nil {
		return nil, nil, err // "the app is running", for example
	}
	ctx, stop := context.WithCancel(ctx)
	var work sync.WaitGroup
	work.Go(func() { a.runner.Run(ctx) }) // only for "run": without it no job ever begins
	return a.handler.For(serverGuard), func() error { stop(); work.Wait(); return a.close() }, nil
},
```

```sh
docker compose run --rm marotte call people.first '{"name": "ann"}'
```

Every other app may set both: then `Open` is used only when no app answers at the socket. The running app does everything with its own settings: what a command shall do otherwise it must send, its environment does not count. With the runner in `Open`, `docker run --rm app run scan.start` is one scan without a running app.

**What needs the app stopped,** such as bringing back a copy, is an `Env.Stopped`; [parts/stopped](../../parts/README.md#stopped) has the ones every app with a bolttable store needs. Its name is the command: `docker compose run --rm subflux new-key`. `calls` lists them too.

A whole program with all of it is the [example of parts/stopped](../../parts/stopped/example_test.go).
