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
}
