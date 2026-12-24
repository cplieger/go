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
```

The answer is the call's own, as JSON on standard output; words about the command go to standard error. The exit code is 0 done, 1 refused, 2 wrong use, 3 app not reached, 4 not sure: look before you repeat.

```go
socket := filepath.Join(data, "run", "app.sock") // a folder of its own, made for the app's user alone

if len(os.Args) > 1 { // "calls" or "call"
	os.Exit(command.Run(ctx, command.Env{
		In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
		Socket: socket, Describe: handler.Describe(),
	}, os.Args[1:]))
}
...
err := command.Serve(ctx, socket, handler.For(serverGuard), log) // beside the ports, until ctx ends
```

`handler` is `api.New`'s; `For` gives the same calls behind another guard, which says that the caller is the server itself.

**An app that runs foreign code as its own user must not call `Serve`:** that code could use every call. It sets `Env.Open` instead of `Socket`: the command then locks and opens the app's files, runs the one call itself and ends, and it works only while the app is stopped.

```text
$ docker compose run --rm marotte call people.first '{"name": "ann"}'
```

**What needs the app stopped,** such as bringing back a copy, is an `Env.Stopped`; `parts/stopped` has the ones every app with a bolttable store needs. `calls` lists them too.
