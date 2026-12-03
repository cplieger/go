//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	archivePurpose Purpose = "test/archive-secret"
	archiveLabel   Label   = "test/archive-manifest"
)

// archive is an app's export: stored values, their payloads, and a manifest
// tag over the values under the key current at the export.
type archive struct {
	values, payloads []string
	keyID            string
	tag              []byte
}

func exportArchive(t *testing.T, s *Sealer, values, payloads []string) archive {
	t.Helper()
	id, tag, err := s.MAC(archiveLabel, manifest(values))
	if err != nil {
		t.Fatalf("MAC: %v", err)
	}
	return archive{values: values, payloads: payloads, keyID: id, tag: tag}
}

func manifest(values []string) []byte { return []byte(strings.Join(values, "\n")) }

func sealStored(t *testing.T, s *Sealer, payload string) string {
	t.Helper()
	v, err := s.SealAtRest(archivePurpose, []byte(payload))
	if err != nil {
		t.Fatalf("SealAtRest: %v", err)
	}
	return v
}

// backupKeyFile copies the key file at path into a new private directory
// and returns the copy's path.
func backupKeyFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the key file: %v", err)
	}
	return writeKeyFile(t, privateDir(t), string(b), 0o600)
}

// openArchive answers the first refusal of a's manifest tag or values under
// s, and nil when the tag verifies and every value opens to its payload.
func openArchive(t *testing.T, s *Sealer, a archive) error {
	t.Helper()
	if _, err := s.VerifyMAC(archiveLabel, manifest(a.values), a.keyID, a.tag); err != nil {
		return err
	}
	for i, v := range a.values {
		got, _, err := s.OpenAtRest(archivePurpose, v)
		if err != nil {
			return err
		}
		if string(got) != a.payloads[i] {
			t.Errorf("value %d opens to %q, want %q", i, got, a.payloads[i])
		}
	}
	return nil
}

// TestBackupCopies pins docs/durability.md "Backup and restore": a value opens
// with a key-file copy that holds the key that sealed it, and a tag verifies
// with one that holds the key its id names, as a Tink keyset decrypts only
// under its own keys (https://developers.google.com/tink/design/keysets).
// So after Retire, an archive under the previous key opens only with a copy
// made before it, and one sealed across a rotation only with a copy made
// between Rotate and Retire, which a Retire run before that copy loses.
func TestBackupCopies(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	live := createKeyFile(t, path)
	s := live.Sealer()

	first := sealStored(t, s, "first token")
	early := exportArchive(t, s, []string{first}, []string{"first token"})
	afterCreate := backupKeyFile(t, path)

	if err := live.Rotate(t.Context()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	afterRotate := backupKeyFile(t, path)
	second := sealStored(t, s, "second token")
	mixed := exportArchive(t, s, []string{first, second}, []string{"first token", "second token"})
	resealed := sealStored(t, s, "first token")
	current := exportArchive(t, s, []string{resealed, second}, []string{"first token", "second token"})

	if err := live.Retire(t.Context()); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	afterRetire := backupKeyFile(t, path)

	copies := []struct {
		name, path string
		opens      map[string]bool
	}{
		{"the copy after Create", afterCreate, map[string]bool{"early": true}},
		{"the copy after Rotate", afterRotate, map[string]bool{"early": true, "mixed": true, "current": true}},
		{"the copy after Retire", afterRetire, map[string]bool{"current": true}},
	}
	archives := []struct {
		name string
		a    archive
	}{{"early", early}, {"mixed", mixed}, {"current", current}}

	check := func(t *testing.T, s *Sealer, opens map[string]bool) {
		t.Helper()
		for _, a := range archives {
			err := openArchive(t, s, a.a)
			switch {
			case opens[a.name] && err != nil:
				t.Errorf("the %s archive: %v; want it to open", a.name, err)
			case !opens[a.name] && !errors.Is(err, ErrInvalid):
				t.Errorf("the %s archive: %v; want ErrInvalid", a.name, err)
			}
		}
	}
	t.Run("the live key file after Retire", func(t *testing.T) {
		check(t, s, map[string]bool{"current": true})
	})
	for _, c := range copies {
		t.Run(c.name, func(t *testing.T) {
			f := openKeyFile(t, c.path)
			check(t, f.Sealer(), c.opens)
		})
	}
	// The same steps with the copy after Rotate missed: an archive exported
	// between Rotate and Retire then opens with no copy, since only the
	// two-key file held both keys its values and tag need.
	t.Run("a Retire before the copy after Rotate", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		live := createKeyFile(t, path)
		s := live.Sealer()
		first := sealStored(t, s, "first token")
		afterCreate := backupKeyFile(t, path)
		if err := live.Rotate(t.Context()); err != nil {
			t.Fatalf("Rotate: %v", err)
		}
		second := sealStored(t, s, "second token")
		mixed := exportArchive(t, s, []string{first, second}, []string{"first token", "second token"})
		if err := live.Retire(t.Context()); err != nil {
			t.Fatalf("Retire: %v", err)
		}
		for _, copyPath := range []string{afterCreate, backupKeyFile(t, path)} {
			if err := openArchive(t, openKeyFile(t, copyPath).Sealer(), mixed); !errors.Is(err, ErrInvalid) {
				t.Errorf("the mixed archive with %s: %v; want ErrInvalid", copyPath, err)
			}
		}
	})
}

