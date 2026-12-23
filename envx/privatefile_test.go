package envx

import (
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cplieger/go/masked"
)

// privateCanary is the content of every secret file in this file's tests,
// which no error or record may carry.
const privateCanary = "pf-canary-7c1e"

// reachableFile writes privateCanary to a fresh file with mode perm, checked
// after the write so a umask cannot weaken the fixture, and returns its path.
func reachableFile(t *testing.T, perm fs.FileMode) string {
	t.Helper()
	p := writeSecretFile(t, t.TempDir(), "secret", privateCanary+"\n")
	if err := os.Chmod(p, perm); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != perm {
		t.Fatalf("fixture mode = %v, %v; want %v", fi.Mode().Perm(), err, perm)
	}
	return p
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
// FileOnly and OwnerOnlyFile, as a runner app reads its key.
func ownerOnlyCalls(src Source) map[string]func(Key) (masked.Secret, error) {
	calls := map[string]func(Key) (masked.Secret, error){
		"Source.Secret": func(k Key) (masked.Secret, error) { return src.Secret(k, FileOnly(), OwnerOnlyFile()) },
		"Source.OptionalSecret": func(k Key) (masked.Secret, error) {
			v, _, err := src.OptionalSecret(k, FileOnly(), OwnerOnlyFile())
			return v, err
		},
	}
	if src.Open == nil {
		calls["Secret"] = func(k Key) (masked.Secret, error) { return Secret(k, FileOnly(), OwnerOnlyFile()) }
		calls["OptionalSecret"] = func(k Key) (masked.Secret, error) {
			v, _, err := OptionalSecret(k, FileOnly(), OwnerOnlyFile())
			return v, err
		}
	}
	return calls
}

// wantReachable checks that rec holds exactly one envx.secret.file_reachable
// warning for ENVX_PF with reason.
func wantReachable(t *testing.T, rec *recorder, reason string) {
	t.Helper()
	if len(rec.msgs) != 1 || rec.msgs[0] != "envx.secret.file_reachable" || rec.levels[0] != slog.LevelWarn {
		t.Fatalf("logged %q at %v, want envx.secret.file_reachable once at WARN", rec.msgs, rec.levels)
	}
	if want := map[string]string{"key": "ENVX_PF", "file_key": "ENVX_PF_FILE", "reason": reason}; !maps.Equal(rec.attrs[0], want) {
		t.Errorf("attrs = %v, want %v", rec.attrs[0], want)
	}
}

// TestSecret_refuses_a_final_symlink pins the no-follow open: a symbolic link
// at KEY_FILE's final component is ErrSecretFileUnreadable with a fixed
// reason and the zero Secret, while a link in a folder above the file
// resolves.
func TestSecret_refuses_a_final_symlink(t *testing.T) {
	dir := t.TempDir()
	target := writeSecretFile(t, dir, "target", privateCanary+"\n")
	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	unsetEnv(t, "ENVX_PF")
	t.Run("a link at the file", func(t *testing.T) {
		t.Setenv("ENVX_PF_FILE", filepath.Join(dir, "link"))
		rec := captureWarns(t)
		v, err := Secret(K("ENVX_PF"))
		assertSecretErr(t, err, ErrSecretFileUnreadable)
		if want := "secret ENVX_PF from ENVX_PF_FILE: secret file could not be read: a symbolic link; point ENVX_PF_FILE at the file itself"; err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
		if !v.IsZero() || len(rec.msgs) != 0 {
			t.Errorf("Secret() = %q with records %q, want the zero Secret and no record", v.Reveal(), rec.msgs)
		}
		assertPermittedErrorTree(t, err)
		assertErrorOmits(t, err, dir)
		assertErrorOmits(t, err, privateCanary)
	})
	t.Run("a link above the file", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "above")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_PF_FILE", filepath.Join(link, "target"))
		if v, err := Secret(K("ENVX_PF")); err != nil || v.Reveal() != privateCanary {
			t.Errorf("Secret() = (%q, %v), want (%q, nil)", v.Reveal(), err, privateCanary)
		}
	})
}

// TestSecret_refuses_a_Kubernetes_secret_volume_key shows the layout the
// kubelet's AtomicWriter writes (https://github.com/kubernetes/kubernetes/blob/master/pkg/volume/util/atomic_writer.go):
// each key is a symlink through ..data to a timestamped directory. The key is
// refused, and the regular file a subPath mount or an init copy gives is
// read.
func TestSecret_refuses_a_Kubernetes_secret_volume_key(t *testing.T) {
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
	t.Setenv("ENVX_PF_FILE", filepath.Join(dir, "token"))
	if _, err := Secret(K("ENVX_PF")); err == nil || !strings.HasSuffix(err.Error(), ": a symbolic link; point ENVX_PF_FILE at the file itself") {
		t.Errorf("Secret() of the key's link: err = %v, want the symbolic link refusal", err)
	}
	t.Setenv("ENVX_PF_FILE", file)
	if v, err := Secret(K("ENVX_PF")); err != nil || v.Reveal() != privateCanary {
		t.Errorf("Secret() of the regular file = (%q, %v), want (%q, nil)", v.Reveal(), err, privateCanary)
	}
}

