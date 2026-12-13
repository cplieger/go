package measure

import (
	"log/slog"
	"path/filepath"
	"testing"
)

func init() {
	eventTriggers = append(eventTriggers, eventTrigger{"measure.process.read_failed", "proc file", func(t *testing.T, _ *slog.Logger) {
		readProcFile(filepath.Join(t.TempDir(), "missing"))
	}})
	readFailedSites = append(readFailedSites, readFailedSite{"read", "not_exist", func(t *testing.T) string {
		missing := filepath.Join(t.TempDir(), "missing")
		readProcFile(missing)
		return missing
	}})
}
