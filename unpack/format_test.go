package unpack

import "testing"

// TestFormatOf pins the one extension table: matched without regard to case, a tar form wins over the compression
// suffix it ends in, and a name with no listed extension is Raw and false, a version-bearing one included.
func TestFormatOf(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		f  Format
		ok bool
	}{
		"tool.tar.gz":  {TarGz, true},
		"tool.tgz":     {TarGz, true},
		"tool.tar.bz2": {TarBz2, true},
		"tool.tbz2":    {TarBz2, true},
		"tool.tbz":     {TarBz2, true},
		"tool.tar.xz":  {TarXz, true},
		"tool.txz":     {TarXz, true},
		"tool.tar.zst": {TarZstd, true},
		"tool.tar":     {Tar, true},
		"tool.zip":     {Zip, true},
		"tool.gz":      {Gz, true},
		"tool.bz2":     {Bz2, true},
		"tool.xz":      {Xz, true},
		"tool.zst":     {Zstd, true},

		"prometheus-3.14.0.linux-amd64.tar.gz": {TarGz, true},
		"Tool-1.2.3.ZIP":                       {Zip, true},
		"TOOL.TAR.ZST":                         {TarZstd, true},
		// U+0130 lowers to an ASCII i, so a match on a lowered copy would read this as zip.
		"tool.z\u0130p": {Raw, false},

		"":           {Raw, false},
		"yt-dlp":     {Raw, false},
		"tool.v2":    {Raw, false},
		"tool-1.2.3": {Raw, false},
		"tool.exe":   {Raw, false},
		".gz":        {Gz, true},
		"gz":         {Raw, false},
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, ok := FormatOf(name)
			if f != want.f || ok != want.ok {
				t.Errorf("FormatOf(%q) = %v, %v, want %v, %v", name, f, ok, want.f, want.ok)
			}
		})
	}
}

func TestFormat_Single(t *testing.T) {
	t.Parallel()
	for f, want := range map[Format]bool{Raw: true, Gz: true, Bz2: true, Xz: true, Zstd: true, Tar: false, TarGz: false, Zip: false, 0: false, Zstd + 1: false, -1: false} {
		if f.single() != want {
			t.Errorf("Format(%d).single() = %v, want %v", f, f.single(), want)
		}
	}
}
