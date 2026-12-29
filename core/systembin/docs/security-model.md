# What the fixed directories protect

This page is for a developer deciding whether systembin answers the threat in front of them. It says what running a binary from `/usr/bin` or `/bin` defends against, and what it leaves to you.

## The threat

`exec.Command("tar")` runs the first `tar` on `PATH`. When `PATH` lists a directory before the system ones, whoever can write that directory decides what your app runs. A common case is a tools directory on a persistent volume, put first so a shell finds the tools installed there. A file planted in it under a system binary's name runs every time your app spawns that name, survives a container restart, and runs with your app's rights.

systembin closes that path. It looks only in `/usr/bin` and `/bin`, which the image provides, so a file planted anywhere else is never chosen. It reads no environment variable, so no setting can add a directory, and a name it cannot find is refused rather than looked up on `PATH`. A name with a path separator is refused too, so the argument cannot name a file outside the directories.

## What it does not cover

- **A process that can write the system directories.** These directories belong to root. If your app runs as root, code running as your app can still replace `/usr/bin/tar`. What changes is persistence: a file placed there disappears with the container, while one placed on a volume stays.
- **What the child runs.** The child inherits your app's environment, `PATH` included, unless you set `cmd.Env`. A binary that is a shell script, such as `/usr/bin/gunzip`, runs other binaries by bare name. Set the child's `PATH` to `SearchPath()` when it needs nothing else, or put `SearchPath()` first when it needs more.
- **Where a symlink points.** A symlink in `/usr/bin` is followed wherever it leads, because the image's packages ship tools as links (`unxz` links to `xz`, every busybox applet links to busybox). The link itself is still in a directory the image provides.
- **A file replaced between the check and the spawn.** `Path` checks the file when you call it, and the kernel resolves the path again when the command starts. Someone who can write `/usr/bin` can swap the file in between, which is the first case above.
- **Ownership and mode of the directories.** systembin trusts `/usr/bin` and `/bin` as the image left them and does not check who owns them.
