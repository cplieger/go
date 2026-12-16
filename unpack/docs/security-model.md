# What unpack refuses

This page is for a developer deciding whether unpack's checks answer the stream in front of them. It lists what the errors say, what a decoder you write must do, and what unpack leaves to you.

## Error text

An error names no path or input bytes. A corrupt or unreadable stream reads `unpack: corrupt or unreadable <format> stream`.

unpack never returns an error your source, your decoder or a standard library decoder made. It builds every error itself, so neither its text nor its chain holds theirs:

- A failed read of your source and a decoder's error read as a corrupt or unreadable stream with no cause. Only `io.EOF` itself ends a stream, and an error that wraps it is a failed read. No byte that came with a failed read is decoded.
- Once the call's context is done, the call returns the context's error, `context.Canceled` or `context.DeadlineExceeded`. A source error that wraps a cancellation of its own is a failed read.

The `xz` and `zstd` subpackages follow the same rules when you call their `Decode` directly. Their errors are fixed text, and their first failure is their last.

## A decoder you write

A `Decoder` passed with `WithDecoder` must:

- refuse a stream that needs more than `maxDict` by returning a `*LimitError` whose `Limit` is `unpack.MaxDict` itself, not wrapped. unpack reports it with the limit you configured. Any other error, a wrapped `*LimitError` included, is a corrupt stream
- stop any wait on work of its own, such as a child process, once the context it is given is done. Run a child with `exec.CommandContext` and that context.
- make a pending `Read` return when your code closes the stream during that read. unpack then reports a closed stream, never the end of the stream, whatever your decoder returned.
- report a failure found after the last byte as a `Close` error, which unpack reports as a corrupt stream. `Close` is called exactly once, in the read that reaches the end of the stream or when your code closes the stream first.

A decoder that runs a program as a child process is harder to get right than it looks. When `os/exec` copies the input to the child, `Cmd.Wait` waits for that copy, which can block on a slow source after the child is gone. A child that stops on its own memory limit exits with an error, which unpack reports as a corrupt stream, not a `*LimitError`. Prefer the `xz` and `zstd` subpackages, which decode in your process and keep every rule above.

## What it does not cover

- **The content.** unpack does not inspect what a decompressed file holds.
