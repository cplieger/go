# kirocli

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/kirocli.svg)](https://pkg.go.dev/github.com/cplieger/go/kirocli) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=kirocli%2Fgo.mod)](https://github.com/cplieger/go/blob/main/kirocli/go.mod)

kirocli lets your Go app read kiro-cli's session store, find kiro-cli's data and runtime directories, and start kiro-cli's engine with faster Node.js flags. One session id check guards every path.

It replaces the hand-written id check, store walk and directory lookup an app writes when it sits beside kiro-cli. Its only dependency is the sibling `filesafe` module, and it is licensed under Apache-2.0.

## Why use it

kirocli is built for code that turns a session id from outside into a path in kiro-cli's store.

- `ParseSessionID` is the only way to build a `SessionID`, and every function that joins an id into a path takes one.
- It admits `sess_` and then one or more of `A-Z`, `a-z`, `0-9`, `-` and `_`, at most 255 bytes, the longest name a directory entry can have. So `sess_../..` never becomes a path.
- `ReadSessionRecord` refuses a linked session directory and a linked or non-regular `session.json`, without blocking on a FIFO. `SessionDirs`, not it, checks the bucket.
- `Env.RuntimeRoot` picks the runtime directory in the order kiro-cli tries them, `lib/kiro-cli` beside the binary included.
- Every error carries a fixed reason and at most an errno, never a path or an id.

Consider `os.ReadDir` and `encoding/json` alone if your app only lists the store and never joins an id it received into a path.

## Install

```sh
go get github.com/cplieger/go/kirocli@latest
```

## Usage

Check the id where it enters your code, then find and read its sessions:

```go
id, err := kirocli.ParseSessionID(raw)
if err != nil {
    return err
}
store := filepath.Join(kiroHome, kirocli.SessionsDirName)
dirs, err := kirocli.SessionDirs(store, id)
if err != nil {
    return err
}
for _, dir := range dirs {
    rec, err := kirocli.ReadSessionRecord(ctx, dir)
    if err != nil {
        continue
    }
    fmt.Println(rec.Title, rec.WorkspacePaths)
}
```

Find the runtime directory of the kiro-cli at an absolute `binary` path, from the process environment:

```go
root, err := kirocli.EnvFromOS().RuntimeRoot(binary)
if err != nil {
    return err
}
entries, err := os.ReadDir(root)
```

`ExampleParseSessionID` on pkg.go.dev is runnable, and `go test` keeps it true.

### Start the engine with faster flags

kiro-cli runs its engine on a Node.js it carries. The `launch` package puts your own program in between, which starts that same Node.js with flags measured on its version. Call this in `main`, after any helper names your program answers to:

```go
if launch.Requested(os.Environ()) {
    log.Fatal(launch.Exec(os.Environ(), os.Args, report))
}
```

Then add the overlay to the environment of the kiro-cli you start, where `program` is that kiro-cli's opened file and `self` your program's absolute path:

```go
hash, err := launch.NodeHash(program)
if err != nil {
    return err
}
env := cmd.Environ()
overlay, err := launch.Config{NodeHash: hash}.Overlay(env, self)
if err != nil {
    return err
}
cmd.Env = append(env, overlay...)
```

If `NodeHash` or `Overlay` fails, start kiro-cli without the overlay. If the Node.js is not the one kiro-cli carries, or nobody measured its version, it runs without the flags and `report` hears why. When `report` hears `NotStarted`, start kiro-cli again without the overlay.

## API

- `SessionID` is a checked id, built only by `ParseSessionID`. Its zero value is refused everywhere.
- `SessionIDPrefix` is `sess_`, a cheap name filter before the check.
- `SessionsDirName`, `CLIDirName`, `WorkflowsDirName`, `SessionRecordName` and `RunStateName` name the store's layout.
- `SessionDir` locates a session in one bucket. `SessionDirs` searches every bucket but `cli`, failing on a link or a non-directory or unreadable session path.
- `SessionRecord` holds a record's `ID`, `Title`, `WorkflowID` and `WorkspacePaths`.
- `DecodeSessionRecord` decodes a record and checks its `id`, leaving any other field zero when its member has another type. `ReadSessionRecord` reads one from an absolute session directory, at most `MaxSessionRecordBytes`, and a missing record matches `fs.ErrNotExist`.
- `Env` holds `HOME`, `XDG_DATA_HOME` and `KIRO_RUNTIME_DIR`, and `EnvFromOS` reads them.
- `Env.DataDir` returns `$XDG_DATA_HOME/kiro-cli` when that is absolute, else `$HOME/.local/share/kiro-cli`.
- `Env.RuntimeRoot` returns an absolute `KIRO_RUNTIME_DIR`, else `lib/kiro-cli` under the binary's prefix when that is a directory, else the data directory's `runtime`.
- The `launch` package adds an optional heap limit and compile cache to the flags. `launch.ParseFallback` reads a reason back from stderr.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/kirocli).

## Unsupported by design

kirocli builds no path from a workflow id, because a workflow id has no check here yet. It names the layout, so your code can find run state in a directory it listed. It does not check a bucket name, because a bucket name comes from listing the store, never from outside. It resolves the Linux layout only, since kiro-cli's macOS and Windows directories differ. It does not report the data directory kiro-cli unpacks into when it cannot write the runtime directory.

It does not start kiro-cli itself or tell which version is installed. The launcher does not work where kiro-cli cannot write its runtime directory, because kiro-cli then unpacks no Node.js for it.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
