package envx

import (
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/masked"
)

// privateCanary is the secret that reachableFile, the symlink layout and the
// fake opener hold, which no error or record may carry.
const privateCanary = "pf-canary-7c1e"

// reachableFile writes privateCanary to a fresh file with mode perm and
// returns its path.
func reachableFile(t *testing.T, perm fs.FileMode) string {
	t.Helper()
	p := writeSecretFile(t, t.TempDir(), "secret", privateCanary+"\n")
	setMode(t, p, perm)
	return p
}

// setMode sets the file at p to perm and checks it, so a umask cannot weaken
// the fixture.
func setMode(t *testing.T, p string, perm fs.FileMode) {
	t.Helper()
	if err := os.Chmod(p, perm); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != perm {
		t.Fatalf("fixture mode = %v, want %v", fi.Mode().Perm(), perm)
	}
}

// reachOf is filesafe's verdict on the file at p in words, which depends on
// whether the filesystem keeps access-control lists; a private file fails t.
func reachOf(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reach, err := filesafe.ReachOf(f)
	if err != nil || reach == nil {
		t.Fatalf("filesafe.ReachOf(fixture) = %v, %v; want a reach", reach, err)
	}
	return reach.String()
}

// foreignFile is a 0600 file owned by another uid, which only root can make
// and still read; the test skips elsewhere.
func foreignFile(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("making a file another uid owns needs root")
	}
	p := reachableFile(t, 0o600)
	if err := os.Chown(p, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	return p
}

// ownerOnlyCalls are the secret calls that take options, each with
// OwnerOnlyFile alone or with FileOnly too.
func ownerOnlyCalls(src Source) map[string]func(Key) (masked.Secret, bool, error) {
	calls := map[string]func(Key) (masked.Secret, bool, error){}
	for name, opts := range map[string][]SecretOption{"": {OwnerOnlyFile()}, ", FileOnly": {FileOnly(), OwnerOnlyFile()}} {
		calls["Source.Secret"+name] = func(k Key) (masked.Secret, bool, error) {
			v, err := src.Secret(k, opts...)
			return v, err == nil, err
		}
		calls["Source.OptionalSecret"+name] = func(k Key) (masked.Secret, bool, error) { return src.OptionalSecret(k, opts...) }
		if src.Lookup == nil && src.Open == nil {
			calls["Secret"+name] = func(k Key) (masked.Secret, bool, error) {
				v, err := Secret(k, opts...)
				return v, err == nil, err
			}
			calls["OptionalSecret"+name] = func(k Key) (masked.Secret, bool, error) { return OptionalSecret(k, opts...) }
		}
	}
	return calls
}

// wantRefused checks that call refused the file as not private for reason,
// with ok false and the zero Secret, naming no path, content or uid.
func wantRefused(t *testing.T, call string, v masked.Secret, ok bool, err error, reason string, omit ...string) {
	t.Helper()
	assertSecretErr(t, err, ErrSecretFileNotPrivate)
	subject := "secret ENVX_PF from ENVX_PF_FILE"
	if strings.Contains(call, "FileOnly") {
		subject = "secret from ENVX_PF_FILE"
	}
	if want := subject + ": secret file is not private (" + reason + "); make the file owned by the app's user and reachable by no one else"; err == nil || err.Error() != want {
		t.Errorf("%s err = %v, want %q", call, err, want)
	}
	if ok || !v.IsZero() {
		t.Errorf("%s = (%q, %v) with the error, want the zero Secret and false", call, v.Reveal(), ok)
	}
	assertPermittedErrorTree(t, err)
	for _, s := range append(omit, privateCanary, "65534", "uid") {
		assertErrorOmits(t, err, s)
	}
}

// wantReachable checks that rec holds exactly one envx.secret.file_reachable
// warning for ENVX_PF with reason.
func wantReachable(t *testing.T, rec *recorder, reason string) {
	t.Helper()
	if len(rec.msgs) != 1 || rec.msgs[0] != "envx.secret.file_reachable" || rec.levels[0] != slog.LevelWarn {
		t.Fatalf("logged %q at %v, want envx.secret.file_reachable once at WARN", rec.msgs, rec.levels)
	}
	fix := "run chown " + strconv.Itoa(os.Geteuid()) + " and chmod 600 on the file, or move it to a disk that keeps file modes"
	if want := map[string]string{"key": "ENVX_PF", "file_key": "ENVX_PF_FILE", "reason": reason, "fix": fix}; !maps.Equal(rec.attrs[0], want) {
		t.Errorf("attrs = %v, want %v", rec.attrs[0], want)
	}
}

