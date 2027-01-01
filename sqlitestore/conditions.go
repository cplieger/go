package sqlitestore

import (
	"cmp"
	"slices"
	"time"

	"github.com/cplieger/go/health/v2"
)

// The codes of [State.Conditions].
const (
	// CondLost: the data that was here is gone, and nobody has chosen how to go on, as
	// [Set.Lost] has it.
	CondLost = "store_lost"
	// CondUnknown: nobody knows how a save ended, and the file takes no more.
	CondUnknown = "store_end_unknown"
	// CondGone: the file or its log was deleted or replaced while it was open, or its disk
	// has gone. No save is taken until it is back.
	CondGone = "store_gone"
	// CondDamaged: the last [DB.Check] has found damage. A backup brings the data back.
	CondDamaged = "store_damaged"
	// CondFailing: for two minutes SQLite or the disk has refused every save.
	CondFailing = "store_saves_failing"
	// CondFull: the file has reached its limit, or has a hundredth of it left.
	CondFull = "store_limit_reached"
	// CondNearFull: the file holds more than four fifths of its limit.
	CondNearFull = "store_limit_near"
	// CondDiskLow: the disk has less room than the file is large, so an update
	// or a backup may not fit.
	CondDiskLow = "store_disk_low"
	// CondLogLong: the log is longer than 64 MB, because a read stays open or
	// the disk is slow.
	CondLogLong = "store_log_long"
)

// red are the codes that turn the health of the app red: it cannot write where it has to, or its
// data is not where it was.
var red = []string{CondLost, CondUnknown, CondGone, CondFailing}

// ConditionCodes are the codes of [State.Conditions], for the list of the app. The ID of a
// condition is the name of its file.
func ConditionCodes() health.Codes {
	size := []health.FactSpec{
		{Name: "in_use_bytes", Kind: health.FactNumber, Reading: true, Meaning: "What the file holds."},
		{Name: "max_bytes", Kind: health.FactNumber, Meaning: "The limit of the file."},
	}
	const file = "store_file"
	return health.Codes{
		{Name: CondLost, Subject: file, Level: health.LevelProblem, Urgent: true, Meaning: "The data that was here is gone, and nobody has chosen yet between a backup and a fresh start."},
		{Name: CondUnknown, Subject: file, Level: health.LevelProblem, Urgent: true, Meaning: "Nobody knows whether the last save is on the disk, and the file takes no more saves and reads until it is opened anew."},
		{Name: CondGone, Subject: file, Level: health.LevelProblem, Urgent: true, Meaning: "The file is no longer in its place, so nothing can be saved. Bring the disk or the folder back."},
		{Name: CondDamaged, Subject: file, Level: health.LevelProblem, Urgent: true, Meaning: "The last check has found damage in the data. A backup brings it back."},
		{Name: CondFailing, Subject: file, Level: health.LevelProblem, Urgent: true, Meaning: "For two minutes or more nothing could be saved."},
		{Name: CondFull, Subject: file, Level: health.LevelProblem, Urgent: true, Facts: size, Meaning: "The file has reached its limit, or has a hundredth of it left. It takes nothing, or soon nothing, that needs more room."},
		{Name: CondNearFull, Subject: file, Level: health.LevelWarning, Facts: size, Meaning: "The file holds more than four fifths of its limit."},
		{Name: CondDiskLow, Subject: file, Level: health.LevelWarning, Meaning: "The disk has little room left, so an update or a backup may not fit.", Facts: []health.FactSpec{
			{Name: "disk_free_bytes", Kind: health.FactNumber, Reading: true, Meaning: "The room left on the disk."},
			{Name: "needed_bytes", Kind: health.FactNumber, Reading: true, Meaning: "The room that an update or a backup can need."},
		}},
		{Name: CondLogLong, Subject: file, Level: health.LevelWarning, Meaning: "The log of the file does not get shorter, because a read stays open or the disk is slow.", Facts: []health.FactSpec{
			{Name: "log_bytes", Kind: health.FactNumber, Reading: true, Meaning: "The size of the log."},
		}},
	}
}

// wrong puts the conditions of s into it. One that nobody could ask is as it was.
func (d *DB) wrong(s *State) {
	used, need := float64(s.Bytes-s.FreeBytes), max(s.Bytes, lowDisk)
	full := s.MaxBytes > 0 && used >= float64(s.MaxBytes-s.MaxBytes/100)
	is := map[string]time.Time{} // since when, zero where only the first look tells
	add := func(holds bool, code string, since time.Time) {
		if holds {
			is[code] = since
		}
	}
	if at := d.set.lost.Load(); at != 0 {
		add(true, CondLost, time.UnixMilli(at))
	}
	add(s.Unknown, CondUnknown, time.Time{})
	add(s.Gone, CondGone, time.Time{})
	add(!s.DamagedSince.IsZero(), CondDamaged, s.DamagedSince)
	add(!s.FailingSince.IsZero() && time.Since(s.FailingSince) >= failing, CondFailing, s.FailingSince)
	add(full, CondFull, time.Time{})
	add(!full && s.MaxBytes > 0 && used >= float64(s.MaxBytes/5*4), CondNearFull, time.Time{})
	add(s.DiskBytes < need, CondDiskLow, time.Time{})
	add(s.LogBytes > longLog, CondLogLong, time.Time{})

	facts := map[string]float64{"in_use_bytes": used, "max_bytes": float64(s.MaxBytes), "disk_free_bytes": float64(s.DiskBytes), "needed_bytes": float64(need), "log_bytes": float64(s.LogBytes)}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, code := range ConditionCodes() {
		if slices.Contains(s.Unasked, code.Name) {
			continue
		}
		since, holds := is[code.Name]
		if !holds {
			delete(d.since, code.Name)
			continue
		}
		since = cmp.Or(since, d.since[code.Name], time.Now())
		d.since[code.Name] = since
		c := health.Condition{Code: code.Name, ID: d.name, Level: code.Level, Since: since.UTC().Truncate(time.Second), Unhealthy: slices.Contains(red, code.Name)}
		for _, f := range code.Facts {
			c.Facts.SetNumber(f.Name, facts[f.Name])
		}
		s.Conditions = append(s.Conditions, c)
	}
}
