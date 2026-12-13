//go:build integration

package wiregen_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// The reference goldens the lint covers: the fixture table's, and the prose
// table's, whose descriptions use every construct of the subset.
var (
	referenceMarkdownGoldens = []string{"testdata/golden/table/api-reference.md", "testdata/golden/prose/api-reference.md"}
	referenceHTMLGoldens     = []string{"testdata/golden/table/api-reference.html", "testdata/golden/prose/api-reference.html"}
)

// TestReferenceLint holds the reference goldens to the lint an app's CI
// runs over its committed pages: markdownlint-cli2 under the fleet config,
// and html-validate under the repository's .htmlvalidate.json.
func TestReferenceLint(t *testing.T) {
	bin := filepath.Join(packages(t), ".bin")
	for _, run := range []struct {
		tool string
		args []string
	}{
		{"markdownlint-cli2", append([]string{"--config", "testdata/reference/fleet.markdownlint.jsonc"}, referenceMarkdownGoldens...)},
		{"html-validate", append([]string{"--config", "../.htmlvalidate.json"}, referenceHTMLGoldens...)},
	} {
		t.Run(run.tool, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), filepath.Join(bin, run.tool), run.args...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s", run.tool, err, out)
			}
		})
	}
}
