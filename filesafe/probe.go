package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

// ProbePhase identifies which step of a writability probe failed, in the
// order a real write walks: a directory can accept the entry yet reject the
// first write, fail only at Sync or Close, or accept everything and deny the
// unlink. It is the probe's counterpart to WritePhase. The probe reports the
// phase and leaves the pass/fail policy to the caller; ProbeResult.Writable
// names the phases that mean only teardown failed.
type ProbePhase int

const (
	// ProbePhaseNone is the zero value: every phase passed.
	ProbePhaseNone ProbePhase = iota
	// ProbePhaseMkdir indicates the directory could not be created, or that
	// under WithMkdirMode a created level did not store the mode (Err matches
	// ErrModeNotStored). Only reachable with WithMkdirMode or WithMkdirAll;
	// without either a missing directory fails at ProbePhaseCreate, exactly
	// as a write to a missing parent does.
	ProbePhaseMkdir
	// ProbePhaseCreate indicates the probe file could not be created: the
	// directory is missing, is not a directory, is read-only, or denies the
	// running UID. It also covers a name that escapes the *os.Root in
	// ProbeWritableInRoot.
	ProbePhaseCreate
	// ProbePhaseWrite indicates the first data write to the probe file failed
	// (a quota or a full filesystem, which the create alone does not reveal).
	ProbePhaseWrite
	// ProbePhaseSync indicates flushing the probe file failed, the delayed
	// error a network filesystem reports at fsync rather than at write.
	ProbePhaseSync
	// ProbePhaseClose indicates closing the probe file failed, the other
	// place a deferred write error surfaces.
	ProbePhaseClose
	// ProbePhaseRemove indicates the probe file could not be unlinked, so the
	// directory accepts writes but refuses cleanup. ProbeResult.Leaked is then
	// true and the leftover is reclaimable by the package's stale-temp sweep.
	ProbePhaseRemove
	// ProbePhaseChmod indicates that, under WithMode or WithDataMode, setting
	// the probe file's final mode after the write and before the sync, or
	// reading its reach back, failed, as a write's PhaseTempChmod would. A mode
	// the filesystem did not store is no failure: ProbeResult.Reach reports it.
	// It comes last so the earlier phases keep their values.
	ProbePhaseChmod
)

// String names the phase in the words a log line uses.
func (s ProbePhase) String() string {
	switch s {
	case ProbePhaseNone:
		return "no failure"
	case ProbePhaseMkdir:
		return "create directory"
	case ProbePhaseCreate:
		return "create probe file"
	case ProbePhaseWrite:
		return "write probe file"
	case ProbePhaseChmod:
		return "set probe file mode"
	case ProbePhaseSync:
		return "sync probe file"
	case ProbePhaseClose:
		return "close probe file"
	case ProbePhaseRemove:
		return "remove probe file"
	default:
		return "unknown phase"
	}
}

// ProbeResult reports the outcome of one directory writability probe.
//
// It is an outcome record, not an error: a phase failure arrives here, never
// as the probe function's error return, so the caller decides which phases
// are fatal. A caller that wants pass/fail asks OK once.
//
// It is only meaningful alongside a nil error: a non-nil error means no
// probe ran, and OK and Writable on the zero ProbeResult returned with it
// are not a verdict.
type ProbeResult struct {
	// Err is the failure from Phase, a *NameError naming Dir whose message
	// renders no path, over the underlying filesystem error so errors.Is
	// against fs.ErrPermission, fs.ErrNotExist or syscall.ENOSPC works. It is
	// nil exactly when OK reports true.
	Err error
	// Reach is the probe file's reach under WithMode or WithDataMode, read
	// after its final mode was set, as a write's Result.Reach is: what the
	// real write would publish. It is nil without either, and when the probe
	// failed before ProbePhaseChmod finished.
	Reach *Reach
	// Dir is the directory that was probed: the cleaned argument for
	// ProbeWritable, or root.Name() joined with the cleaned relative name for
	// ProbeWritableInRoot (the Result.Path convention).
	Dir string
	// Name is the probe file's base name once it was created, and "" when the
	// probe never got that far or, at ProbePhaseCreate, when nothing was left.
	// A nonempty Name satisfies IsPackageTemp, so a leftover is reclaimable
	// by CleanupStaleTemps.
	Name string
	// Phase is the first phase that failed, or ProbePhaseNone when all passed.
	Phase ProbePhase
	// Leaked reports whether the probe file is still on disk. It can be true
	// only alongside ProbePhaseRemove, or alongside ProbePhaseCreate (a mode
	// option's staging setup failed), ProbePhaseWrite, ProbePhaseChmod,
	// ProbePhaseSync or ProbePhaseClose when the follow-up unlink also failed
	// (that secondary error is logged at Debug, since Err holds the first and
	// more informative failure).
	Leaked bool
}

