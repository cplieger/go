// Package xz reads xz for [github.com/cplieger/go/unpack] in the process of the app. Pass [Decoder] to a call, for
// [unpack.Xz] and [unpack.TarXz].
//
// It reads the xz container itself and leaves only the LZMA2 data to github.com/ulikunitz/xz/lzma, so importing this
// package is what links that module into a binary.
package xz