// TestRestorePrefix pins why docs/durability.md's restore checks both ids
// before the copy goes into place: a two-key file cut after its current
// line's line feed is itself a valid one-key file (docs/format.md's
// grammar), so it opens holding no previous key, and the vectors' values,
// sealed under that previous key, no longer open.
func TestRestorePrefix(t *testing.T) {
	lines := strings.SplitAfter(keyFileText(t, "two keys"), "\n")
	path := writeKeyFile(t, privateDir(t), lines[0]+lines[1], 0o600)
	s := openKeyFile(t, path).Sealer()
	if got, want := s.KeyIDs(), (KeyIDs{Current: vectorIDs(t)["K2"]}); got != want {
		t.Errorf("KeyIDs = %+v, want %+v", got, want)
	}
	v := loadVectors(t)
	if _, _, err := s.OpenAtRest(Purpose(v.Values.Purpose), v.Values.AtRest); !errors.Is(err, ErrInvalid) {
		t.Errorf("OpenAtRest(the vectors' value) = %v, want ErrInvalid", err)
	}
}

// docScripts returns the sh blocks of docs/durability.md, in order: the
// backup, then the restore.
func docScripts(t *testing.T) (backup, restore string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("docs", "durability.md"))
	if err != nil {
		t.Fatal(err)
	}
	var blocks []string
	var cur *strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		switch line := sc.Text(); {
		case cur == nil && line == "```sh":
			cur = &strings.Builder{}
		case cur != nil && line == "```":
			blocks = append(blocks, cur.String())
			cur = nil
		case cur != nil:
			cur.WriteString(line + "\n")
		}
	}
	if len(blocks) != 2 {
		t.Fatalf("docs/durability.md holds %d sh blocks, want the backup and the restore", len(blocks))
	}
	return blocks[0], blocks[1]
}

// tracedCommands are the commands the documented scripts run that write,
// sync or check, which runScript logs.
var tracedCommands = []string{"cmp", "dd", "ln", "mkdir", "mv", "sync"}

// runScript runs script under sh with vars set first, through a PATH whose
// traced commands log their arguments and then run the real one; a traced
// command named fail exits 1 instead. It returns the log, one line per
// call, and the script's error. It needs GNU coreutils, whose sync syncs the
// files it is given and whose dd has conv=fsync.
func runScript(t *testing.T, vars map[string]string, script, fail string) ([][]string, error) {
	t.Helper()
	if out, err := exec.Command("sync", "--version").Output(); err != nil || !bytes.Contains(out, []byte("GNU coreutils")) {
		t.Skip("the documented commands are GNU coreutils'")
	}
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls")
	for _, name := range tracedCommands {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("LookPath(%s): %v", name, err)
		}
		wrapper := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"%s $*\" >> \"$SEALED_TEST_LOG\"\n[ \"$SEALED_TEST_FAIL\" = %s ] && exit 1\nexec %s \"$@\"\n", name, name, real)
		syscall.ForkLock.RLock()
		err = os.WriteFile(filepath.Join(bin, name), []byte(wrapper), 0o755)
		syscall.ForkLock.RUnlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	var pre strings.Builder
	for k, v := range vars {
		fmt.Fprintf(&pre, "%s='%s'\n", k, v)
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-c", pre.String()+script)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "SEALED_TEST_LOG="+log, "SEALED_TEST_FAIL="+fail)
	out, err := cmd.CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%w\n%s", err, out)
	}
	data, rerr := os.ReadFile(log)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		t.Fatal(rerr)
	}
	var calls [][]string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			calls = append(calls, strings.Fields(line))
		}
	}
	return calls, err
}

// checkCalls checks that calls run the commands want names, in that order,
// each call's arguments passing its check.
func checkCalls(t *testing.T, calls [][]string, want []string, checks map[int]func(args []string) bool) {
	t.Helper()
	var names []string
	for _, c := range calls {
		names = append(names, c[0])
	}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("the script ran %q, want %q in that order", names, want)
	}
	for i, ok := range checks {
		if !ok(calls[i][1:]) {
			t.Errorf("call %d is %q", i+1, calls[i])
		}
	}
}

