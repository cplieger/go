//go:build unix

package unpack

import (
	"bytes"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// ownerUID is the file's owner, which only a Unix system reports.
func ownerUID(fi fs.FileInfo) (int, bool) { return int(fi.Sys().(*syscall.Stat_t).Uid), true }

// TestExtract_DirectoryModeIgnoresTheUmask changes the process umask, so it is not parallel: parallel tests wait
// until sequential ones finish.
func TestExtract_DirectoryModeIgnoresTheUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dst, err := extract(t, Tar, tarOf(t, dirEnt("d/"), reg("e/f", "x", 0o755)), roomy)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"d", "e"} {
		if got := lstatMode(t, filepath.Join(dst, d)); got != fs.ModeDir|0o755 {
			t.Errorf("%s: mode %v under umask 077, want drwxr-xr-x", d, got)
		}
	}
	if got := lstatMode(t, filepath.Join(dst, "e", "f")); got != 0o755 {
		t.Errorf("e/f: mode %v under umask 077, want -rwxr-xr-x", got)
	}
}

// TestExtract_LeavingLinkInTheDestinationIsRefused pins that a destination already holding a symlink that may leave
// it is refused before the first entry, so a new link naming it is never created.
func TestExtract_LeavingLinkInTheDestinationIsRefused(t *testing.T) {
	t.Parallel()
	dst := t.TempDir()
	if err := os.Symlink("../../../../..", filepath.Join(dst, "out")); err != nil {
		t.Fatal(err)
	}
	_, err := Extract(t.Context(), openRoot(t, dst), bytes.NewReader(tarOf(t, reg("f", "x", 0o644), sym("l", "out/etc"))), Tar, roomy)
	if err == nil || !strings.Contains(err.Error(), "a symlink already in the destination has a target that is not a canonical relative path inside it") {
		t.Errorf("Extract = %v, want the destination refused", err)
	}
	assertAbsent(t, filepath.Join(dst, "f"))
	assertAbsent(t, filepath.Join(dst, "l"))
	if _, err := extract(t, Tar, tarOf(t, dirEnt("d/"), sym("a", "d"), sym("b", "a/x")), roomy); err != nil {
		t.Errorf("Extract(a link through this call's own link) = %v, want nil", err)
	}
}

// TestExtract_LinkChainThroughAnExistingLink pins the case of a reused destination already holding e/x, a link out
// of it, and an archive whose first link names d/x/y while d is missing and whose second makes d a link to e. The
// destination is refused before the first entry, so neither link is ever created.
func TestExtract_LinkChainThroughAnExistingLink(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dst, outside := filepath.Join(base, "dst"), filepath.Join(base, "outside")
	for _, d := range []string{dst, outside, filepath.Join(dst, "e")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dst, "e", "x")); err != nil {
		t.Fatal(err)
	}
	_, err := Extract(t.Context(), openRoot(t, dst), bytes.NewReader(tarOf(t, sym("l1", "d/x/y"), sym("d", "e"))), Tar, roomy)
	if err == nil {
		t.Fatal("Extract = nil, want the destination refused")
	}
	assertAbsent(t, filepath.Join(dst, "l1"))
	assertAbsent(t, filepath.Join(dst, "d"))
}

// TestExtract_LinksNeverLeaveTheRoot is the containment property over random tar archives of directories, files,
// symlinks and hard links, extracted into an empty root, a root seeded with links that stay inside, and a root seeded
// with a link out of it. After every call, whatever its result: nothing outside the root changed, every symlink the
// root holds resolves inside it or not at all, and a root seeded with a link out of it was refused untouched.
func TestExtract_LinksNeverLeaveTheRoot(t *testing.T) {
	t.Parallel()
	names := []string{"a", "b", "c", "A", "a/b", "b/c", "a/b/c", "c/a", "d/l"}
	targets := []string{".", "..", "a", "b", "c", "A", "../a", "../..", "a/b", "../b/c", "../../../outside", "b/../a", "c/..", "./c", "../outside/s", "d", "l/x"}
	created, longest := 0, 0
	for run := range 300 {
		rng := rand.New(rand.NewPCG(uint64(run), 42))
		base := t.TempDir()
		root, outside := filepath.Join(base, "root"), filepath.Join(base, "outside")
		for _, d := range []string{root, outside} {
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(outside, "s"), []byte("sentinel"), 0o600); err != nil {
			t.Fatal(err)
		}
		seeded := map[string]bool{}
		seed := func(name, target string) {
			if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
			seeded[name] = true
		}
		escaping := run%3 == 2
		if run%3 > 0 {
			if err := os.Mkdir(filepath.Join(root, "d"), 0o755); err != nil {
				t.Fatal(err)
			}
			seed("l", "d")
			seed("d/up", "..")
		}
		if escaping {
			seed("d/x", "../../outside")
		}
		before := listing(t, root)
		var ents []ent
		for range 1 + rng.IntN(8) {
			name := names[rng.IntN(len(names))]
			switch rng.IntN(4) {
			case 0:
				ents = append(ents, dirEnt(name+"/"))
			case 1:
				ents = append(ents, reg(name, "x", 0o644))
			case 2:
				ents = append(ents, sym(name, targets[rng.IntN(len(targets))]))
			default:
				ents = append(ents, hard(name, names[rng.IntN(len(names))]))
			}
		}
		_, err := Extract(t.Context(), openRoot(t, root), bytes.NewReader(tarOf(t, ents...)), Tar, roomy)
		if got := listing(t, outside); !slices.Equal(got, []string{"s"}) {
			t.Fatalf("run %d: outside holds %v, want s alone", run, got)
		}
		if b, rerr := os.ReadFile(filepath.Join(outside, "s")); rerr != nil || string(b) != "sentinel" {
			t.Fatalf("run %d: outside/s = %q, %v; want it untouched", run, b, rerr)
		}
		if escaping {
			if err == nil || !slices.Equal(listing(t, root), before) {
				t.Fatalf("run %d: Extract = %v, want the seeded root refused untouched", run, err)
			}
			continue
		}
		n, chain := checkContained(t, run, root, seeded)
		created, longest = created+n, max(longest, chain)
	}
	if created == 0 {
		t.Error("no run created a symlink: the property was never exercised")
	}
	if longest < 3 {
		t.Errorf("the longest chain of created links is %d, want runs with chains of 3 or more", longest)
	}
}

