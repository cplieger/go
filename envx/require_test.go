package envx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/masked"
)

func TestRequire(t *testing.T) {
	t.Run("set returns value", func(t *testing.T) {
		t.Setenv("ENVX_TEST_REQ", "v")
		got, err := Require(K("ENVX_TEST_REQ"))
		if err != nil || got != "v" {
			t.Errorf("Require() = (%q, %v), want (v, nil)", got, err)
		}
	})
	t.Run("unset returns MissingError", func(t *testing.T) {
		_, err := Require(K("ENVX_TEST_REQ_UNSET"))
		me, ok := errors.AsType[*MissingError](err)
		if !ok {
			t.Fatalf("Require() error = %v, want *MissingError", err)
		}
		if me.Key != K("ENVX_TEST_REQ_UNSET") {
			t.Errorf("MissingError.Key = %q", me.Key)
		}
		if !strings.Contains(me.Error(), "ENVX_TEST_REQ_UNSET") {
			t.Errorf("Error() = %q, should name the key", me.Error())
		}
	})
	t.Run("empty returns MissingError", func(t *testing.T) {
		t.Setenv("ENVX_TEST_REQ", "")
		if _, err := Require(K("ENVX_TEST_REQ")); err == nil {
			t.Error("Require() on empty = nil error, want *MissingError")
		}
	})
}

func TestSecret(t *testing.T) {
	// Each subtest sets or removes the companion variable, so an inherited one
	// cannot select a real file whose content a failure would print. This one
	// selects a file no subtest expects, so a subtest that leaves it fails.
	conflict := writeSecretFile(t, t.TempDir(), "conflict", "conflicting\n")
	t.Setenv("ENVX_TEST_SEC_FILE", conflict)
	t.Setenv("ENVX_TEST_SEC_UNSET_FILE", conflict)
	t.Run("plain env value", func(t *testing.T) {
		t.Setenv("ENVX_TEST_SEC", "s3cret")
		unsetEnv(t, "ENVX_TEST_SEC_FILE")
		got, err := Secret(K("ENVX_TEST_SEC"))
		if err != nil || !got.Equal(masked.NewSecret("s3cret")) {
			t.Errorf("Secret() = (%d bytes, %v), want (s3cret, nil)", len(got.Reveal()), err)
		}
	})
	t.Run("unset returns MissingError", func(t *testing.T) {
		unsetEnv(t, "ENVX_TEST_SEC_UNSET")
		unsetEnv(t, "ENVX_TEST_SEC_UNSET_FILE")
		_, err := Secret(K("ENVX_TEST_SEC_UNSET"))
		if _, ok := errors.AsType[*MissingError](err); !ok {
			t.Fatalf("Secret() error = %v, want *MissingError", err)
		}
	})
	t.Run("file variant wins over plain", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(p, []byte("from-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_TEST_SEC", "from-env")
		t.Setenv("ENVX_TEST_SEC_FILE", p)
		got, err := Secret(K("ENVX_TEST_SEC"))
		if err != nil || got.Reveal() != "from-file" {
			t.Errorf("Secret() = (%q, %v), want the file content minus its line ending", got.Reveal(), err)
		}
	})
	t.Run("missing file is an error naming KEY_FILE, never its path", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "canary-nope")
		t.Setenv("ENVX_TEST_SEC_FILE", p)
		_, err := Secret(K("ENVX_TEST_SEC"))
		if err == nil {
			t.Fatal("Secret() = nil error for missing file")
		}
		if !strings.Contains(err.Error(), "ENVX_TEST_SEC_FILE") {
			t.Errorf("error should name ENVX_TEST_SEC_FILE: %v", err)
		}
		assertErrorOmits(t, err, "canary-nope")
	})
	t.Run("empty file is an error", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "empty")
		if err := os.WriteFile(p, []byte("  \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_TEST_SEC_FILE", p)
		if _, err := Secret(K("ENVX_TEST_SEC")); err == nil {
			t.Error("Secret() = nil error for whitespace-only file")
		}
	})
	t.Run("traversal path rejected", func(t *testing.T) {
		t.Setenv("ENVX_TEST_SEC_FILE", "/run/secrets/../../etc/passwd")
		if _, err := Secret(K("ENVX_TEST_SEC")); err == nil {
			t.Error("Secret() = nil error for traversal path")
		}
	})
	t.Run("oversized file rejected", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "big")
		if err := os.WriteFile(p, make([]byte, MaxSecretFileBytes+1), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_TEST_SEC_FILE", p)
		_, err := Secret(K("ENVX_TEST_SEC"))
		if err == nil {
			t.Fatal("Secret() = nil error for oversized file")
		}
		if !strings.Contains(err.Error(), "exceeds") {
			t.Errorf("error should mention the size bound: %v", err)
		}
	})
	t.Run("an empty file's error carries neither the value nor the path", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "canary-empty")
		if err := os.WriteFile(p, []byte(""), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_TEST_SEC", "canary-value")
		t.Setenv("ENVX_TEST_SEC_FILE", p)
		_, err := Secret(K("ENVX_TEST_SEC"))
		assertErrorOmits(t, err, "canary-")
	})
}

