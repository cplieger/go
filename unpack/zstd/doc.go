// Package zstd decodes zstd data for [github.com/cplieger/go/unpack], bounding each frame's window from its header
// before the frame is decoded.
//
// Pass [Decode] to [unpack.WithDecoder] for [unpack.Zstd]. It decodes with github.com/klauspost/compress/zstd, so
// importing this package is what links that module into a binary.
package zstd