// TestSecret_followsALink uses the layout the kubelet's
// AtomicWriter writes (https://github.com/kubernetes/kubernetes/blob/master/pkg/volume/util/atomic_writer.go),
// where each key is a symlink through ..data to a timestamped directory.
func TestSecret_followsALink(t *testing.T) {
	dir := t.TempDir()
	stamp := "..2026_12_01_10_00_00.000000001"
	if err := os.Mkdir(filepath.Join(dir, stamp), 0o700); err != nil {
		t.Fatal(err)
	}
	file := writeSecretFile(t, filepath.Join(dir, stamp), "token", privateCanary+"\n")
	if err := os.Symlink(stamp, filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "token"), filepath.Join(dir, "token")); err != nil {
		t.Fatal(err)
	}
	unsetEnv(t, "ENVX_PF")
	for name, p := range map[string]string{"the key's link": filepath.Join(dir, "token"), "a link above the file": filepath.Join(dir, "..data", "token"), "the regular file": file} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENVX_PF_FILE", p)
			rec := captureWarns(t)
			for _, opts := range [][]SecretOption{nil, {OwnerOnlyFile()}} {
				if v, err := Secret(K("ENVX_PF"), opts...); err != nil || v.Reveal() != privateCanary || len(rec.msgs) != 0 {
					t.Errorf("Secret() = (%q, %v) with records %q, want (%q, nil) and none", v.Reveal(), err, rec.msgs, privateCanary)
				}
			}
		})
	}
	t.Run("a link to a file that others can reach", func(t *testing.T) {
		if err := os.Chmod(file, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_PF_FILE", filepath.Join(dir, "token"))
		_, err := Secret(K("ENVX_PF"), OwnerOnlyFile())
		assertSecretErr(t, err, ErrSecretFileNotPrivate)
	})
	t.Run("a link that leads nowhere", func(t *testing.T) {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_PF_FILE", filepath.Join(dir, "token"))
		v, err := Secret(K("ENVX_PF"))
		assertSecretErr(t, err, ErrSecretFileUnreadable)
		where, evalErr := filepath.EvalSymlinks(dir)
		if evalErr != nil {
			t.Fatal(evalErr)
		}
		want := "secret ENVX_PF from ENVX_PF_FILE: secret file could not be read: a link to " + strconv.Quote(filepath.Join(where, stamp, "token")) + ", and nothing is there; mount the folder that it leads to as well"
		if err == nil || err.Error() != want || !errors.Is(err, fs.ErrNotExist) || !v.IsZero() {
			t.Errorf("Secret() = %q, %v, want the zero Secret and %q", v.Reveal(), err, want)
		}
		assertPermittedErrorTree(t, err)
	})
}

// TestSecret_warns_on_a_file_everybody_can_reach pins the default: the
// reason is filesafe's verdict, and nothing is logged for a file only its
// owner or its group can reach, whoever owns it.
func TestSecret_warns_on_a_file_everybody_can_reach(t *testing.T) {
	unsetEnv(t, "ENVX_PF")
	for _, tc := range []struct {
		name   string
		file   func(*testing.T) string
		reason func(*testing.T, string) string
	}{
		{name: "0600, the app's own", file: func(t *testing.T) string { return reachableFile(t, 0o600) }},
		{name: "0644", file: func(t *testing.T) string { return reachableFile(t, 0o644) }, reason: reachOf},
		{name: "0640", file: func(t *testing.T) string { return reachableFile(t, 0o640) }},
		{name: "0600, owned by another user", file: foreignFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.file(t)
			t.Setenv("ENVX_PF_FILE", p)
			rec := captureWarns(t)
			v, err := Secret(K("ENVX_PF"))
			if tc.reason == nil {
				if len(rec.msgs) != 0 {
					t.Errorf("logged %q, want no record", rec.msgs)
				}
			} else {
				wantReachable(t, rec, tc.reason(t, p))
			}
			if err != nil || v.Reveal() != privateCanary {
				t.Errorf("Secret() = (%q, %v), want (%q, nil)", v.Reveal(), err, privateCanary)
			}
			for _, attrs := range rec.attrs {
				for _, value := range attrs {
					if strings.Contains(value, p) || strings.Contains(value, privateCanary) || strings.Contains(value, "65534") {
						t.Errorf("record attr %q carries the path, the content or a uid", value)
					}
				}
			}
		})
	}
}