// TestSecret_file_exactly_at_the_size_limit_is_read_whole pins the size gate at
// its boundary. The ceiling exists to refuse a runaway regular file such as a
// log (a device is refused before any read, as not a regular file), so
// a real secret whose length lands exactly on it is content rather than an
// overrun, and a gate that refused it would reject the largest file the limit
// was written to allow. Both gates see that same length (the pre-read stat and
// the post-read re-check that catches a file growing underneath the read), so
// the value arriving whole is what says neither one is off by a byte.
func TestSecret_file_exactly_at_the_size_limit_is_read_whole(t *testing.T) {
	p := filepath.Join(t.TempDir(), "atlimit")
	secret := strings.Repeat("s", MaxSecretFileBytes)
	if err := os.WriteFile(p, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVX_TEST_SEC", "from-env")
	t.Setenv("ENVX_TEST_SEC_FILE", p)

	got, err := Secret(K("ENVX_TEST_SEC"))
	if err != nil {
		t.Fatalf("Secret() for a %d byte file = %v, want the content: the limit is a ceiling, not an exclusive bound", MaxSecretFileBytes, err)
	}
	if len(got.Reveal()) != MaxSecretFileBytes {
		t.Errorf("Secret() returned %d bytes, want %d", len(got.Reveal()), MaxSecretFileBytes)
	}
	if got.Reveal() != secret {
		t.Errorf("Secret() returned %d bytes differing from the file content, want it read whole and unaltered", len(got.Reveal()))
	}
}

// TestSecret_failure_classes_are_nameable pins the reason the class sentinels exist: a
// caller must be able to say WHY a secret file was unusable without matching this
// package's error text. Each case also pins the message the class rides alongside, and
// that the classes do not overlap.
func TestSecret_failure_classes_are_nameable(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, make([]byte, MaxSecretFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	blank := filepath.Join(dir, "blank")
	if err := os.WriteFile(blank, []byte(" \n\t"), 0o600); err != nil {
		t.Fatal(err)
	}
	unclean := "/run/secrets/../token"

	for name, tc := range map[string]struct {
		path string
		want error
		text string // must survive verbatim inside the message
	}{
		"an unclean path is a policy rejection": {
			path: unclean,
			want: ErrSecretFilePathRejected,
			text: `secret file path rejected (must be clean and contain no ".." path component)`,
		},
		"an oversized file is its own class": {
			path: big,
			want: ErrSecretFileTooLarge,
			text: fmt.Sprintf("secret file exceeds the %d byte limit", MaxSecretFileBytes),
		},
		"blank content keeps its own sentinel": {
			path: blank,
			want: ErrBlankSecret,
		},
		"an absent file is an OS failure": {
			path: filepath.Join(dir, "nope"),
			want: ErrSecretFileUnreadable,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENVX_TEST_SEC", "from-env")
			t.Setenv("ENVX_TEST_SEC_FILE", tc.path)

			v, err := Secret(K("ENVX_TEST_SEC"))
			if err == nil {
				t.Fatalf("Secret() = %q, nil; want an error", v)
			}
			assertSecretErr(t, err, tc.want)
			if tc.text != "" && !strings.Contains(err.Error(), tc.text) {
				t.Errorf("Secret() = %q, want it to still contain %q verbatim", err, tc.text)
			}
		})
	}
}

// TestSecret_secret_file_path_rule pins both halves of the KEY_FILE path rule,
// !IsCanonical(path) || HasDotDot(path), judged as written. A Clean path whose dots
// all sit inside component names traverses nowhere, so it is accepted; that half is
// asserted by reading the secret, not by the absence of a rejection. The refused half
// is asserted by shape: any ".." component, and any unclean spelling whether or not
// it traverses.
func TestSecret_secret_file_path_rule(t *testing.T) {
	dir := t.TempDir()
	// The canonical spelling of a real, readable secret file whose NAME carries two
	// dots, plus a subdirectory to spell a traversal through. Both exist before any
	// case runs, so every refusal below is the rule's and never the filesystem's.
	realFile := filepath.Join(dir, "key..v2")
	if err := os.WriteFile(realFile, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("two dots inside a name is an ordinary file and is read", func(t *testing.T) {
		assertDottedNamesAreRead(t, dir, "key..v2", "..v2", "...v2", "a...b")
	})

	t.Run("a directory whose name begins with two dots is traversed into normally", func(t *testing.T) {
		sub := filepath.Join(dir, "..extras")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(sub, "token")
		if err := os.WriteFile(p, []byte("s3cret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_TEST_PATHRULE_FILE", p)
		got, err := Secret(K("ENVX_TEST_PATHRULE"))
		if err != nil {
			t.Fatalf("Secret() = %v, want the file read: %q is a directory name, not a traversal", err, "..extras")
		}
		if got.Reveal() != "s3cret" {
			t.Errorf("Secret() = %q, want s3cret", got.Reveal())
		}
	})

	// Two shapes are refused: a ".." COMPONENT, and an unclean spelling whether or not
	// it traverses. The last four resolve to realFile, so they pin that the rule judges
	// the spelling and not the destination, and that a refused pointer never falls
	// through to the plain KEY.
	for name, path := range map[string]string{
		"the traversal itself":                       "..",
		"a leading traversal":                        "../token",
		"an interior traversal":                      "/run/secrets/../token",
		"a traversal Clean would normalize away":     "/run/secrets/../../etc/shadow",
		"a relative traversal leaving its own tree":  "a/../../b",
		"a relative path spelled with a leading dot": "./token",
		"a traversal that resolves to the real file": filepath.Join(dir, "sub") + "/../key..v2",
		`a "." component before the real file`:       dir + "/./key..v2",
		"a doubled separator before the real file":   dir + "//key..v2",
		"a trailing separator on the real file":      realFile + "/",
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			t.Setenv("ENVX_TEST_PATHRULE", "from-env")
			t.Setenv("ENVX_TEST_PATHRULE_FILE", path)
			v, err := Secret(K("ENVX_TEST_PATHRULE"))
			if err == nil {
				t.Fatalf("Secret() = %q, nil for %q; want the path rule to refuse it", v, path)
			}
			if !errors.Is(err, ErrSecretFilePathRejected) {
				t.Errorf("Secret() = %v for %q, want errors.Is ErrSecretFilePathRejected (refused by the rule, not by the filesystem)", err, path)
			}
			if !v.IsZero() {
				t.Errorf("value = %q for a refused path, want empty: a broken pointer never falls through to KEY", v)
			}
		})
	}
}

// assertDottedNamesAreRead writes each name under dir as a secret file and
// requires Secret to accept its path and return the content.
func assertDottedNamesAreRead(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("s3cret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ENVX_TEST_PATHRULE_FILE", p)
		got, err := Secret(K("ENVX_TEST_PATHRULE"))
		if err != nil {
			t.Errorf("Secret() for %q = %v; %q is an ordinary filename, not a traversal", name, err, name)
			continue
		}
		if got.Reveal() != "s3cret" {
			t.Errorf("Secret() for %q = %q, want s3cret", name, got.Reveal())
		}
	}
}

