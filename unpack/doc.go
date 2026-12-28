// Package unpack unpacks archives and compressed files from strangers, within limits the caller sets.
//
// [Extract] writes a whole tar, zip or RAR into an [os.Root], [Pick] reads one file out of one, and [Decompress] reads a
// single compressed file. [FormatOf] tells a format by a file name. Extract and Pick take [Limits]: decompressed bytes,
// entries, bytes of one entry and the dictionary; Decompress takes the first and the last. Crossing one is a
// [*LimitError] and nothing else is, so a caller tells a limit from a corrupt archive with [errors.As]. Input that was
// cut off never reads as whole. Errors name no path, entry name or input value, and carry no error that a source, a
// decoder or a parser returned; what [Pick]'s own function returns comes back as it is.
//
// This package imports only the standard library, which reads gzip and bzip2. For the others a call takes an [Option]:
// the xz package beside this one reads xz in the process, the rar package reads RAR in a child of the app, and [Command]
// runs the system's own xz or zstd. A program holds a decoder only when it imports it.
package unpack