// TestOwnerOnlyFile_refuses_a_file_that_is_not_private pins the opt-in
// refusal through every call that takes options, with and without FileOnly.
func TestOwnerOnlyFile_refuses_a_file_that_is_not_private(t *testing.T) {
	unsetEnv(t, "ENVX_PF")
	for _, tc := range []struct {
		name   string
		file   func(*testing.T) string
		reason func(*testing.T, string) string
	}{
		{name: "0600, the app's own", file: func(t *testing.T) string { return reachableFile(t, 0o600) }},
		{name: "0644", file: func(t *testing.T) string { return reachableFile(t, 0o644) }, reason: reachOf},
		{name: "0640", file: func(t *testing.T) string { return reachableFile(t, 0o640) }, reason: reachOf},
		{name: "owned by another user", file: foreignFile, reason: func(*testing.T, string) string { return "owned by another user" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.file(t)
			t.Setenv("ENVX_PF_FILE", p)
			for call, get := range ownerOnlyCalls(Source{}) {
				t.Run(call, func(t *testing.T) {
					rec := captureWarns(t)
					v, ok, err := get(K("ENVX_PF"))
					if len(rec.msgs) != 0 {
						t.Errorf("logged %q, want no record", rec.msgs)
					}
					if tc.reason == nil {
						if err != nil || !ok || v.Reveal() != privateCanary {
							t.Errorf("%s = (%q, %v, %v), want (%q, true, nil)", call, v.Reveal(), ok, err, privateCanary)
						}
						return
					}
					wantRefused(t, call, v, ok, err, tc.reason(t, p), p)
				})
			}
		})
	}
	t.Run("an inline KEY", func(t *testing.T) {
		t.Setenv("ENVX_PF", "inline")
		unsetEnv(t, "ENVX_PF_FILE")
		if v, err := Secret(K("ENVX_PF"), OwnerOnlyFile()); err != nil || v.Reveal() != "inline" {
			t.Errorf("Secret(OwnerOnlyFile) = (%q, %v), want (inline, nil): the option judges only a file", v.Reveal(), err)
		}
	})
}

// TestSecret_an_injected_file_has_an_unproven_reach pins an injected opener's
// fs.File that is not an *os.File; an *os.File it returns gets the real
// check.
func TestSecret_an_injected_file_has_an_unproven_reach(t *testing.T) {
	newOpener := func(t *testing.T, mayRead bool) *fakeOpener {
		o := &fakeOpener{files: fstest.MapFS{"secret": {Data: []byte(privateCanary)}}}
		if !mayRead {
			o.read = func(string, []byte) (int, error) {
				t.Error("the file was read before the refusal")
				return 0, fs.ErrInvalid
			}
		}
		return o
	}
	env := mapLookup(map[string]string{"ENVX_PF_FILE": "secret"})
	t.Run("default", func(t *testing.T) {
		rec := captureWarns(t)
		v, err := Source{Lookup: env, Open: newOpener(t, true).Open}.Secret(K("ENVX_PF"))
		wantReachable(t, rec, "reach unproven")
		if err != nil || v.Reveal() != privateCanary {
			t.Errorf("Secret() = (%q, %v), want (%q, nil)", v.Reveal(), err, privateCanary)
		}
	})
	t.Run("an *os.File", func(t *testing.T) {
		p := reachableFile(t, 0o644)
		open := func(name string) (fs.File, error) { return os.Open(name) }
		rec := captureWarns(t)
		src := Source{Lookup: mapLookup(map[string]string{"ENVX_PF_FILE": p}), Open: open}
		if v, err := src.Secret(K("ENVX_PF")); err != nil || v.Reveal() != privateCanary {
			t.Errorf("Secret() = (%q, %v), want (%q, nil)", v.Reveal(), err, privateCanary)
		}
		wantReachable(t, rec, reachOf(t, p))
	})
	t.Run("OwnerOnlyFile", func(t *testing.T) {
		o := newOpener(t, false)
		calls := ownerOnlyCalls(Source{Lookup: env, Open: o.Open})
		for call, get := range calls {
			t.Run(call, func(t *testing.T) {
				rec := captureWarns(t)
				v, ok, err := get(K("ENVX_PF"))
				wantRefused(t, call, v, ok, err, "reach unproven")
				if len(rec.msgs) != 0 {
					t.Errorf("logged %q, want no record", rec.msgs)
				}
			})
		}
		if len(o.names) != len(calls) || o.closes != len(calls) {
			t.Errorf("opened %d and closed %d files, want %d each", len(o.names), o.closes, len(calls))
		}
	})
}

