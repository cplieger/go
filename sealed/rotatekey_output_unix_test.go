//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/filesafe"
)

// docTable returns the cells of the first table under heading in
// docs/rotation.md, each row after the header and its rule, with every
// backtick dropped.
func docTable(t *testing.T, heading string) [][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("docs", "rotation.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "\n"+heading+"\n")
	if !ok {
		t.Fatalf("docs/rotation.md has no %q", heading)
	}
	var rows [][]string
	seen := false
	for line := range strings.SplitSeq(section, "\n") {
		if !strings.HasPrefix(line, "|") {
			if seen {
				break
			}
			continue
		}
		seen = true
		var cells []string
		for c := range strings.SplitSeq(strings.Trim(line, "|"), "|") {
			cells = append(cells, strings.ReplaceAll(strings.TrimSpace(c), "`", ""))
		}
		rows = append(rows, cells)
	}
	if len(rows) < 2 {
		t.Fatalf("docs/rotation.md %q has no table", heading)
	}
	return rows[2:]
}

// TestRotateKeyExitCodes checks docs/rotation.md's exit table: codes 0, 1,
// 2, 4 and 5, each one a run answers; and its fix table against every name
// and fix the command prints.
func TestRotateKeyExitCodes(t *testing.T) {
	var codes []string
	for _, row := range docTable(t, "## Exit codes") {
		codes = append(codes, row[0])
	}
	if want := []string{"0", "1", "2", "4", "5"}; !slices.Equal(codes, want) {
		t.Errorf("exit table codes = %v, want %v", codes, want)
	}
	runs := []struct {
		setup func(t *testing.T, path string) (*KeyFile, map[string]ResealHook, []string)
		name  string
		exit  int
	}{
		{name: "done", exit: 0, setup: func(t *testing.T, path string) (*KeyFile, map[string]ResealHook, []string) {
			f := createKeyFile(t, path)
			return f, map[string]ResealHook{"a": newAtRestHolder(t, f.Sealer(), "settings/a").hook()}, nil
		}},
		{name: "refused", exit: 1, setup: func(t *testing.T, path string) (*KeyFile, map[string]ResealHook, []string) {
			return openKeyless(t, path), map[string]ResealHook{"a": failing()}, nil
		}},
		{name: "usage", exit: 2, setup: func(t *testing.T, path string) (*KeyFile, map[string]ResealHook, []string) {
			return createKeyFile(t, path), map[string]ResealHook{"a": failing()}, []string{"now"}
		}},
		{name: "check failed", exit: 4, setup: func(t *testing.T, path string) (*KeyFile, map[string]ResealHook, []string) {
			f := createKeyFile(t, path)
			placeCopy(t, path, "before-"+fileIDs(t, path).Current, otherKeyFile(t))
			return f, map[string]ResealHook{"a": failing()}, nil
		}},
		{name: "did not finish", exit: 5, setup: func(t *testing.T, path string) (*KeyFile, map[string]ResealHook, []string) {
			return createKeyFile(t, path), map[string]ResealHook{"a": failing()}, nil
		}},
	}
	for _, r := range runs {
		t.Run(r.name, func(t *testing.T) {
			f, hooks, args := r.setup(t, filepath.Join(privateDir(t), "sealing.key"))
			if code, _, errOut := runRotate(t, f, hooks, args...); code != r.exit {
				t.Errorf("exit %d, stderr %q; want %d", code, errOut, r.exit)
			}
		})
	}
	t.Run("fix table", func(t *testing.T) {
		fixes := map[string]string{}
		for _, row := range docTable(t, "## What it prints") {
			if _, dup := fixes[row[0]]; dup {
				t.Errorf("fix table lists %s twice", row[0])
			}
			fixes[row[0]] = row[1]
		}
		for _, f := range rotateFixes {
			if got, ok := fixes[f.name]; !ok || got != f.fix {
				t.Errorf("fix table row %s = %q, %v; want %q", f.name, got, ok, f.fix)
			}
			delete(fixes, f.name)
		}
		_, errOut := stoppedRun(t)
		for _, name := range []string{"stopped", "I/O error"} {
			if want := "fix: " + fixes[name] + "\n"; !strings.HasSuffix(errOut, want) {
				t.Errorf("a stopped run's stderr %q does not end with the %s row's %q", errOut, name, want)
			}
			delete(fixes, name)
		}
		if len(fixes) != 0 {
			t.Errorf("fix table rows %v name nothing the command prints", fixes)
		}
	})
}

// stoppedRun runs a fresh rotation whose context ends once after-N is
// written, and returns the key file's ids after it and its stderr.
func stoppedRun(t *testing.T) (KeyIDs, string) {
	t.Helper()
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopOnce(t, stopSignal, cancel, func(n string, _ []byte) bool { return strings.HasPrefix(n, "after-") })
	var out, errOut bytes.Buffer
	if code := RunRotateKey(ctx, RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"a": failing()}}, nil, &out, &errOut); code != 5 {
		t.Fatalf("exit %d, stderr %q; want 5", code, errOut.String())
	}
	return fileIDs(t, path), errOut.String()
}

