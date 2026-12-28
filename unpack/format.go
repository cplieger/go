package unpack

import "strings"

// Format names an archive or single-file compression format. [Extract] takes the archive formats (Tar, TarGz,
// TarBz2, TarXz, TarZstd, Zip and Rar) and [Decompress] the single-file ones (Raw, Gz, Bz2, Xz and Zstd).
type Format int

// The formats. Raw is content stored as is; the Xz and Zstd forms and Rar need an [Option].
const (
	Raw Format = iota + 1
	Tar
	TarGz
	TarBz2
	TarXz
	TarZstd
	Zip
	Rar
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
	{".rar", Rar},
	{".gz", Gz},
	{".bz2", Bz2},
	{".xz", Xz},
	{".zst", Zstd},
}

// FormatOf returns the format that name's extension names, matched without regard to case, and name without that
// extension; a name with no listed extension is Raw and stays whole. The spellings are .tar.gz, .tgz, .tar.bz2, .tbz2,
// .tbz, .tar.xz, .txz, .tar.zst, .tar, .zip, .rar, .gz, .bz2, .xz and .zst.
func FormatOf(name string) (stem string, f Format) {
	// Matched on a tail of the extension's own byte length rather than on a lowered copy: lowering can change the
	// length (U+0130 lowers to an ASCII i), which would read "z\u0130p" as zip.
	for _, e := range extensions {
		if at := len(name) - len(e.ext); at >= 0 && strings.EqualFold(name[at:], e.ext) {
			return name[:at], e.format
		}
	}
	return name, Raw
}

var formatNames = [...]string{
	Raw: "raw", Tar: "tar", TarGz: "tar.gz", TarBz2: "tar.bz2", TarXz: "tar.xz", TarZstd: "tar.zst", Zip: "zip", Rar: "rar",
	Gz: "gz", Bz2: "bz2", Xz: "xz", Zstd: "zst",
}

// name is f's long extension spelling; f must be one of the constants.
func (f Format) name() string { return formatNames[f] }

// archive reports whether f is a format Extract takes.
func (f Format) archive() bool { return f >= Tar && f <= Rar }

// single reports whether f is a format Decompress takes.
func (f Format) single() bool { return f == Raw || (f >= Gz && f <= Zstd) }
