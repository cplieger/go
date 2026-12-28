# The limits

This page is for a developer choosing the values to pass in `Limits`. It says what each field counts, when unpack checks it, and what you get back when the input crosses it.

## Every field is required

`Extract` and `Pick` refuse a `Limits` with a zero or negative field. `Decompress` takes two of them as `maxOut` and `maxDict`, and refuses a zero one too.

## What each field counts

| Field | Counts | Checked |
| --- | --- | --- |
| `MaxBytes` | The decompressed bytes of a tar stream, and, separately, the file content written. In `Pick`, the content of the chosen files of a zip or RAR together | As the bytes are read. A zip's declared sizes are added up before the first entry is written |
| `MaxEntries` | Every archive entry, and in `Extract` each parent directory it creates because the archive did not list it | As each tar header is read. A zip's central directory records are counted before `archive/zip` reads them |
| `MaxEntryBytes` | One file's content. In `Pick`, only that of each chosen one | A tar header's size and a zip's declared size before the content is read, then the content as it is read |
| `MaxDict` | The dictionary or window of an xz or zstd stream or a RAR | From each xz block header and each RAR entry before the dictionary is allocated. With `Command`, by the program |

The content is counted as well as the declared sizes, so an archive whose sizes lie still stops at the limit. A sparse file in a tar counts with its full size, holes included.

`Pick` adds up the sizes of the files you chose and refuses the call before it reads the first one if they are over `MaxBytes` together. Your function sees the sizes, so it can choose as many as fit and leave the rest to another call.

`Pick` walks a tar twice, once for the list and once up to the last chosen file, and both walks count against `MaxBytes`. Set it to twice the size you expect. A zip has a list of its own, and the list of a RAR does not count, so there only the chosen files do.

## Refused, never cut short

A read past a limit fails. No call returns a shortened file or stream. The error is a `*LimitError`. Its `Limit` field names the crossed `Limits` field, such as `unpack.MaxEntries`, and `At` holds the value you set. `Limit.String` gives `max_entries` for a log field. No other failure is a `*LimitError`, so an error that is not one means a corrupt or unreadable input, a refused entry, a destination that failed or a program that did not run to its end.

When `Extract` fails, the `Report` is zero and the entries written so far stay in the destination. Remove the directory if you do not want a partial tree.

## Zip

A zip names its entries in a central directory at its end. Before `archive/zip` reads that directory, unpack walks it. The walk refuses the archive at record `MaxEntries + 1` or at a record over 4142 bytes. It also refuses it once the records it walked pass 64 MiB together. So `archive/zip` holds at most `MaxEntries` such records in memory, and at most 64 MiB of them.

`archive/zip` parses the same bytes the walk read, and a source that changes so that it would read others is refused. The walk also refuses a directory that holds a different number of records than its end record declares. Before the first entry opens, `Extract` checks that each entry is stored or deflated and not encrypted. It checks each declared size against `MaxEntryBytes`, and their sum against `MaxBytes`.

unpack reads each entry's data itself. At the end of an entry it checks the size and the CRC-32, and the CRC-32 of a data descriptor when the entry has one. It never calls `archive/zip`'s decompressors, so one registered elsewhere in your process is never reached.

## RAR

RAR is a complex format, and a Go function that reads it cannot be stopped from outside. So the `rar` package starts your own program once more as a child that only reads the RAR. The system ends the child when it takes too much:

- **time of the processor:** 10 seconds, and one more for each 4 MiB of `MaxBytes`
- **memory:** 256 MiB, and three times `MaxDict`

An archive that takes more time is refused as one that takes too much time. One that needs more memory reads as corrupt. Where the machine has less memory than this, it is `ErrProgram`. A program built with Go's race detector has no bound on its memory, since the detector takes far more. The child writes the entries as a tar, so every limit on this page holds for a RAR too.

## Dictionaries

A compressor picks the dictionary, and a file can need a larger one than its content. `xz -6`, the default level, uses 8 MiB, and `xz -9` 64 MiB. `zstd` uses up to 8 MiB at its ordinary levels and up to 128 MiB with `--ultra`. RAR uses up to 32 MiB unless it is told otherwise. A `MaxDict` of 64 MiB reads what people usually publish.

The xz package reads each block header and takes the dictionary the header declares, or the block's declared content size when that is smaller. The decoder never holds less than 4096 bytes, so that floor counts too. It refuses a block whose dictionary is over `MaxDict` before the block's decoder exists, and reads no more of a block than the compressed size its header declares.

Each block costs a decoder and a dictionary of its own, so a small file of very many blocks could cost far more memory than its content. The xz package therefore refuses a file with more than 4096 blocks, or with dictionaries of more than 64 times `MaxDict` together. Each 64 KiB of content allows one block more, and each byte of content 128 bytes of dictionary.

`Command` gives the limit to the program: in the variable `XZ_DEFAULTS` for xz, with 4 MiB for the program's own needs, and as `--memory` for zstd. The program then refuses the stream, which reads as a corrupt one, since only the program knows why it stopped.

A program can pass that limit by. The `xz` of BusyBox ignores the variable, and `zstd` reads a part in the format of xz without its limit. So the system also bounds what the program may write to, its heap above all, at `MaxDict` and 64 MiB. `zstd` 1.5.7 needs 20 MiB beside the dictionary, and `xz` 5.8.1 and BusyBox 1.37 need 1 MiB.

## Names

`Pick` holds the whole list in memory for your function, and `Extract` the names of what it wrote. Both refuse a name over 4096 bytes, and names of more than 64 MiB together.

## Cancellation

Every read checks the call's context. Once the context is done, the call returns the context's error, and a program that `Command` started is killed. A read that is blocked in your own source returns only when the source does, so close the source to stop it.