// OK reports whether every phase passed.
func (r ProbeResult) OK() bool { return r.Phase == ProbePhaseNone }

// Writable reports whether the directory accepted a real write — created,
// written and flushed — so at worst only teardown (close, unlink) failed. It
// names those phases, so a phase added later is not writable unless it says
// so here.
func (r ProbeResult) Writable() bool {
	switch r.Phase {
	case ProbePhaseNone, ProbePhaseClose, ProbePhaseRemove:
		return true
	default:
		return false
	}
}

// ProbeWritable proves dir is writable by doing what an atomic write does
// (create a TempName file, write and flush a byte, close, unlink) and reports
// the first failed phase in the ProbeResult; a non-nil error means the probe
// could not start (empty dir, done ctx, a refused mode option). dir may be
// relative; a missing dir fails at ProbePhaseCreate unless a mkdir option
// creates it. The mode options act as on a write, the final mode set after
// the byte, and ProbeResult.Reach reports what it leaves (WithMode warns it).
// ctx is checked once; a started probe always attempts its cleanup (Leaked).
func ProbeWritable(ctx context.Context, dir string, opts ...WriteOption) (ProbeResult, error) {
	c := buildWriteCfg(opts)
	if dir == "" {
		return ProbeResult{}, ErrEmptyPath
	}
	if modeErr := c.writeOptionsErr(); modeErr != nil {
		return ProbeResult{}, modeErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ProbeResult{}, fmt.Errorf("filesafe: %w", ctxErr)
	}
	clean := filepath.Clean(dir)
	var root *os.Root
	if mode, enforce, create := c.parentDirs(); create {
		made, _, mkErr := mkdirAllAbs(clean, mode, enforce, c)
		if mkErr != nil {
			return ProbeResult{Dir: clean, Phase: ProbePhaseMkdir, Err: probeErr(clean, ProbePhaseMkdir, mkErr)}, nil
		}
		root = made
	}
	if root == nil {
		var err error
		if root, err = os.OpenRoot(dirOpenName(clean)); err != nil {
			return ProbeResult{Dir: clean, Phase: ProbePhaseCreate, Err: probeErr(clean, ProbePhaseCreate, callerPath(clean, err))}, nil
		}
	}
	defer root.Close()
	res := probeInRoot(root, ".", c)
	res.Dir = clean // report the caller's own directory, not root.Name() with its trailing separator.
	res.Err = probeErr(clean, res.Phase, res.Err)
	return res, nil
}

