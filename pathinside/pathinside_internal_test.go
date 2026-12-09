package pathinside

import (
	"path/filepath"
	"slices"
	"testing"
)

// TestHasDotDotAfterVolume proves the security property on every platform,
// including the ones with no volumes: a ".." component after the volume
// designator is reported. The volume lengths are derived from
// filepath.VolumeName's documented contract ("C:" for a drive, `\\host\share`
// for a UNC share, "" elsewhere) and from internal/filepathlite's
// volumeNameLen, never from running this package.
func TestHasDotDotAfterVolume(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		slashed string
		volLen  int
		want    bool
	}{
		// volumeNameLen returns 2 for any path whose second byte is ":", with no
		// separator required, so a drive-relative path fuses ".." to the volume.
		{"drive-relative traversal, bare", "C:..", 2, true},
		{"drive-relative traversal with a child", "C:../probe", 2, true},
		{"drive-relative plain name", "C:x", 2, false},
		{"drive-relative buried traversal", "C:a/../b", 2, true},
		{"drive designator alone", "C:", 2, false},
		{"drive-absolute traversal", "C:/dumps/..", 2, true},
		{"drive-absolute two-dot name", "C:/dumps/..extras", 2, false},
		// `\\server\share` is 14 bytes, `\\?\C:` is 6: both are what VolumeName
		// returns for these shapes.
		{"UNC share with a traversal", "//server/share/..", 14, true},
		{"UNC share with no traversal", "//server/share/x", 14, false},
		{"device path with a traversal", "//?/C:/..", 6, true},
		// For `\\?\C:..` the device branch takes the whole string as the volume,
		// and `\\?\` tells Windows to skip path parsing, so ".." is a literal
		// name there.
		{"device path with the traversal inside the volume", "//?/C:..", 8, false},
		// volumeNameLen is 0 off Windows, so these four rows pin the Unix
		// reading: `C:..` is one ordinary name and a backslash is a name byte.
		{"unix reading of a drive-relative path", "C:..", 0, false},
		{"unix reading of a backslash name", `a\..\b`, 0, false},
		{"unix traversal", "/dumps/../etc", 0, true},
		{"unix traversal, relative", "a/../b", 0, true},
		{"empty path", "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasDotDotAfterVolume(tt.slashed, tt.volLen); got != tt.want {
				t.Errorf("hasDotDotAfterVolume(%q, %d) = %v, want %v", tt.slashed, tt.volLen, got, tt.want)
			}
		})
	}
}

// TestCutDeviceSelectorAt proves the Plan 9 rule on every platform: the device
// selector is a path's whole first component, and the names below it come back
// separately so they can be compared as a rooted path. deviceRooted is the
// answer cutDeviceSelector computes from the platform, strings.HasPrefix(p,
// "#") && filepath.IsAbs(p), true only on Plan 9 (Go 1.27.4
// internal/filepathlite/path_plan9.go, IsAbs); every row additionally runs with
// it false, which is every other platform, where the arm must be inert.
func TestCutDeviceSelectorAt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		p            string
		deviceRooted bool
		wantDevice   string
		wantNames    string
		wantInertly  string
	}{
		{"device selector alone", "#c", true, "#c", "", "#c"},
		{"a name below the device", "#c/time", true, "#c", "time", "#c/time"},
		{"an attach specification stays in the selector", "#Sfoo/x", true, "#Sfoo", "x", "#Sfoo/x"},
		{"a name below a two-byte selector", "#s/boot/x", true, "#s", "boot/x", "#s/boot/x"},
		{"a traversal below the device", "#c/..", true, "#c", "..", "#c/.."},
		{"a device name below a slash root", "/a/#c/time", false, "", "/a/#c/time", "/a/#c/time"},
		{"the current directory", ".", false, "", ".", "."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The helper cuts at filepath.Separator, so the slash-written table is
			// respelled for the platform running it; on Windows the separator is `\`.
			p, wantNames, wantInertly := filepath.FromSlash(tt.p), filepath.FromSlash(tt.wantNames), filepath.FromSlash(tt.wantInertly)
			device, names := cutDeviceSelectorAt(p, tt.deviceRooted)
			if device != tt.wantDevice || names != wantNames {
				t.Errorf("cutDeviceSelectorAt(%q, %v) = (%q, %q), want (%q, %q)", p, tt.deviceRooted, device, names, tt.wantDevice, wantNames)
			}
			device, names = cutDeviceSelectorAt(p, false)
			if device != "" || names != wantInertly {
				t.Errorf("cutDeviceSelectorAt(%q, false) = (%q, %q), want (%q, %q): the arm is inert off Plan 9", p, device, names, "", wantInertly)
			}
		})
	}
}