// TestSecret_warns_on_a_file_that_is_not_private pins the default: a file the
// app's user owns at 0600 is read with no record, and one other users can
// reach, or another user owns, is read with one envx.secret.file_reachable
// warning whose reason is fixed text.
func TestSecret_warns_on_a_file_that_is_not_private(t *testing.T) {
	unsetEnv(t, "ENVX_PF")
	for _, tc := range []struct {
		name   string
		file   func(*testing.T) string
		reason string
	}{
		{name: "0600, the app's own", file: func(t *testing.T) string { return reachableFile(t, 0o600) }},
		{name: "0644", file: func(t *testing.T) string { return reachableFile(t, 0o644) }, reason: "file reachable by owning group, everyone"},
		{name: "0640", file: func(t *testing.T) string { return reachableFile(t, 0o640) }, reason: "file reachable by owning group"},
		{name: "owned by another user", file: foreignFile, reason: "owned by another user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.file(t)
			t.Setenv("ENVX_PF_FILE", p)
			rec := captureWarns(t)
			v, err := Secret(K("ENVX_PF"))
			if tc.reason == "" {
				if len(rec.msgs) != 0 {
					t.Errorf("logged %q, want no record", rec.msgs)
				}
			} else {
				wantReachable(t, rec, tc.reason)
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
// refusal: ErrSecretFileNotPrivate with the reason and the zero Secret, with
// no record, through every call that takes options; a private file passes.
func TestOwnerOnlyFile_refuses_a_file_that_is_not_private(t *testing.T) {
	unsetEnv(t, "ENVX_PF")
	for _, tc := range []struct {
		name   string
		file   func(*testing.T) string
		reason string
	}{
		{name: "0600, the app's own", file: func(t *testing.T) string { return reachableFile(t, 0o600) }},
		{name: "0644", file: func(t *testing.T) string { return reachableFile(t, 0o644) }, reason: "file reachable by owning group, everyone"},
		{name: "owned by another user", file: foreignFile, reason: "owned by another user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.file(t)
			t.Setenv("ENVX_PF_FILE", p)
			for call, get := range ownerOnlyCalls(Source{}) {
				t.Run(call, func(t *testing.T) {
					rec := captureWarns(t)
					v, err := get(K("ENVX_PF"))
					if len(rec.msgs) != 0 {
						t.Errorf("logged %q, want no record", rec.msgs)
					}
					if tc.reason == "" {
						if err != nil || v.Reveal() != privateCanary {
							t.Errorf("%s = (%q, %v), want (%q, nil)", call, v.Reveal(), err, privateCanary)
						}
						return
					}
					assertSecretErr(t, err, ErrSecretFileNotPrivate)
					want := "secret from ENVX_PF_FILE: secret file is not private (" + tc.reason + "); make the file owned and readable by the app's user alone"
					if err == nil || err.Error() != want {
						t.Errorf("%s err = %v, want %q", call, err, want)
					}
					if !v.IsZero() {
						t.Errorf("%s returned %q with the error, want the zero Secret", call, v.Reveal())
					}
					assertPermittedErrorTree(t, err)
					for _, s := range []string{p, privateCanary, "65534", "uid"} {
						assertErrorOmits(t, err, s)
					}
				})
			}
		})
	}
}

// TestSecret_an_injected_file_has_an_unproven_reach pins an injected opener's
// fs.File that is not an *os.File: the default reads it with one "reach
// unproven" warning, and OwnerOnlyFile refuses it before its Read runs. An
// *os.File it returns gets the real check.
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
	t.Run("an *os.File is checked as the default opener's", func(t *testing.T) {
		p := reachableFile(t, 0o644)
		open := func(name string) (fs.File, error) { return os.Open(name) }
		rec := captureWarns(t)
		src := Source{Lookup: mapLookup(map[string]string{"ENVX_PF_FILE": p}), Open: open}
		if v, err := src.Secret(K("ENVX_PF")); err != nil || v.Reveal() != privateCanary {
			t.Errorf("Secret() = (%q, %v), want (%q, nil)", v.Reveal(), err, privateCanary)
		}
		wantReachable(t, rec, "file reachable by owning group, everyone")
	})
	t.Run("OwnerOnlyFile", func(t *testing.T) {
		o := newOpener(t, false)
		for call, get := range ownerOnlyCalls(Source{Lookup: env, Open: o.Open}) {
			t.Run(call, func(t *testing.T) {
				_, err := get(K("ENVX_PF"))
				assertSecretErr(t, err, ErrSecretFileNotPrivate)
				if want := "secret from ENVX_PF_FILE: secret file is not private (reach unproven); make the file owned and readable by the app's user alone"; err == nil || err.Error() != want {
					t.Errorf("%s err = %v, want %q", call, err, want)
				}
			})
		}
		if o.closes != len(o.names) {
			t.Errorf("opened %d files and closed %d, want each closed", len(o.names), o.closes)
		}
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