// TestSecret_stream_longer_than_its_stat_size is the grew-during-read class: a regular
// file under the limit at Stat that a writer grows past it before the read. The size
// gate passes, and the bounded read then returns more than the limit, exactly the
// silent-truncation case the post-read length check exists to refuse. The hook stands in
// for the concurrent writer, so the window is hit every run. Not parallel: it sets the
// package hook.
func TestSecret_stream_longer_than_its_stat_size(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("small"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretStatHook = func() {
		if err := os.WriteFile(path, make([]byte, MaxSecretFileBytes+1), 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { secretStatHook = nil })
	t.Setenv("ENVX_TEST_SEC", "from-env")
	t.Setenv("ENVX_TEST_SEC_FILE", path)

	v, err := Secret(K("ENVX_TEST_SEC"))
	if err == nil {
		t.Fatalf("Secret() = %q, nil; want the size-limit refusal rather than truncated content", v)
	}
	if !errors.Is(err, ErrSecretFileGrew) {
		t.Errorf("Secret() = %v, want errors.Is ErrSecretFileGrew", err)
	}
	if !v.IsZero() {
		t.Errorf("value = %q, want empty", v)
	}
	if want := fmt.Sprintf("secret file grew past the %d byte limit during read", MaxSecretFileBytes); !strings.Contains(err.Error(), want) {
		t.Errorf("Secret() = %q, want it to still contain %q verbatim", err, want)
	}
}

// TestSecret_non_regular_file_is_refused_at_once pins that KEY_FILE naming a
// FIFO, a directory or a device is refused as unreadable without blocking: a
// FIFO with no writer would otherwise hang the open forever.
func TestSecret_non_regular_file_is_refused_at_once(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe")
	paths := map[string]string{"directory": dir}
	made, err := mkfifoForTest(fifo)
	if err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if made {
		paths["FIFO with no writer"] = fifo
	}
	if _, err := os.Stat("/dev/null"); err == nil {
		paths["device"] = "/dev/null"
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENVX_TEST_SEC", "from-env")
			t.Setenv("ENVX_TEST_SEC_FILE", path)
			done := make(chan error, 1)
			go func() { _, err := Secret(K("ENVX_TEST_SEC")); done <- err }()
			select {
			case err := <-done:
				if !errors.Is(err, ErrSecretFileUnreadable) {
					t.Errorf("Secret(%s) = %v, want ErrSecretFileUnreadable", name, err)
				}
				if err != nil && !strings.Contains(err.Error(), "not a regular file") {
					t.Errorf("Secret(%s) = %v, want the not-a-regular-file reason", name, err)
				}
				if err != nil && strings.Contains(err.Error(), path) {
					t.Errorf("Secret(%s) = %v, want the message to omit %s", name, err, path)
				}
				if _, ok := errors.AsType[*fs.PathError](err); ok {
					t.Errorf("Secret(%s) = %v, want no *fs.PathError reachable: its Path is KEY_FILE's value", name, err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("Secret(%s) blocked", name)
			}
		})
	}
}

// TestSecret_follows_a_Kubernetes_secret_volume shows the layout the kubelet's
// AtomicWriter writes (https://github.com/kubernetes/kubernetes/blob/master/pkg/volume/util/atomic_writer.go):
// each key is a symlink through ..data to a timestamped directory, and an
// update swaps ..data with a rename, or on Windows a new link. Secret follows the links, judges
// "..data" as a name rather than a traversal, and reads the file again on
// every call, so the swap is seen at the next call.
func TestSecret_follows_a_Kubernetes_secret_volume(t *testing.T) {
	dir := t.TempDir()
	publish := func(stamp, content string) {
		t.Helper()
		if err := os.Mkdir(filepath.Join(dir, stamp), 0o700); err != nil {
			t.Fatal(err)
		}
		writeSecretFile(t, filepath.Join(dir, stamp), "token", content)
		link := filepath.Join(dir, "..data")
		if runtime.GOOS == "windows" {
			// MoveFileEx refuses to replace a directory, a directory link
			// included (https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-movefileexw),
			// so the swap is a remove and a new link between completed reads.
			if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if err := os.Symlink(stamp, link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			return
		}
		tmp := filepath.Join(dir, "..data_tmp")
		if err := os.Symlink(stamp, tmp); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := os.Rename(tmp, link); err != nil {
			t.Fatal(err)
		}
	}
	publish("..2026_12_01_10_00_00.000000001", "first\n")
	if err := os.Symlink(filepath.Join("..data", "token"), filepath.Join(dir, "token")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, p := range []string{filepath.Join(dir, "token"), filepath.Join(dir, "..data", "token")} {
		t.Run("through "+filepath.Base(filepath.Dir(p)), func(t *testing.T) {
			t.Setenv("ENVX_TEST_SEC", "from-env")
			t.Setenv("ENVX_TEST_SEC_FILE", p)
			if v, err := Secret(K("ENVX_TEST_SEC")); err != nil || v.Reveal() != "first" {
				t.Errorf("Secret() = (%q, %v), want (first, nil)", v.Reveal(), err)
			}
		})
	}
	t.Run("an update is read at the next call", func(t *testing.T) {
		t.Setenv("ENVX_TEST_SEC_FILE", filepath.Join(dir, "token"))
		publish("..2026_12_01_11_00_00.000000002", "second\n")
		if v, err := Secret(K("ENVX_TEST_SEC")); err != nil || v.Reveal() != "second" {
			t.Errorf("Secret() after the swap = (%q, %v), want (second, nil)", v.Reveal(), err)
		}
	})
}

// TestSecret_relative_KEY_FILE_is_read_from_the_working_directory pins that a
// relative path is opened as written, so it resolves against the working
// directory as open(2) resolves any relative path.
func TestSecret_relative_KEY_FILE_is_read_from_the_working_directory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeSecretFile(t, dir, "token", "top\n")
	writeSecretFile(t, filepath.Join(dir, "secrets"), "token", "nested\n")
	t.Chdir(dir)
	for name, tc := range map[string]struct{ path, want string }{
		"a name":                   {path: "token", want: "top"},
		"a name in a subdirectory": {path: filepath.Join("secrets", "token"), want: "nested"},
	} {
		path, want := tc.path, tc.want
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENVX_TEST_SEC_FILE", path)
			if v, err := Secret(K("ENVX_TEST_SEC")); err != nil || v.Reveal() != want {
				t.Errorf("Secret() = (%q, %v), want (%q, nil)", v.Reveal(), err, want)
			}
		})
	}
}

// TestSecret_file_content_is_returned_byte_for_byte pins that a binary secret,
// such as a raw key, keeps every byte but one trailing line ending: NUL and
// invalid UTF-8 are content, and NUL is neither White_Space nor
// Default_Ignorable_Code_Point, so it is not blank.
func TestSecret_file_content_is_returned_byte_for_byte(t *testing.T) {
	for name, tc := range map[string]struct{ content, want string }{
		"NUL bytes":         {content: "\x00raw\x00key\n", want: "\x00raw\x00key"},
		"invalid UTF-8":     {content: "\xff\xfe\xfd", want: "\xff\xfe\xfd"},
		"a lone NUL":        {content: "\x00", want: "\x00"},
		"every byte value":  {content: allBytes(), want: allBytes()},
		"a CR before bytes": {content: "\r\x01\n", want: "\r\x01"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENVX_TEST_SEC_FILE", writeSecretFile(t, t.TempDir(), "secret", tc.content))
			v, err := Secret(K("ENVX_TEST_SEC"))
			if err != nil || v.Reveal() != tc.want {
				t.Errorf("Secret() = (%q, %v), want (%q, nil)", v.Reveal(), err, tc.want)
			}
		})
	}
}

// allBytes is every byte value once, ending in 0xff so no line ending is cut.
func allBytes() string {
	b := make([]byte, 256)
	for i := range b {
		b[i] = byte(i)
	}
	return string(b)
}
