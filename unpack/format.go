package unpack

import "strings"

// Format names an archive or single-file compression format, as [FormatOf] reads it from a file name. [Decompress]
// takes the single-file ones: Raw, Gz, Bz2, Xz and Zstd.
type Format int

// The formats. Raw is content stored as is; the Xz and Zstd forms need a [Decoder] passed with [WithDecoder].
const (
	Raw Format = iota + 1
	Tar
	TarGz
	TarBz2
	TarXz
	TarZstd
	Zip
	Gz
	Bz2
	Xz
	Zstd
)

// extensions is the one extension table, the tar forms first so tar.gz is matched before gz.
var extensions = []struct {
	ext    string
	format Format
}{
	{".tar.gz", TarGz},
	{".tgz", TarGz},
	{".tar.bz2", TarBz2},
	{".tbz2", TarBz2},
	{".tbz", TarBz2},
	{".tar.xz", TarXz},
	{".txz", TarXz},
	{".tar.zst", TarZstd},
	{".tar", Tar},
	{".zip", Zip},
	{".gz", Gz},
	{".bz2", Bz2},
	{".xz", Xz},
	{".zst", Zstd},
}

// FormatOf returns the format name's extension names, matched without regard to case, and true; a name with no
// listed extension answers Raw and false. The spellings are .tar.gz, .tgz, .tar.bz2, .tbz2, .tbz, .tar.xz, .txz,
// .tar.zst, .tar, .zip, .gz, .bz2, .xz and .zst.
func FormatOf(name string) (Format, bool) {
	// Matched on a tail of the extension's own byte length rather than on a lowered copy: lowering can change the
	// length (U+0130 lowers to an ASCII i), which would read "z\u0130p" as zip.
	for _, e := range extensions {
		if len(name) >= len(e.ext) && strings.EqualFold(name[len(name)-len(e.ext):], e.ext) {
			return e.format, true
		}
	}
	return Raw, false
}

var formatNames = [...]string{Raw: "raw", Gz: "gz", Bz2: "bz2", Xz: "xz", Zstd: "zst"}

// name is f's extension spelling; f must be a format Decompress takes.
func (f Format) name() string { return formatNames[f] }

// single reports whether f is a format Decompress takes.
func (f Format) single() bool { return f == Raw || (f >= Gz && f <= Zstd) }