// TestSecret_judges_the_descriptor_it_reads pins that the verdict comes from
// the open descriptor: a reachable file swapped in at the path after the open
// is neither judged nor read, and a descriptor whose stat fails is an
// unreadable file.
func TestSecret_judges_the_descriptor_it_reads(t *testing.T) {
	unsetEnv(t, "ENVX_PF")
	for name, opts := range map[string][]SecretOption{"": nil, ", OwnerOnlyFile": {OwnerOnlyFile()}} {
		t.Run("a file swapped in after the open"+name, func(t *testing.T) {
			p := reachableFile(t, 0o600)
			other := filepath.Join(filepath.Dir(p), "other")
			if err := os.WriteFile(other, []byte("swapped"), 0o644); err != nil {
				t.Fatal(err)
			}
			setMode(t, other, 0o644)
			secretStatHook = func() {
				if err := os.Rename(other, p); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(func() { secretStatHook = nil })
			t.Setenv("ENVX_PF_FILE", p)
			rec := captureWarns(t)
			if v, err := Secret(K("ENVX_PF"), opts...); err != nil || v.Reveal() != privateCanary || len(rec.msgs) != 0 {
				t.Errorf("Secret() = (%q, %v) with records %q, want (%q, nil) and no record", v.Reveal(), err, rec.msgs, privateCanary)
			}
		})
	}
	t.Run("a descriptor whose stat fails", func(t *testing.T) {
		p := reachableFile(t, 0o600)
		var opened *os.File
		open := func(name string) (fs.File, error) {
			f, err := os.Open(name)
			opened = f
			return f, err
		}
		secretStatHook = func() { _ = opened.Close() }
		t.Cleanup(func() { secretStatHook = nil })
		_, err := Source{Lookup: mapLookup(map[string]string{"ENVX_PF_FILE": p}), Open: open}.Secret(K("ENVX_PF"))
		assertSecretErr(t, err, ErrSecretFileUnreadable)
		if err == nil || !errors.Is(err, fs.ErrClosed) || !strings.Contains(err.Error(), ": stat: ") {
			t.Errorf("err = %v, want the stat step's fs.ErrClosed", err)
		}
		assertErrorOmits(t, err, p)
	})
}

// TestFileOnly_counts_its_two_warnings_apart pins that an empty KEY beside a
// reachable KEY_FILE logs envx.secret.key_ignored and
// envx.secret.file_reachable once each.
func TestFileOnly_counts_its_two_warnings_apart(t *testing.T) {
	t.Setenv("ENVX_PF", "")
	t.Setenv("ENVX_PF_FILE", reachableFile(t, 0o644))
	rec := captureWarns(t)
	if v, err := Secret(K("ENVX_PF"), FileOnly()); err != nil || v.Reveal() != privateCanary {
		t.Errorf("Secret() = (%q, %v), want (%q, nil)", v.Reveal(), err, privateCanary)
	}
	if len(rec.msgs) != 2 || rec.count("envx.secret.key_ignored") != 1 || rec.count("envx.secret.file_reachable") != 1 {
		t.Errorf("logged %q, want envx.secret.key_ignored and envx.secret.file_reachable once each", rec.msgs)
	}
}

// TestSecret_a_root_owned_file_seen_by_another_user pins, without root, that
// another user's file is judged by who can reach it, and that OwnerOnlyFile
// refuses it for its owner.
func TestSecret_a_root_owned_file_seen_by_another_user(t *testing.T) {
	const p = "/etc/passwd"
	skip := "needs a non-root user and a root-owned, world-readable " + p
	fi, err := os.Lstat(p)
	if os.Geteuid() == 0 || err != nil || !fi.Mode().IsRegular() {
		t.Skip(skip)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != 0 || fi.Mode().Perm()&0o004 == 0 {
		t.Skip(skip)
	}
	unsetEnv(t, "ENVX_PF")
	t.Setenv("ENVX_PF_FILE", p)
	rec := captureWarns(t)
	if _, err := Secret(K("ENVX_PF")); err != nil {
		t.Errorf("Secret() err = %v, want the file read", err)
	}
	wantReachable(t, rec, reachOf(t, p))
	for call, get := range ownerOnlyCalls(Source{}) {
		v, ok, err := get(K("ENVX_PF"))
		assertSecretErr(t, err, ErrSecretFileNotPrivate)
		if ok || !v.IsZero() || err == nil || !strings.Contains(err.Error(), "(owned by another user)") {
			t.Errorf("%s = (%v, %v), want the owner refusal", call, ok, err)
		}
	}
}