// rotatedAt is the time on the command's last stdout line.
var rotatedAt = regexp.MustCompile(`rotated at \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ;`)

// keysOf returns the keys, in hex, of the key file text.
func keysOf(text string) []string {
	var keys []string
	for line := range strings.SplitSeq(text, "\n") {
		if f := strings.Fields(line); len(f) == 3 {
			keys = append(keys, f[2])
		}
	}
	return keys
}

// TestRotateKeyOutputGolden pins stdout and stderr per case, with the old
// and new key ids written <C> and <N> and the rotation time <T>: neither
// stream holds a key, a sealed value, the key file's path or an error's
// text, and every reference is escaped.
func TestRotateKeyOutputGolden(t *testing.T) {
	const rotated = "rotated at <T>; retire after this plus the larger of the recorded and live ttl bounds\n"
	const resume = "run rotate-key again, which resumes where it stopped"
	const unknownFix = "fix: the key file changed outside rotate-key and admin retire-key: docs/rotation.md says how to decide which key file is right\n"
	stray := New(k3)
	type outcome struct {
		f       *KeyFile
		hooks   map[string]ResealHook
		args    []string
		secrets []string
		// newOnly names a one-key file's key <N>, as after a retire.
		newOnly bool
	}
	cases := []struct {
		setup              func(t *testing.T, path string) outcome
		name, out, errText string
		exit               int
	}{
		{
			name: "fresh",
			exit: 0,
			out: "case: fresh\ncopy before-<C>: holds <C>\ncopy after-<N>: holds <N>, <C>\n" +
				"hook a: re-sealed 1\nhook b: re-sealed 0\n" + rotated,
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				a := newAtRestHolder(t, f.Sealer(), "settings/a")
				b := newAtRestHolder(t, f.Sealer())
				return outcome{f: f, hooks: map[string]ResealHook{"a": a.hook(), "b": b.hook()}, secrets: []string{a.values["settings/a"]}}
			},
		},
		{
			name: "Rotate never landed",
			exit: 0,
			out: "case: Rotate never landed\ncopy before-<C>: holds <C>\ncopy after-<N>: holds <N>, <C>\n" +
				"hook a: re-sealed 1\n" + rotated,
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				c := fileIDs(t, path).Current
				placeCopy(t, path, "before-"+c, readFile(t, path))
				placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+c, "state rotating"))
				return outcome{f: f, hooks: map[string]ResealHook{"a": newAtRestHolder(t, f.Sealer(), "settings/a").hook()}}
			},
		},
		{
			name: "resumed after Rotate",
			exit: 0,
			out:  "case: resumed after Rotate\ncopy after-<N>: holds <N>, <C>\nhook a: re-sealed 1\n" + rotated,
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				h := newAtRestHolder(t, f.Sealer(), "settings/a")
				if code, _, _ := runRotate(t, f, map[string]ResealHook{"a": failing()}); code != 5 {
					t.Fatalf("first run: exit %d, want 5", code)
				}
				return outcome{f: reopen(t, f, path), hooks: map[string]ResealHook{"a": h.hook()}}
			},
		},
		{
			name: "check again",
			exit: 0,
			out:  "case: check again\nhook a: re-sealed 0\n" + rotated,
			setup: func(t *testing.T, path string) outcome {
				f, h := rotatedFile(t, path)
				return outcome{f: f, hooks: map[string]ResealHook{"a": h.hook()}, secrets: []string{h.values["settings/a"]}}
			},
		},
		{
			name: "copy taken",
			exit: 0,
			out:  "case: copy taken\ncopy after-<N>: holds <N>, <C>\n" + rotated,
			setup: func(t *testing.T, path string) outcome {
				f, h := rotatedFile(t, path)
				if err := os.Remove(filepath.Join(path+rotationSuffix, "after-"+fileIDs(t, path).Current)); err != nil {
					t.Fatal(err)
				}
				return outcome{f: f, hooks: map[string]ResealHook{"a": h.hook()}}
			},
		},
		{
			name: "adopted",
			exit: 0,
			out: "case: rotated outside rotate-key, adopted\ncopy before-<C>: holds <C>\n" +
				"copy after-<N>: holds <N>, <C>\nhook a: re-sealed 1\n" + rotated,
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				placeCopy(t, path, "before-"+fileIDs(t, path).Current, readFile(t, path))
				h := newAtRestHolder(t, f.Sealer(), "settings/a")
				if err := f.rotate(t.Context()); err != nil {
					t.Fatal(err)
				}
				return outcome{f: reopen(t, f, path), hooks: map[string]ResealHook{"a": h.hook()}}
			},
		},
		{
			name: "rotated outside rotate-key with no copy",
			exit: 1,
			errText: "rotate-key: ErrRotationUnknown\n  key file: current <N>, previous <C>\n" +
				"  no copy before-<C> holding <C> alone: place the copy of the key file taken before that rotation there\n" + unknownFix,
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				if err := f.rotate(t.Context()); err != nil {
					t.Fatal(err)
				}
				return outcome{f: reopen(t, f, path), hooks: map[string]ResealHook{"a": failing()}}
			},
		},
		{
			name: "rotated outside rotate-key over another before copy",
			exit: 1,
			errText: "rotate-key: ErrRotationUnknown\n  key file: current <N>, previous <C>\n" +
				"  copy before-<C> is present and does not hold <C> alone: move it aside, then place the copy of the key file taken before that rotation there\n" + unknownFix,
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				if err := f.rotate(t.Context()); err != nil {
					t.Fatal(err)
				}
				placeCopy(t, path, "before-"+fileIDs(t, path).Previous, readFile(t, path))
				return outcome{f: reopen(t, f, path), hooks: map[string]ResealHook{"a": failing()}}
			},
		},
		{
			name: "references escaped",
			exit: 1,
			out:  "case: fresh\n",
			errText: "rotate-key: ErrUnopenable\n" +
				"  hook a: \"settings/caf\\u00e9\"\n" +
				"  hook a: \"user/\\x1b[2J\\n\"\n" +
				"fix: start the app, clear each value named above, stop the app and run rotate-key again\n",
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				h := newAtRestHolder(t, f.Sealer())
				var secrets []string
				for _, ref := range []string{"settings/caf\u00e9", "user/\x1b[2J\n"} {
					v, err := stray.SealAtRest(holderPurpose, []byte(ref))
					if err != nil {
						t.Fatal(err)
					}
					h.values[ref] = v
					secrets = append(secrets, v)
				}
				return outcome{f: f, hooks: map[string]ResealHook{"a": h.hook()}, secrets: secrets}
			},
		},
		{
			name:    "Rotate answers ErrKeyFileChanged",
			exit:    1,
			out:     "case: fresh\ncopy before-<C>: holds <C>\n",
			errText: "rotate-key: ErrKeyFileChanged\n  the key file\nfix: decide which key file is right and restore it with the app stopped (docs/durability.md), then run rotate-key again\n",
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
					res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
					if err == nil && isRecord(name, data, "state rotating") {
						tmp := path + ".copy"
						if err := os.WriteFile(tmp, []byte(readFile(t, path)), 0o600); err != nil {
							t.Fatal(err)
						}
						if err := os.Rename(tmp, path); err != nil {
							t.Fatal(err)
						}
					}
					return res, err
				})
				return outcome{f: f, hooks: map[string]ResealHook{"a": newAtRestHolder(t, f.Sealer(), "settings/a").hook()}}
			},
		},
		{
			name:    "a hook's Reseal error",
			exit:    5,
			out:     "case: fresh\ncopy before-<C>: holds <C>\ncopy after-<N>: holds <N>, <C>\n",
			errText: "rotate-key: hook failed\n  hook a: Reseal answered an error\nfix: fix the hook named above, then run rotate-key again, which resumes\n",
			setup: func(t *testing.T, path string) outcome {
				return outcome{f: createKeyFile(t, path), hooks: map[string]ResealHook{"a": failing()}}
			},
		},
		{
			name:    "a hook's Pending error",
			exit:    4,
			out:     "case: fresh\n",
			errText: "rotate-key: hook failed\n  hook a: Pending answered an error\nfix: fix the hook named above, then run rotate-key again, which resumes\n",
			setup: func(t *testing.T, path string) outcome {
				hook := failing()
				hook.Pending = func(context.Context, ResealInput) (ResealPending, error) {
					return ResealPending{}, errors.New("marker-7d1c " + path)
				}
				return outcome{f: createKeyFile(t, path), hooks: map[string]ResealHook{"a": hook}}
			},
		},
		{
			name:    "an argument",
			exit:    2,
			errText: "rotate-key: ErrMisuse\n  rotate-key takes no argument\nfix: run rotate-key with no argument. A wiring fault above is the mounting program's to fix\n",
			setup: func(t *testing.T, path string) outcome {
				return outcome{f: createKeyFile(t, path), hooks: map[string]ResealHook{"a": failing()}, args: []string{path}}
			},
		},
		{
			name: "a bad hook name",
			exit: 2,
			errText: "rotate-key: ErrMisuse\n  hook name \"a\\x1b\" is not 1 to 257 bytes of a-z, 0-9 and \"._/-\"\n" +
				"fix: run rotate-key with no argument. A wiring fault above is the mounting program's to fix\n",
			setup: func(t *testing.T, path string) outcome {
				return outcome{f: createKeyFile(t, path), hooks: map[string]ResealHook{"a\x1b": failing()}}
			},
		},
		{
			name:    "no key",
			exit:    1,
			errText: "rotate-key: ErrNoKey\nfix: nothing to rotate: the app's first start creates the key\n",
			setup: func(t *testing.T, path string) outcome {
				return outcome{f: openKeyless(t, path), hooks: map[string]ResealHook{"a": failing()}}
			},
		},
		{
			name:    "retire unfinished",
			exit:    1,
			errText: "rotate-key: ErrRetireUnfinished\n  copy retired-<N>: missing\nfix: run the app's admin retire-key again, which takes the missing copy\n",
			setup: func(t *testing.T, path string) outcome {
				f, h := rotatedFile(t, path)
				if err := f.retire(t.Context()); err != nil {
					t.Fatal(err)
				}
				return outcome{f: f, hooks: map[string]ResealHook{"a": h.hook()}, newOnly: true}
			},
		},
		{
			name: "record not readable",
			exit: 1,
			errText: "rotate-key: ErrRotationUnknown\n  key file: current <C>\n  record: not readable\n" +
				"fix: the key file changed outside rotate-key and admin retire-key: docs/rotation.md says how to decide which key file is right\n",
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				placeCopy(t, path, recordName, "sealed rotation 2\n")
				return outcome{f: f, hooks: map[string]ResealHook{"a": failing()}}
			},
		},
		{
			name:    "a copy lost after Rotate",
			exit:    5,
			out:     "case: resumed after Rotate\ncopy after-<N>: holds <N>, <C>\n",
			errText: "rotate-key: ErrCopyMismatch\n  copy before-<C>\nfix: put back the copy named above from its off-host copy, or move aside one that holds other key IDs, then run rotate-key again\n",
			setup: func(t *testing.T, path string) outcome {
				f := createKeyFile(t, path)
				if code, _, _ := runRotate(t, f, map[string]ResealHook{"a": failing()}); code != 5 {
					t.Fatalf("first run: exit %d, want 5", code)
				}
				if err := os.Remove(filepath.Join(path+rotationSuffix, "before-"+fileIDs(t, path).Previous)); err != nil {
					t.Fatal(err)
				}
				return outcome{f: reopen(t, f, path), hooks: map[string]ResealHook{"a": failing()}}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			o := c.setup(t, path)
			var before KeyIDs
			keyText := ""
			if _, err := os.Lstat(path); err == nil {
				before, keyText = fileIDs(t, path), readFile(t, path)
			}
			code, out, errOut := runRotate(t, o.f, o.hooks, o.args...)
			if code != c.exit {
				t.Errorf("exit %d, want %d", code, c.exit)
			}
			after := before
			if keyText != "" {
				after, keyText = fileIDs(t, path), keyText+readFile(t, path)
			}
			checkClean(t, out+errOut, path, append(o.secrets, keysOf(keyText)...))
			var names []string
			switch {
			case before.Current == "":
			case before.Previous != "":
				names = []string{before.Previous, "<C>", before.Current, "<N>"}
			case after.Current != before.Current:
				names = []string{before.Current, "<C>", after.Current, "<N>"}
			case o.newOnly:
				names = []string{before.Current, "<N>"}
			default:
				names = []string{before.Current, "<C>"}
			}
			norm := func(s string) string {
				s = rotatedAt.ReplaceAllString(s, "rotated at <T>;")
				return strings.NewReplacer(names...).Replace(s)
			}
			if got := norm(out); got != c.out {
				t.Errorf("stdout = %q\nwant     %q", got, c.out)
			}
			if got := norm(errOut); got != c.errText {
				t.Errorf("stderr = %q\nwant     %q", got, c.errText)
			}
		})
	}
	t.Run("stopped", func(t *testing.T) {
		ids, errOut := stoppedRun(t)
		want := "rotate-key: stopped\n  copy after-" + ids.Current + "\nfix: " + resume + "\n"
		if errOut != want {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
	})
}

// checkClean checks that out holds none of secrets, no part of the key
// file's path, no control byte but newlines and no hook error's marker.
func checkClean(t *testing.T, out, path string, secrets []string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(out, s) {
			t.Errorf("output %q holds a key or sealed value %q", out, s)
		}
	}
	if strings.Contains(out, filepath.Dir(path)) || strings.Contains(out, "sealing.key") {
		t.Errorf("output %q holds the key file's path", out)
	}
	if strings.Contains(out, "marker-7d1c") {
		t.Errorf("output %q holds a hook error's text", out)
	}
	for _, r := range out {
		if r != '\n' && (r < 0x20 || r > 0x7e) {
			t.Errorf("output %q holds the byte %q", out, r)
			break
		}
	}
}
