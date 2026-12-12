package wiregen

import (
	"os"
	"strings"
	"testing"
)

// The cap counts the whole file: an empty registry's manifest passes at
// exactly its length and is refused one byte under it, with nothing written.
func TestManifestCap(t *testing.T) {
	const empty = "{\n  \"wiregen_manifest\": 1,\n  \"generator\": \"github.com/cplieger/go/wiregen/v3\",\n  \"pairs\": []\n}\n"
	saved := manifestMaxBytes
	t.Cleanup(func() { manifestMaxBytes = saved })

	manifestMaxBytes = len(empty) - 1
	dir := t.TempDir()
	err := (&Registry{}).Generate(t.Context(), WithTSDir(dir))
	if err == nil || !strings.Contains(err.Error(), manifestFile) {
		t.Fatalf("Generate = %v, want an error naming %s", err, manifestFile)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("the refused run left %v, %v; want nothing written", entries, err)
	}

	manifestMaxBytes = len(empty)
	if err := (&Registry{}).Generate(t.Context(), WithTSDir(t.TempDir())); err != nil {
		t.Errorf("Generate at exactly the cap = %v", err)
	}
}
