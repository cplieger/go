# filesafe

Saves and reads files so that a crash, a full disk, a second process or a link planted by somebody else does no harm. For Linux, with nothing but Go's own library.

```go
dir, err := filesafe.Private("/config/app") // made with 0700 when it is missing
if err != nil {
	return err
}
defer dir.Close()

lock, err := dir.Lock(ctx, "state.json.lock") // one process at a time
if err != nil {
	return err
}
defer lock.Close()

old, err := dir.Read("state.json", 1<<20) // at most 1 MiB
if err != nil && !errors.Is(err, fs.ErrNotExist) {
	return err
}
return dir.Write("state.json", change(old), 0o600)
```

For a single file there are `WriteFile`, `ReadFile` and `OpenFile`, which take a path.

## What it promises

- **Whole old or whole new.** A write goes to a temporary file, is synced to the disk and then takes the name of the old file. When it returns nil, a power cut cannot undo it; on a disk that cannot sync a folder, as some over a network, that holds for the content only. `Create` does the same for content that comes piece by piece.
- **`ErrNotSynced`** means that the new content is in place, but its folder could not be synced: a power cut may bring the old content back. Write again.
- **Nothing outside the folder.** A `Dir` stays the folder that was opened, whatever somebody does to its name. A name that leads out is `ErrOutside`. A link in the place of the file is `ErrLink`; it is never followed or replaced.
- **No waiting on a trap.** A named pipe, a socket or a device where a file should be is `ErrNotFile` at once.
- **Rights as asked,** whatever the umask is. On a disk that keeps no rights (SMB, some ZFS setups) a private file is refused only if every user could write to it.
- **Locks end with the process,** also when it is killed.
- **Clear errors.** Each is an `*fs.PathError` with the full path. Test it with `errors.Is`.

A killed process leaves at most one temporary file per write it was in. Call `Sweep(time.Hour)` at the start to remove old ones. `CanWrite` tells at the start whether the folder can be written to at all.

## Who else can reach a file

`CheckPrivate` refuses a file or folder that belongs to another user or that every user can write to. `OpenToAll` tells whether every user can read it, for one warning in the log.

Only the owner and the plain rights count. The group and access lists are the choice of whoever runs the machine: a key file with 0660 passes.

## What it does not do

- `Write` makes no folders. `Private` makes those above it too, but does not judge the ones that are there.
- It needs the right to list the folder it works in, and `Private` that of the folder above: a sync takes it. Only `ReadFile` and `OpenFile` do without.
- It does not keep two writers apart unless both take the lock; the last one wins.
- It cannot promise a lock between two machines. NFS and SMB may keep it on one.
- It does not notice when somebody removes a lock file. Never do that.
- It follows no absolute link inside a folder, even one that leads back in (`ErrOutside`).
- It gives every written file a new identity: hard links to it and a mount of the single file keep the old content or make the write fail. Mount the folder instead.
