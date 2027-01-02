package filesafe

import (
	"fmt"
	"log/slog"
	"os"
)

type cfg struct {
	logger       *slog.Logger
	maxBytes     int64
	mode         os.FileMode
	mkdirMode    os.FileMode
	mkdirAll     bool
	mkdirModeSet bool
	modeSet      bool
	dataMode     bool
	recursive    bool
	expectSet    bool
	expect       os.FileInfo // with expectSet: the file a write replaces, nil for none
	// logNames lets a log line carry the operation's names, set only where
	// they are relative to a root the caller opened: the absolute-path
	// family's names are pieces of the caller's own path.
	logNames bool
}

// WriteOption configures an atomic write (WriteFile, WriteReader,
// NewPendingFile and their InRoot forms) or a writability probe
// (ProbeWritable, ProbeWritableInRoot). A probe does what a write does, so it
// takes the options of the write it stands in for: pass it the same slice.
// Only this package's options implement it.
type WriteOption interface{ applyWrite(*cfg) }

// SweepOption configures CleanupStaleTemps and CleanupStaleTempsInRoot. Only
// this package's options implement it.
type SweepOption interface{ applySweep(*cfg) }

// Option is accepted by every operation that takes options: WithLogger is
// the one option that applies to writes, probes, sweeps and the directory
// syncs alike. Every other option has its operation's own type, so passing it
// to an operation it does not configure is a compile error.
type Option interface {
	WriteOption
	SweepOption
}

// SyncDirOption configures SyncDir and SyncDirInRoot. It is Option, since the
// only option those take is WithLogger.
type SyncDirOption = Option

// writeOption and sweepOption adapt a func to one family.
type (
	writeOption func(*cfg)
	sweepOption func(*cfg)
)

func (f writeOption) applyWrite(c *cfg) { f(c) }
func (f sweepOption) applySweep(c *cfg) { f(c) }

// loggerOption implements Option for WithLogger.
type loggerOption struct{ l *slog.Logger }

func (o loggerOption) applyWrite(c *cfg) { c.logger = o.l }
func (o loggerOption) applySweep(c *cfg) { c.logger = o.l }

// WithLogger sets the logger an operation reports to. A nil logger, or no
// WithLogger at all, uses slog.Default().
func WithLogger(l *slog.Logger) Option { return loggerOption{l: l} }

// WithRecursive makes CleanupStaleTemps and CleanupStaleTempsInRoot descend
// into subdirectories. It is off by default because a sweep deletes files,
// so its reach is stated at the call site. A temp sits beside its target, so
// a write to out/example.com/cert.pfx leaves its orphan in out/example.com,
// which only a recursive sweep of out/ finds.
func WithRecursive(recursive bool) SweepOption {
	return sweepOption(func(c *cfg) { c.recursive = recursive })
}

// WithMode writes a key or other restricted file owner-only where the
// filesystem allows: the staging file is created at 0600 with its inherited
// access-control entries dropped before any data lands, then set to mode. A
// drop refused with EPERM, or a mode not stored, is no error: Result.Reach
// reports the published file's reach, as CheckDataFile does, and one that is
// not nil is logged as a path-free warning (WithLogger). WithMode(0) is
// ErrInvalidArgument; on Windows a nonzero mode is ErrModeUnsupported. It and
// WithDataMode replace each other; the last call wins.
func WithMode(mode os.FileMode) WriteOption {
	return writeOption(func(c *cfg) {
		c.mode, c.modeSet, c.dataMode = mode, true, false
	})
}

// WithDataMode writes a data file at mode without proving it: the staging
// file is created at mode, keeps its inherited access-control entries and is
// chmod'ed to mode again before the rename, and a mode the filesystem did not
// store is no error. Result.Reach reports who besides the owner can reach the
// published file, as CheckDataFile does. WithDataMode(0) returns
// ErrInvalidArgument before creating anything; on Windows a nonzero mode
// returns ErrModeUnsupported. It and WithMode replace each other; the last
// call wins.
func WithDataMode(mode os.FileMode) WriteOption {
	return writeOption(func(c *cfg) {
		c.mode, c.modeSet, c.dataMode = mode, true, true
	})
}

// WithExpected makes a write replace only the file the caller has seen: seen, from the open
// file it read or from an Lstat of the name, or nothing at all where seen is nil. The write
// looks at the name once more directly before its rename. Where another file lies there, or the
// same one with something written to it since, it answers ErrRaced and leaves it alone. Use it
// where a person or another program can put a file there that must not be lost. Nothing locks
// the name between that look and the rename, which follow each other at once. Where nothing may
// be there, a filesystem with hard links refuses a taken name in one step.
func WithExpected(seen os.FileInfo) WriteOption {
	return writeOption(func(c *cfg) { c.expectSet, c.expect = true, seen })
}

