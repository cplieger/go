// Package xz decodes xz data for [github.com/cplieger/go/unpack], bounding each block's dictionary from its header
// before the block's decoder exists.
//
// Pass [Decode] to [unpack.WithDecoder] for [unpack.Xz]. It reads the xz container itself and leaves only the LZMA2
// data to github.com/ulikunitz/xz/lzma, so importing this package is what links that module into a binary.
package xz
