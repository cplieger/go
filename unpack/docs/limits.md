# The limits

This page is for a developer choosing the `maxOut` to pass to `Decompress`. It says what each limit counts, when unpack checks it, and what you get back when the input crosses it.

## The limits are required

`Decompress` refuses a zero or negative `maxOut`.

## What each limit counts

| Limit | Counts | Checked |
| --- | --- | --- |
| `MaxBytes` | The decompressed bytes, `maxOut` | As the bytes are read, before any check that the stream is corrupt |
| `MaxDict` | The dictionary or window a decoder allocates | By the decoder, from each xz block header or zstd frame header, before the decoder allocates it |

The bytes a decoder produces are counted before unpack looks at a failure that came with them. So a stream that holds more than its headers declare, and more than `maxOut`, reports the limit, not a corrupt stream.

## Refused, never cut short

A read past a limit fails. No call returns a shortened stream. The error is a `*LimitError`. Its `Limit` field names the crossed limit, such as `unpack.MaxBytes`, and `At` holds the value you set. `Limit.String` gives `max_bytes` for a log field. No other failure is a `*LimitError`, so an error that is not one means a corrupt or unreadable input. Once a read has failed, every later read returns the same error.

## The dictionary checks

The xz decoder reads each block header and takes the dictionary the header declares, or the block's declared content size when that is smaller. The decoder never holds less than 4096 bytes, so that floor counts too. It refuses a block whose dictionary is over `MaxDict` before the block's decoder exists. On a 32-bit build it also refuses a dictionary an `int` cannot hold, and the error's `At` is then that largest `int`. It reads no more of a block than the compressed size its header declares. The zstd decoder does the same with each frame's window, or with the content size a single-segment frame declares.

## The dictionary limit in Decompress

`Decompress` gives the decoder `maxOut` as `MaxDict`, raised to 4096, the xz decoder's floor, and capped at `math.MaxUint32` and at the largest `int`. A file never needs a dictionary larger than its content, but a compressor can still pick one. `xz -6`, the default level, uses an 8 MiB dictionary. When a block does not declare its content size, `Decompress` refuses such a file as `MaxDict` with a `maxOut` under 8 MiB, even when the content fits. Set `maxOut` at or above the dictionary size your source uses.

## Cancellation

Every read checks the call's context before and after it, so cancellation is seen between reads. Once the context is done, the call returns the context's error. unpack also closes the decoder at that moment. The `xz` and `zstd` subpackages decode in the reading goroutine, so their Close does not cut short a read in progress, which ends after one buffer of output. A decoder of your own that can block on work of its own, such as a child process, must make a pending read return when it is closed. A read already blocked in your source returns only when your source does, so give a source that can stall its own deadline, such as a response body read under the request's context.
