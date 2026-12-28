# What unpack refuses

This page is for a developer deciding whether unpack's checks answer the archive in front of them. It lists what `Extract` refuses, when an archive counts as whole, what the errors say, and what unpack leaves to you.

## Names

`Extract` writes through an `os.Root`, so no write leaves the destination. On top of that, it refuses an entry:

- whose name is empty, absolute, over 4096 bytes, or climbs out of the destination with `..`
- whose parent directory is a symlink, even one that points inside the destination
- whose name is already taken, by an entry the archive wrote or a file that was there before, unless both are directories

A missing parent directory is created, and counts against `MaxEntries`.

`Pick` writes nothing and hands you the names as the archive spells them. Do not build a path from one.

## Links

- A symlink's target must be a relative path that climbs no higher than the link's own directory. A target with `..` after a name, such as `a/../b`, is refused. Dots and empty parts, as in `./lib/x` and `lib//x`, are fine.
- A zip symlink's target is at most 4096 bytes.
- A hard link must point at a regular file the same call extracted, by its own name or by another hard link to it. It never points at a file that was there before, a symlink or a directory.
- Before the first entry, `Extract` checks every symlink already in the destination by the same rule, and refuses the call if one could leave it. So at every step each symlink in the tree, and so each chain of them, stays inside the destination. A symlink that resolves to nothing, or to itself, is kept, since it cannot leave the destination. Extract into an empty directory, or a symlink that was already there can fail the call.

## Modes and entry types

- A file keeps its permission bits clamped to `0o755`, with owner read and write added. Owner execute is added when the archive sets any execute bit.
- A directory is `0o755`, whatever the process umask.
- A setuid, setgid or sticky bit is dropped.
- On a file system that refuses to change a mode, a file or directory keeps the mode it got there.
- A file keeps its archived modification time. Owners are not kept, so every file belongs to your process.
- A device, FIFO or other special entry is refused, and a zip directory with content. A tar global header, such as the one `git archive` writes, is skipped.

## The end of an archive

An input that was cut off is refused, wherever it was cut:

- **tar:** it must end with its two closing blocks of zeros. `archive/tar` alone takes a tar that was cut right behind one of its files for a whole one. What follows these blocks is not looked at.
- **zip:** each entry must have its declared size and CRC-32. A CRC-32 of zero counts as not set, as in `archive/zip`. A cut zip has no list, since that stands at the end.
- **RAR:** it must end with its closing block, and each file with its declared size and checksum. RAR before version 5 may have no closing block. There the input must end exactly behind the last file, so a cut between two files cannot be seen. RAR 5 can leave a file's checksum out or have a BLAKE2 one in its place. Of such a file only the size is checked.
- **gzip, bzip2, xz, zstd:** the stream must reach its own end with its checksums, and nothing may follow it but the zero padding that `gzip -d` and `xz -d` ignore.

`Extract` promises this for the whole archive once it returns nil. `Decompress` promises it once a read has returned `io.EOF`. `Pick` promises it for each file it returns without an error: its size, and in a zip or RAR its checksum, with the exceptions above. A tar has no checksum for a file's content.

## Error text

An error names no path, entry name, link target or input bytes. An entry is named by its position in the archive, counted from 1, such as `entry 12`. A corrupt stream reads `unpack: corrupt <format> stream`, and a destination failure carries the operating system's reason, such as `file exists`.

unpack builds every error itself, so neither its text nor its chain holds an error that your source, a decoder or a parser made:

- A failed read of your source is `ErrSource`. The input may be fine, so another try makes sense. If you need the cause, keep it in your own reader. Only `io.EOF` itself ends a stream, and an error that wraps it is a failed read.
- A program that could not be started is `ErrProgram`, with the operating system's reason, its `syscall.Errno`, beside it. So is a program that was ended from outside, as by a machine that runs out of memory. unpack asks the system to end this program before your app then. The input may be fine, so do not mark it as bad at once. An archive that needs more memory than the machine has ends the program each time, so limit the number of tries.
- Once the call's context is done, the call returns the context's error, `context.Canceled` or `context.DeadlineExceeded`.
- A destination failure keeps only the operating system's reason, its `syscall.Errno`, so `errors.Is(err, fs.ErrExist)` works but no `*fs.PathError` naming the entry is reachable.
- A zip entry whose compression method is neither stored nor deflated is refused with `zip.ErrAlgorithm` in its chain.

What the function you pass to `Pick` returns comes back as it is, so its text is yours.

## The child that reads RAR

`rar.Reader()` runs your own program again, as `unpack rar child`. It gets nothing of your app's environment, only `GOMAXPROCS=2`. It reads the RAR from its standard input and writes a tar, and a fault in it ends only the child. `rar.Child()` at the very start of `main` is what makes it a reader and not a second copy of your app. Without that call the option refuses to start anything.

The child runs with the rights of your app. What it writes is checked like a tar from a stranger, so a child that an archive has taken over can still write nothing outside the destination through unpack. unpack does not lock the child in any further.

## The system's programs

`Command` starts one program, without a shell, by the absolute path you give. No part of the archive reaches its arguments. Its environment is what you pass and the memory limit, nothing of your app's own. The system bounds its memory too, before it gets the first byte. What it writes to its standard error is dropped. When a call ends early, the program and everything it started are killed.

A decoder is always one that this module wrote. You cannot pass one of your own, because unpack could not promise that a stream it did not read itself is whole.

## What it does not cover

- **Disk space.** `MaxBytes` bounds the file content written and `MaxEntries` the number of entries, but not the space the file system spends on them.
- **Another writer.** The `os.Root` keeps every write inside the destination when another process changes the tree during the call, but that process can still move or replace what was written. If it replaces an extracted file with a symlink before a later hard link names that file, the hard link is to the symlink. A symlink it adds is not checked. Extract into a directory no other process writes.
- **The content.** unpack does not inspect what a file holds.
