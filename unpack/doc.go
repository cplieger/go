// Package unpack decompresses untrusted single-file streams under a byte limit the caller sets.
//
// [Decompress] reads one gzip, bzip2, xz or zstd stream, or raw content, up to maxOut decompressed bytes, and its
// stream is whole, checks included, only once a Read has returned io.EOF. Crossing the limit, or a decoder's
// dictionary limit, is a [*LimitError] and nothing else is, so a caller tells a limit from a corrupt stream with
// [errors.As]. Errors name no path or input value, and none carries an error the source, a [Decoder] or a decoder of
// the standard library returned: the package builds each error itself.
//
// This package imports only the standard library. The xz and zstd decoders live in the
// [github.com/cplieger/go/unpack/xz] and [github.com/cplieger/go/unpack/zstd] subpackages and are passed in through
// [WithDecoder], as is any [Decoder] the caller writes; a binary links a decoder only by importing it.
package unpack
