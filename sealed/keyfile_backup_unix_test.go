//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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