// WithMkdirMode creates missing parent directories at mode before writing;
// without it a missing parent is an error. The mode is enforced on each
// created directory (a pre-existing one is never chmod'ed), or the write
// fails with ErrModeNotStored. It governs directories only; the file's mode
// is WithMode's. Result.Durable is false if a created directory's parent
// fsync failed. A zero mode returns ErrInvalidArgument before creating
// anything, on every platform; WithMkdirAll(false) is the way to create no
// directories. On Windows a write or probe given a nonzero mode returns
// ErrModeUnsupported before creating anything; use WithMkdirAll there. It
// and WithMkdirAll replace each other; the last call wins.
func WithMkdirMode(mode os.FileMode) WriteOption {
	return writeOption(func(c *cfg) { c.mkdirMode, c.mkdirModeSet, c.mkdirAll = mode, true, false })
}

// WithMkdirAll with create true makes a write or probe create missing
// parent directories first, as os.MkdirAll does: 0777 through the umask and
// any inherited ACL, with no mode chmod'ed or checked, on every platform.
// Each created directory is synced into its parent where the platform syncs
// directories; on Windows the write's flush of the published file persists
// them on local NTFS, and Result.Durable is false on other volumes. Use
// WithMkdirMode instead for a directory whose readers must be restricted.
// WithMkdirAll(false) creates nothing. Either way it and WithMkdirMode
// replace each other; the last call wins.
func WithMkdirAll(create bool) WriteOption {
	return writeOption(func(c *cfg) { c.mkdirMode, c.mkdirModeSet, c.mkdirAll = 0, false, create })
}

// parentDirs reports whether a write or probe creates missing parent
// directories, at which mode, and whether it proves that mode on each.
func (c *cfg) parentDirs() (mode os.FileMode, enforce, create bool) {
	switch {
	case c.mkdirModeSet:
		return c.mkdirMode, true, true
	case c.mkdirAll:
		return 0o777, false, true
	default:
		return 0, false, false
	}
}

// writeOptionsErr refuses a zero WithMode, WithDataMode or WithMkdirMode,
// then the mode options where the platform cannot honor them; it runs before
// an operation creates anything.
func (c *cfg) writeOptionsErr() error {
	if c.modeSet && c.mode == 0 {
		if c.dataMode {
			return fmt.Errorf("%w: WithDataMode(0)", ErrInvalidArgument)
		}
		return fmt.Errorf("%w: WithMode(0)", ErrInvalidArgument)
	}
	if c.mkdirModeSet && c.mkdirMode == 0 {
		return fmt.Errorf("%w: WithMkdirMode(0)", ErrInvalidArgument)
	}
	if !c.modeSet && !c.mkdirModeSet {
		return nil
	}
	if err := modesSupported(); err != nil {
		return fmt.Errorf("%w: WithMode, WithDataMode or WithMkdirMode given", err)
	}
	return nil
}

// WithMaxBytes caps the content an atomic write stages, the write-side
// mirror of ReadBounded's bound. WriteFile and WriteFileInRoot refuse
// over-cap data before creating the temp; WriteReader, WriteReaderInRoot and
// a PendingFile refuse, whole, the chunk or call that would cross the cap.
// The barrier rechecks the staged file's size, so bytes staged through
// WriteAt or after a Seek cannot publish over the cap. Every refusal matches
// ErrFileTooLarge and leaves the old target intact. n <= 0 means no cap. A
// probe stages one byte, so no cap refuses it.
func WithMaxBytes(n int64) WriteOption {
	return writeOption(func(c *cfg) { c.maxBytes = n })
}

// buildWriteCfg and buildSweepCfg resolve one family's options (a nil option is
// skipped) and apply the defaults.
func buildWriteCfg(opts []WriteOption) *cfg {
	c := &cfg{}
	for _, o := range opts {
		if o != nil {
			o.applyWrite(c)
		}
	}
	return c.withDefaults()
}

// buildRootWriteCfg is buildWriteCfg for the *InRoot entry points.
func buildRootWriteCfg(opts []WriteOption) *cfg {
	c := buildWriteCfg(opts)
	c.logNames = true
	return c
}

// nameArgs returns args led by key and name when c.logNames allows the name.
func (c *cfg) nameArgs(key, name string, args ...any) []any {
	if !c.logNames {
		return args
	}
	return append([]any{key, name}, args...)
}

func buildSweepCfg(opts []SweepOption) *cfg {
	c := &cfg{}
	for _, o := range opts {
		if o != nil {
			o.applySweep(c)
		}
	}
	return c.withDefaults()
}

func buildSyncDirCfg(opts []SyncDirOption) *cfg {
	c := &cfg{}
	for _, o := range opts {
		if o != nil {
			o.applyWrite(c)
		}
	}
	return c.withDefaults()
}

func (c *cfg) withDefaults() *cfg {
	if c.logger == nil {
		c.logger = slog.Default()
	}
	return c
}
