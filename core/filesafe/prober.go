package filesafe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
)

// ErrProbeBusy is a [Prober]'s answer when the probe before this one still waits for
// the disk.
var ErrProbeBusy = errors.New("filesafe: an earlier probe still waits for the disk")

// Prober runs [ProbeWritable] on a disk that may hang, such as a network share, and
// returns when ctx ends whatever the disk does. A probe that hangs goes on in the
// background until the disk answers, and no second one is started beside it. Keep one
// Prober for each disk; the zero value is ready.
type Prober struct {
	slot chan struct{}
	once sync.Once
}

// Probe is ProbeWritable for the directory dir. When ctx ends while it waits for an
// earlier probe, its error matches [ErrProbeBusy] as well as ctx's.
func (p *Prober) Probe(ctx context.Context, dir string, opts ...WriteOption) (ProbeResult, error) {
	return p.run(ctx, func() (ProbeResult, error) { return ProbeWritable(ctx, dir, opts...) })
}

// ProbeInRoot is [ProbeWritableInRoot] for name inside root. Root may be closed while a
// probe goes on in the background: that probe can then leave its temp file for
// [CleanupStaleTemps].
func (p *Prober) ProbeInRoot(ctx context.Context, root *os.Root, name string, opts ...WriteOption) (ProbeResult, error) {
	return p.run(ctx, func() (ProbeResult, error) { return ProbeWritableInRoot(ctx, root, name, opts...) })
}

func (p *Prober) run(ctx context.Context, probe func() (ProbeResult, error)) (ProbeResult, error) {
	if err := ctx.Err(); err != nil {
		return ProbeResult{}, fmt.Errorf("filesafe: %w", err)
	}
	p.once.Do(func() { p.slot = make(chan struct{}, 1) })
	select {
	case p.slot <- struct{}{}:
	case <-ctx.Done():
		return ProbeResult{}, fmt.Errorf("%w: %w", ErrProbeBusy, ctx.Err())
	}
	var res ProbeResult
	var err error
	done := make(chan struct{})
	go func() {
		defer func() { <-p.slot }()
		defer close(done)
		res, err = probe()
	}()
	select {
	case <-done:
		return res, err
	case <-ctx.Done():
		return ProbeResult{}, fmt.Errorf("filesafe: the disk did not answer the probe in time: %w", ctx.Err())
	}
}