// listing is every path under dir, sorted, symlinks not followed.
func listing(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// checkContained fails when a symlink under root resolves outside it, and returns how many symlinks root holds that
// were not seeded and the longest chain of links followed from one of them.
func checkContained(t *testing.T, run int, root string, seeded map[string]bool) (created, longest int) {
	t.Helper()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range listing(t, root) {
		p := filepath.Join(root, rel)
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if !seeded[rel] {
			created++
			longest = max(longest, chainLen(p))
		}
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			continue // dangling or a loop: no path through it leads anywhere
		}
		if r, _ := filepath.Rel(real, resolved); r == ".." || strings.HasPrefix(r, "../") {
			t.Errorf("run %d: %s resolves to %s, outside the root", run, rel, resolved)
		}
	}
	return created, longest
}

// chainLen counts the links followed from p while each target, joined to its link's directory, is itself a link,
// stopping at 40, the kernel's own bound.
func chainLen(p string) int {
	n := 0
	for ; n < 40; n++ {
		target, err := os.Readlink(p)
		if err != nil {
			return n
		}
		p = filepath.Join(filepath.Dir(p), target)
	}
	return n
}

// TestExtract_LinkChains pins containment over chains of links in every creation order. linkInside judges each
// target lexically at the link's real location, and every link in the tree passes it, so a chain stays inside
// whatever links it goes through; a target that climbs after a name, or past the root, is refused, so the order
// a -> b, b -> c/.., c -> ../.. never forms.
func TestExtract_LinkChains(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ents    []ent
		refused string // the link the call refuses, empty for none
		resolve map[string]string
		either  bool // a case-insensitive volume refuses the second name as taken; a case-sensitive one keeps both
	}{
		"link before its target":        {ents: []ent{sym("l", "d"), dirEnt("d/")}, resolve: map[string]string{"l": "d"}},
		"target before its link":        {ents: []ent{dirEnt("d/"), sym("l", "d")}, resolve: map[string]string{"l": "d"}},
		"a 3-link cycle":                {ents: []ent{sym("a", "b"), sym("b", "c"), sym("c", "a")}},
		"link to a link to a directory": {ents: []ent{dirEnt("d/"), sym("l1", "d"), sym("l2", "l1"), sym("l3", "l2")}, resolve: map[string]string{"l3": "d"}},
		"links built in reverse order":  {ents: []ent{sym("l3", "l2"), sym("l2", "l1"), sym("l1", "d"), dirEnt("d/")}, resolve: map[string]string{"l3": "d"}},
		"a file written through a link": {ents: []ent{sym("l", "d"), dirEnt("d/"), reg("l/f", "x", 0o644)}, refused: "l/f"},
		"a climb after a name":          {ents: []ent{sym("a", "b"), sym("b", "c/.."), sym("c", "../..")}, refused: "b"},
		"a climb past the root":         {ents: []ent{sym("a", "b"), sym("c", "../..")}, refused: "c"},
		"a chain up to the root": {
			ents:    []ent{dirEnt("p/q/"), sym("p/q/up", "../.."), sym("p/r", "q/up"), sym("s", "p/r")},
			resolve: map[string]string{"s": "."},
		},
		"a chain then a climb past it": {ents: []ent{dirEnt("p/q/"), sym("p/q/up", "../.."), sym("p/q/out", "up/..")}, refused: "p/q/out"},
		"names that differ by case":    {ents: []ent{dirEnt("D/"), sym("d", "D"), sym("D/l", "../d")}, either: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			root, outside := filepath.Join(base, "root"), filepath.Join(base, "outside")
			for _, d := range []string{root, outside} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			_, err := Extract(t.Context(), openRoot(t, root), bytes.NewReader(tarOf(t, tc.ents...)), Tar, roomy)
			if !tc.either && (err != nil) != (tc.refused != "") {
				t.Fatalf("Extract = %v, want refused %t", err, tc.refused != "")
			}
			if tc.refused != "" {
				assertAbsent(t, filepath.Join(root, tc.refused))
			}
			if got := listing(t, outside); len(got) != 0 {
				t.Errorf("outside holds %v, want nothing", got)
			}
			checkContained(t, 0, root, nil)
			real, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			for link, want := range tc.resolve {
				got, err := filepath.EvalSymlinks(filepath.Join(root, link))
				if err != nil || got != filepath.Join(real, want) {
					t.Errorf("%s resolves to %s, %v; want %s", link, got, err, filepath.Join(real, want))
				}
			}
		})
	}
}
