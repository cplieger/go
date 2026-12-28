package unpack

import "testing"

// TestFormatOf pins the one extension table: matched without regard to case, a tar form wins over the compression
// suffix it ends in, and a name with no listed extension is Raw and whole, a version-bearing one included.
func TestFormatOf(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		f    Format
		stem string
	}{
		"tool.tar.gz":  {TarGz, "tool"},
		"tool.tgz":     {TarGz, "tool"},
		"tool.tar.bz2": {TarBz2, "tool"},
		"tool.tbz2":    {TarBz2, "tool"},
		"tool.tbz":     {TarBz2, "tool"},
		"tool.tar.xz":  {TarXz, "tool"},
		"tool.txz":     {TarXz, "tool"},
		"tool.tar.zst": {TarZstd, "tool"},
		"tool.tar":     {Tar, "tool"},
		"tool.zip":     {Zip, "tool"},
		"tool.rar":     {Rar, "tool"},
		"tool.gz":      {Gz, "tool"},
		"tool.bz2":     {Bz2, "tool"},
		"tool.xz":      {Xz, "tool"},
		"tool.zst":     {Zstd, "tool"},

		"prometheus-3.14.0.linux-amd64.tar.gz": {TarGz, "prometheus-3.14.0.linux-amd64"},
		"Tool-1.2.3.ZIP":                       {Zip, "Tool-1.2.3"},
		"TOOL.TAR.ZST":                         {TarZstd, "TOOL"},
		// U+0130 lowers to an ASCII i, so a match on a lowered copy would read this as zip.
		"tool.z\u0130p": {Raw, "tool.z\u0130p"},

		"":           {Raw, ""},
		"yt-dlp":     {Raw, "yt-dlp"},
		"tool.v2":    {Raw, "tool.v2"},
		"tool-1.2.3": {Raw, "tool-1.2.3"},
		"tool.exe":   {Raw, "tool.exe"},
		".gz":        {Gz, ""},
		"gz":         {Raw, "gz"},
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if stem, f := FormatOf(name); f != want.f || stem != want.stem {
				t.Errorf("FormatOf(%q) = %q, %v, want %q, %v", name, stem, f, want.stem, want.f)
			}
		})
	}
}

func TestFormat_Kinds(t *testing.T) {
	t.Parallel()
	for f := Raw; f <= Zstd; f++ {
		if f.archive() == f.single() {
			t.Errorf("%s: archive() = single() = %v, want exactly one", f.name(), f.archive())
		}
	}
	for _, f := range []Format{0, Zstd + 1, -1} {
		if f.archive() || f.single() {
			t.Errorf("Format(%d) is taken, want refused", f)
		}
	}
}
