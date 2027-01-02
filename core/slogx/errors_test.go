package slogx_test

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/cplieger/go/core/slogx"
)

func TestOptions_Errors(t *testing.T) {
	var got []string
	h, level, _ := slogx.NewHandler(slogx.Options{
		Output: io.Discard, Errors: func(event string) { got = append(got, event) }, Cause: func(error) string { return "refused" },
	})
	log := slog.New(h)
	log.Error("store.export.failed", "error", io.EOF)
	log.With("part", "backups").Error("backup.night.failed")
	log.WithGroup("job").Error("job.run.failed")
	log.Error("the export failed")
	log.Error("Store.Export.Failed")
	log.Error("export")
	log.Log(t.Context(), slog.LevelError+4, "app.process.ended")
	log.Warn("store.export.late")
	level.Set(slog.LevelError + 8)
	log.Error("store.export.failed") // no line, so it is not counted
	want := []string{"store.export.failed", "backup.night.failed", "job.run.failed", "other", "other", "other", "app.process.ended"}
	if !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
}