// TestVolumeFieldsSeparatesThePrefixFromTheHost is the separation an incomplete
// UNC designator needs: a device prefix is matched against the first three
// bytes and needs a separator after them (Go 1.27.4
// internal/filepathlite/path_windows.go, volumeNameLen and pathHasPrefixFold),
// so `\\??\` is an ordinary designator whose HOST is "??". Reading that host as
// a prefix gives an incomplete UNC name descendants. The designators are
// slash-written, which filepath.ToSlash leaves alone everywhere.
func TestVolumeFieldsSeparatesThePrefixFromTheHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		vol        string
		wantPrefix string
		wantNames  []string
		wantOK     bool
	}{
		{"a host that spells a device prefix", "//??/", "", []string{"??", ""}, true},
		{"an extended UNC designator", "//?/UNC/host/share", "?", []string{"UNC", "host", "share"}, true},
		{"a complete UNC designator", "//host/share", "", []string{"host", "share"}, true},
		{"a UNC name with no share", "//server", "", []string{"server"}, true},
		{"a UNC name whose share is empty", "//s/", "", []string{"s", ""}, true},
		{"a UNC name whose host is empty", "///.", "", []string{"", "."}, true},
		{"a device prefix alone", "//.", ".", nil, true},
		{"a device designator", "//?/C:", "?", []string{"C:"}, true},
		{"the root local device prefix", "/??/C:", "??", []string{"C:"}, true},
		{"a drive letter", "C:", "", nil, false},
		{"no designator", "", "", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefix, names, ok := volumeFields(tt.vol)
			if prefix != tt.wantPrefix || !slices.Equal(names, tt.wantNames) || ok != tt.wantOK {
				t.Errorf("volumeFields(%q) = (%q, %q, %v), want (%q, %q, %v)", tt.vol, prefix, names, ok, tt.wantPrefix, tt.wantNames, tt.wantOK)
			}
		})
	}
}

// TestVolumeRootKindRefusesARejectedDesignator pins the class of a path written
// with a UNC introducer whose designator filepath REFUSES: one holding an exact
// ".." makes filepath.VolumeName answer "" (Go 1.27.4
// internal/filepathlite/path_windows.go, validVolumeNameLen), so `///../x` has
// an introducer, no designator and no directory. The introducer is a Windows
// reading, supplied as a parameter.
func TestVolumeRootKindRefusesARejectedDesignator(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		p              string
		withIntroducer volumeKind
		withoutGrammar volumeKind
	}{
		{"a designator whose share is an exact traversal", "///../x", volumeObject, volumeNone},
		{"the same designator with nothing below it", "///..", volumeObject, volumeNone},
		{"an ordinary absolute path", "/a/b", volumeNone, volumeNone},
		{"a relative name", "a/b", volumeNone, volumeNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := volumeRootKindAt(tt.p, true); got != tt.withIntroducer {
				t.Errorf("volumeRootKindAt(%q, true) = %v, want %v", tt.p, got, tt.withIntroducer)
			}
			if got := volumeRootKindAt(tt.p, false); got != tt.withoutGrammar {
				t.Errorf("volumeRootKindAt(%q, false) = %v, want %v", tt.p, got, tt.withoutGrammar)
			}
		})
	}
}

// TestDriveRelativeBypassIsClosed states the reported bypass in the reporter's
// terms: the composition [IsCanonical] and [HasDotDot]'s godoc recommends,
// !IsCanonical(p) || HasDotDot(p), must refuse a drive-relative traversal.
// IsCanonical still accepts both inputs, on Windows because Clean leaves the
// volume alone and on Unix because they hold no separator at all, so the
// component walk is the half that has to refuse them.
//
// `C:a\..\b` is excluded deliberately: its IsCanonical answer differs between
// the platforms (Clean gives `C:b` on Windows), so asserting it unconditionally
// would pin a platform accident rather than the contract.
//
// The exported composition on the backslash spelling is asserted on Windows by
// TestDriveRelativeBypassIsClosedOnWindows: off Windows filepath.VolumeName
// answers "" for every input, so the volume skip is observable here only
// through the walk.
func TestDriveRelativeBypassIsClosed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		p    string
		// slashed is p as filepath.ToSlash rewrites it ON WINDOWS, written out
		// so the Windows reading is exercised wherever this test runs.
		slashed string
		volLen  int
	}{
		{"bare drive-relative traversal", `C:..`, "C:..", 2},
		{"drive-relative traversal with a child", `C:..\probe`, "C:../probe", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !IsCanonical(tt.p) {
				t.Errorf("IsCanonical(%q) = false, want true: Clean(%q) = %q", tt.p, tt.p, filepath.Clean(tt.p))
			}
			if !hasDotDotAfterVolume(tt.slashed, tt.volLen) {
				t.Errorf("hasDotDotAfterVolume(%q, %d) = false, want true", tt.slashed, tt.volLen)
			}
			if refused := !IsCanonical(tt.p) || hasDotDotAfterVolume(tt.slashed, tt.volLen); !refused {
				t.Errorf("!IsCanonical(%q) || HasDotDot(%q) = false: the composed rule accepts a drive-relative traversal", tt.p, tt.p)
			}
		})
	}
}
