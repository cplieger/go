package sqlitestore

import (
	"context"
	"slices"

	"github.com/cplieger/go/measure/v3"
)

// labelFile is the name of the file in a sample.
const labelFile = "file"

type figures struct{ size, unused, most, log, disk, saves *measure.Desc }

// Metrics are the figures of all files, for the registry of the app. store returns the store
// as it is open now, or nil while there is none. A file that did not open has no figures, and
// what nobody can tell now has none meanwhile.
// What is wrong with a file is not among them: that is [State.Conditions].
func Metrics(store func() *Set) *measure.Collector {
	file := []string{labelFile}
	f := figures{
		size:   measure.NewGaugeDesc("store_file_bytes", "Size of the file with what its log still holds.", measure.UnitBytes, file),
		unused: measure.NewGaugeDesc("store_unused_bytes", "Room of deleted rows inside the file, which new rows use again.", measure.UnitBytes, file),
		most:   measure.NewGaugeDesc("store_max_bytes", "Limit of the file. A file without one has no sample.", measure.UnitBytes, file),
		log:    measure.NewGaugeDesc("store_log_bytes", "Size of the log beside the file.", measure.UnitBytes, file),
		disk:   measure.NewGaugeDesc("store_disk_free_bytes", "Room left on the disk of the store.", measure.UnitBytes, nil),
		saves: measure.NewCounterDesc("store_saves_total", "Saves by how they ended: saved, failed when SQLite or the disk refused them, refused when the app, a rule of a table or the caller did.",
			measure.UnitCount, []string{labelFile, "result"}, measure.WithValues("result", "saved", "failed", "refused")),
	}
	return measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error { return f.read(ctx, e, store()) }, f.size, f.unused, f.most, f.log, f.disk, f.saves)
}

func (f *figures) read(ctx context.Context, e *measure.Emitter, s *Set) error {
	if s == nil {
		return nil
	}
	free := int64(-1)
	for _, file := range s.c.Files {
		d, err := s.DB(file.Name)
		if err != nil {
			continue // the app knows it from its start
		}
		st, _ := d.State(ctx) // beside an error it has what is known, and the page is needed most then
		if err := ctx.Err(); err != nil {
			return err
		}
		f.emit(e, file.Name, &st)
		if !slices.Contains(st.Unasked, CondDiskLow) {
			free = st.DiskBytes // all files lie in one folder
		}
	}
	if free >= 0 {
		e.Emit(f.disk, float64(free))
	}
	return nil
}

func (f *figures) emit(e *measure.Emitter, name string, s *State) {
	if !slices.Contains(s.Unasked, CondFull) {
		e.Emit(f.size, float64(s.Bytes), name)
		e.Emit(f.unused, float64(s.FreeBytes), name)
	}
	if s.MaxBytes > 0 {
		e.Emit(f.most, float64(s.MaxBytes), name)
	}
	if !slices.Contains(s.Unasked, CondLogLong) {
		e.Emit(f.log, float64(s.LogBytes), name)
	}
	e.Emit(f.saves, float64(s.Saves), name, "saved")
	e.Emit(f.saves, float64(s.Failed), name, "failed")
	e.Emit(f.saves, float64(s.NotSaved-s.Failed), name, "refused")
}