// ProbeWritableInRoot is ProbeWritable confined to root's tree: name is
// relative to root ("." for root itself) and every operation runs through
// the *os.Root, so an escaping name is refused and reported at
// ProbePhaseCreate (ProbePhaseMkdir under WithMkdirMode or WithMkdirAll).
// Everything else, the mode options included, is ProbeWritable's. The
// caller owns root and keeps it open; a nil root returns ErrUnsafePath.
func ProbeWritableInRoot(ctx context.Context, root *os.Root, name string, opts ...WriteOption) (ProbeResult, error) {
	c := buildRootWriteCfg(opts)
	if root == nil {
		return ProbeResult{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootName(name)
	if err != nil {
		return ProbeResult{}, err
	}
	if modeErr := c.writeOptionsErr(); modeErr != nil {
		return ProbeResult{}, modeErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ProbeResult{}, fmt.Errorf("filesafe: %w", ctxErr)
	}
	res := probeInRoot(root, clean, c)
	res.Err = probeErr(res.Dir, res.Phase, res.Err)
	return res, nil
}

// probeInRoot is the probe engine both entry points run: optionally create
// the directory, open it once, create a package-shaped temp inside it, write
// and flush a byte, then always close and always unlink, every step through
// that one handle. dir is relative to root.
//
// Once the temp exists teardown runs unconditionally, so an earlier phase
// failure never leaks a file the directory would happily remove. Only the
// first failure is reported; a secondary teardown failure goes to Debug.
func probeInRoot(root *os.Root, dir string, c *cfg) ProbeResult {
	parent, own, phase, err := openProbeDir(root, dir, c)
	if err != nil {
		return ProbeResult{Dir: filepath.Join(root.Name(), dir), Phase: phase, Err: err}
	}
	if own {
		defer parent.Close()
	}
	f, tmpName, _, leaked, err := createTempInRoot(parent, dir, destName(root, dir), c)
	if err != nil {
		res := ProbeResult{Dir: filepath.Join(root.Name(), dir), Phase: ProbePhaseCreate, Err: err}
		if leaked != "" {
			res.Name, res.Leaked = filepath.Base(leaked), true
		}
		return res
	}
	res := ProbeResult{
		Dir:    filepath.Join(root.Name(), dir),
		Name:   filepath.Base(tmpName),
		Leaked: true,
	}
	res.probeData(f, c)
	res.tearDown(parent, f, tmpName, c)
	c.warnPrivateFile(res.Reach)
	return res
}

// probeData runs the phases that need the probe file open: the first data
// write, a mode option's final mode and its reach, and the flush that
// surfaces a deferred filesystem error. One byte is enough to force an
// allocation. Every cause names the probe file, so each is reduced.
func (r *ProbeResult) probeData(f *os.File, c *cfg) {
	if _, err := f.Write([]byte{0}); err != nil {
		r.Phase, r.Err = ProbePhaseWrite, ReduceOSError(err)
		return
	}
	if c.modeSet {
		stored, err := setDataMode(f, c.mode, r.Dir)
		if err == nil {
			r.Reach, err = stagedReach(f, stored)
		}
		if err != nil {
			r.Phase, r.Err = ProbePhaseChmod, ReduceOSError(err)
			return
		}
	}
	if err := f.Sync(); err != nil {
		r.Phase, r.Err = ProbePhaseSync, ReduceOSError(err)
	}
}

// openProbeDir opens dir inside root once for the probe: through the mkdir
// chain when the options ask for one and it creates a level
// (mkdirAllInRoot), as root itself for ".", or else by name. own reports
// that the caller closes parent. A chain failure is ProbePhaseMkdir's; an
// existing dir that does not open is ProbePhaseCreate's, with the error the
// temp's create would give.
func openProbeDir(root *os.Root, dir string, c *cfg) (parent *os.Root, own bool, phase ProbePhase, err error) {
	if mode, enforce, create := c.parentDirs(); create {
		made, _, mkErr := mkdirAllInRoot(root, "", dir, mode, enforce, c)
		if mkErr != nil {
			return nil, false, ProbePhaseMkdir, mkErr
		}
		if made != nil {
			return made, true, 0, nil
		}
	}
	if dir == "." {
		return root, false, 0, nil
	}
	if parent, err = root.OpenRoot(childDirOpenName(dir)); err != nil {
		return nil, false, ProbePhaseCreate, tempErr(PhaseTempCreate, destName(root, dir), err)
	}
	return parent, true, 0, nil
}

// tearDown closes and unlinks the probe file through parent, its directory:
// records a close or remove failure only when no earlier phase failed, clears
// Leaked once the file is gone, and logs any teardown failure it isn't
// reporting at Debug. A remove of an already-gone file is success.
func (r *ProbeResult) tearDown(parent *os.Root, f *os.File, tmpName string, c *cfg) {
	if clErr := f.Close(); clErr != nil {
		r.recordTeardown(ProbePhaseClose, clErr, c)
	}
	rmErr := parent.Remove(filepath.Base(tmpName))
	if rmErr == nil || errors.Is(rmErr, fs.ErrNotExist) {
		r.Leaked = false
		return
	}
	r.recordTeardown(ProbePhaseRemove, rmErr, c)
}

// recordTeardown adopts a teardown failure, reduced since it names the probe
// file, as the reported outcome only when nothing has failed yet; a later one
// goes to Debug.
func (r *ProbeResult) recordTeardown(phase ProbePhase, err error, c *cfg) {
	if r.OK() {
		r.Phase, r.Err = phase, ReduceOSError(err)
		return
	}
	c.logger.Debug("filesafe: writability probe teardown failed",
		"name", r.Name, "phase", phase.String(), "reason", osreason.Reason(err))
}

// probeErr is the one form ProbeResult.Err takes: the phase's own words over
// the whole cause, so no path reaches the message while FailedName gives dir.
func probeErr(dir string, phase ProbePhase, err error) error {
	if err == nil {
		return nil
	}
	return &NameError{name: new(dir), Detail: phase.String(), cause: holdCause(err)}
}