func syncs(name string) func([]string) bool {
	return func(args []string) bool { return len(args) == 1 && args[0] == name }
}

func fsyncsOutput(args []string) bool {
	for _, a := range args {
		if conv, ok := strings.CutPrefix(a, "conv="); ok && strings.Contains(conv, "fsync") {
			return true
		}
	}
	return false
}

// TestBackupScript runs docs/durability.md's backup commands. fsync(2)
// reports a writeback error only on a descriptor open when it happened, so
// the copy is synced by the descriptor that wrote it (dd conv=fsync), and
// its directory entry by a sync of the directory, after it; a new backup
// directory is synced into its parent first. Every exit status is checked:
// a failed sync stops the script there.
func TestBackupScript(t *testing.T) {
	backup, _ := docScripts(t)
	path := writeKeyFile(t, privateDir(t), keyFileText(t, "two keys"), 0o600)
	parent := privateDir(t)
	dir := filepath.Join(parent, "backups")
	copyPath := filepath.Join(dir, "sealing.key.1")
	calls, err := runScript(t, map[string]string{"key": path, "copy": copyPath}, backup, "")
	if err != nil {
		t.Fatalf("the backup: %v", err)
	}
	checkCalls(t, calls, []string{"mkdir", "sync", "dd", "sync"}, map[int]func([]string) bool{
		1: syncs(parent), 2: fsyncsOutput, 3: syncs(dir),
	})
	if got, want := statePath(t, copyPath).data, statePath(t, path).data; got != want {
		t.Errorf("the copy holds %q, want the key file's %q", got, want)
	}
	if fi, err := os.Lstat(copyPath); err != nil || fi.Mode() != 0o600 {
		t.Errorf("Lstat(the copy) = %v, %v; want mode 0600", fi, err)
	}
	t.Run("a failed sync", func(t *testing.T) {
		copyPath := filepath.Join(privateDir(t), "backups", "sealing.key.1")
		calls, err := runScript(t, map[string]string{"key": path, "copy": copyPath}, backup, "sync")
		if err == nil {
			t.Error("the backup with sync failing succeeded")
		}
		checkCalls(t, calls, []string{"mkdir", "sync"}, nil)
	})
}

// TestRestoreScript runs docs/durability.md's restore commands over a live
// key file: the backup is staged in the key directory and synced by the
// descriptor that wrote it (dd conv=fsync), checked, the old key file
// linked to another name and that link synced into the directory before
// the rename removes the key file's name (rename(2)), then the directory
// synced again. A failed sync stops the script before the rename, leaving
// the key file as it was.
func TestRestoreScript(t *testing.T) {
	_, restore := docScripts(t)
	setup := func(t *testing.T) (dir, path, copyPath, old string) {
		t.Helper()
		dir = privateDir(t)
		path = writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
		copyPath = writeKeyFile(t, privateDir(t), keyFileText(t, "two keys"), 0o600)
		return dir, path, copyPath, keyFileText(t, "one key")
	}
	dir, path, copyPath, old := setup(t)
	calls, err := runScript(t, map[string]string{"key": path, "copy": copyPath}, restore, "")
	if err != nil {
		t.Fatalf("the restore: %v", err)
	}
	checkCalls(t, calls, []string{"dd", "cmp", "ln", "sync", "mv", "sync"}, map[int]func([]string) bool{
		0: fsyncsOutput,
		2: func(args []string) bool { return len(args) > 0 && args[len(args)-2] == path },
		3: syncs(dir),
		4: func(args []string) bool { return len(args) > 0 && args[len(args)-1] == path },
		5: syncs(dir),
	})
	if got := statePath(t, path).data; got != keyFileText(t, "two keys") {
		t.Errorf("the key file holds %q, want the backup's", got)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode() != 0o600 {
		t.Errorf("Lstat(the key file) = %v, %v; want mode 0600", fi, err)
	}
	if got := statePath(t, path+".old").data; got != old {
		t.Errorf("the old key file's link holds %q, want %q", got, old)
	}
	t.Run("a failed sync", func(t *testing.T) {
		_, path, copyPath, _ := setup(t)
		before := statePath(t, path)
		calls, err := runScript(t, map[string]string{"key": path, "copy": copyPath}, restore, "sync")
		if err == nil {
			t.Error("the restore with sync failing succeeded")
		}
		checkCalls(t, calls, []string{"dd", "cmp", "ln", "sync"}, nil)
		checkUnchanged(t, path, before)
	})
}
