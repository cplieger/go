# systembin

Runs a program of the image, such as `tar` or `git`, from `/usr/bin` or `/bin` and from nowhere else. For an app whose `PATH` begins with a folder that somebody else can write to, such as tools on a volume: a file called `tar` there would otherwise be run in its place.

```go
cmd, err := systembin.Command(ctx, "gunzip", "-c", archive)
if err != nil {
	return err // ErrNotFound: the image has no such program
}
cmd.Env = []string{"PATH=" + systembin.SearchPath()} // for what the program itself starts by name
```

It does not protect against who can write to `/usr/bin`, or against the program's own faults.
