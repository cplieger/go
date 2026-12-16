package unpack

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// decoderEnv makes the test binary, re-executed by childDecoder, act as a decoder instead of running the tests.
const decoderEnv = "UNPACK_TEST_DECODER"

func TestMain(m *testing.M) {
	switch os.Getenv(decoderEnv) {
	case "":
		os.Exit(m.Run())
	case "gunzip":
		z, err := gzip.NewReader(os.Stdin)
		if err != nil {
			os.Exit(1)
		}
		if _, err := io.Copy(os.Stdout, z); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "fail":
		_, _ = os.Stdout.WriteString("partial")
		os.Exit(3)
	case "hang":
		time.Sleep(time.Hour)
		os.Exit(0)
	}
	os.Exit(2)
}

// childDecoder is a Decoder running this test binary in mode as a child process, the shape a caller's xz or zstd
// command takes. cmds collects every child it starts, so a test can check each was reaped.
type childDecoder struct {
	last *child // the stream of the last child started
	mode string
	mu   sync.Mutex
	cmds []*exec.Cmd
}

func (c *childDecoder) decode(ctx context.Context, r io.Reader, _ uint32) (io.ReadCloser, error) {
	out, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, os.Args[0]) // a cancelled call kills the child, which ends a pending Read
	cmd.Env = append(os.Environ(), decoderEnv+"="+c.mode)
	cmd.Stdin = r
	cmd.Stdout = w
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Start()
	_ = w.Close() // the child holds its own copy, so its exit ends the stream
	if err != nil {
		_ = out.Close()
		return nil, err
	}
	ch := &child{cmd: cmd, out: out, entered: make(chan struct{})}
	c.mu.Lock()
	c.cmds = append(c.cmds, cmd)
	c.last = ch
	c.mu.Unlock()
	return ch, nil
}

// reaped reports whether every child started has been waited for.
func (c *childDecoder) reaped(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cmds) == 0 {
		t.Fatal("no child started")
	}
	for _, cmd := range c.cmds {
		if cmd.ProcessState == nil {
			t.Error("child not reaped")
		}
	}
}

type child struct {
	cmd     *exec.Cmd
	out     *os.File
	entered chan struct{} // closed when the first Read starts
	in      sync.Once
	ended   atomic.Bool
}

func (c *child) Read(p []byte) (int, error) {
	c.in.Do(func() { close(c.entered) })
	n, err := c.out.Read(p)
	if errors.Is(err, io.EOF) {
		c.ended.Store(true)
	}
	return n, err
}

// Close kills a child whose output has not ended, since the package closes early only to stop it, and waits for
// one that has, whose exit status then fails the call. Closing out makes a pending Read return.
func (c *child) Close() error {
	if !c.ended.Load() {
		_ = c.cmd.Process.Kill()
	}
	_ = c.out.Close()
	return c.cmd.Wait()
}

func TestDecoder_ChildCompletes(t *testing.T) {
	t.Parallel()
	want := bytes.Repeat([]byte("hello child\n"), 10000)
	c := &childDecoder{mode: "gunzip"}
	got, err := decompress(t, gzipOf(t, want), Xz, 1<<20, WithDecoder(Xz, c.decode))
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("Decompress = %d bytes, %v, want %d bytes", len(got), err, len(want))
	}
	c.reaped(t)
}

// TestDecoder_ChildCancelled pins that a cancelled context stops a child that never writes, through the context the
// Decoder is given, the call returning the context's error and the child reaped by the time Close returns.
func TestDecoder_ChildCancelled(t *testing.T) {
	t.Parallel()
	c := &childDecoder{mode: "hang"}
	ctx, cancel := context.WithCancel(t.Context())
	r, err := Decompress(ctx, strings.NewReader("input"), Zstd, 1<<20, WithDecoder(Zstd, c.decode))
	if err != nil {
		t.Fatal(err)
	}
	done := readAllAsync(r)
	c.mu.Lock()
	ch := c.last
	c.mu.Unlock()
	<-ch.entered // the Read is pending in the child's output
	cancel()
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Read still blocked 10s after cancel")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("ReadAll = %v, want context.Canceled", err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("Close = %v, want nil for a decoder closed mid-stream", err)
	}
	c.reaped(t)
}

// TestDecoder_ChildFails pins that a child exiting non-zero after its output ends fails the call as a corrupt
// stream, with text naming neither the child's status nor its output.
func TestDecoder_ChildFails(t *testing.T) {
	t.Parallel()
	c := &childDecoder{mode: "fail"}
	got, err := decompress(t, []byte("input"), Xz, 1<<20, WithDecoder(Xz, c.decode))
	if err == nil {
		t.Fatalf("Decompress = %q, nil, want an error", got)
	}
	if _, ok := errors.AsType[*LimitError](err); ok {
		t.Errorf("Decompress = %v, a *LimitError for a failed child", err)
	}
	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		t.Errorf("Decompress = %v, the child's *exec.ExitError is reachable", err)
	}
	if msg := err.Error(); strings.Contains(msg, "exit") || strings.Contains(msg, "partial") {
		t.Errorf("error text %q names the child's status or output", msg)
	}
	c.reaped(t)
}

func TestDecoder_ChildPastMaxOut(t *testing.T) {
	t.Parallel()
	c := &childDecoder{mode: "gunzip"}
	src := gzipOf(t, bytes.Repeat([]byte("x"), 1<<20))
	_, err := decompress(t, src, Xz, 1000, WithDecoder(Xz, c.decode))
	if !isLimit(err, MaxBytes, 1000) {
		t.Errorf("Decompress = %v, want *LimitError{MaxBytes, 1000}", err)
	}
	c.reaped(t)
}

// closeCounter is a decoder stream whose Close fails, counting its calls.
type closeCounter struct {
	io.Reader
	closes atomic.Int32
}

func (c *closeCounter) Close() error {
	c.closes.Add(1)
	return errors.New("close failed")
}

// failingDecoder returns a Decoder whose stream holds "data" and whose Close fails.
func failingDecoder() (*closeCounter, Option) {
	cc := &closeCounter{Reader: strings.NewReader("data")}
	return cc, WithDecoder(Zstd, func(context.Context, io.Reader, uint32) (io.ReadCloser, error) { return cc, nil })
}

// TestDecoder_ClosedOnceAtEnd pins that a stream read to its end closes the decoder once, and that the Close error
// fails both the final Read and Close.
func TestDecoder_ClosedOnceAtEnd(t *testing.T) {
	t.Parallel()
	cc, opt := failingDecoder()
	r, err := Decompress(t.Context(), strings.NewReader("x"), Zstd, 1<<20, opt)
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := io.ReadAll(r)
	cerr := r.Close()
	if rerr == nil || cerr == nil {
		t.Errorf("ReadAll = %v, Close = %v, want both to report the failed Close", rerr, cerr)
	}
	if got := cc.closes.Load(); got != 1 {
		t.Errorf("decoder closed %d times, want 1", got)
	}
}

// TestDecoder_ClosedEarly pins that closing before the stream ends closes the decoder once and drops its error.
func TestDecoder_ClosedEarly(t *testing.T) {
	t.Parallel()
	cc, opt := failingDecoder()
	r, err := Decompress(t.Context(), strings.NewReader("x"), Zstd, 1<<20, opt)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("Close = %v, want nil before the stream ended", err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
	if got := cc.closes.Load(); got != 1 {
		t.Errorf("decoder closed %d times, want 1", got)
	}
}

// blockedEOF is a decoder stream whose pending Read ends with io.EOF once ctx is done or Close runs, as a killed
// child's pipe can. entered is closed when the first Read starts.
type blockedEOF struct {
	ctx     context.Context //nolint:containedctx // the test decoder's own call context, as a Decoder may keep it
	closed  chan struct{}
	entered chan struct{}
	once    sync.Once
	in      sync.Once
}

func newBlockedEOF(ctx context.Context) *blockedEOF {
	return &blockedEOF{ctx: ctx, closed: make(chan struct{}), entered: make(chan struct{})}
}

func (e *blockedEOF) Read([]byte) (int, error) {
	e.in.Do(func() { close(e.entered) })
	select {
	case <-e.closed:
	case <-e.ctx.Done():
	}
	return 0, io.EOF
}

func (e *blockedEOF) Close() error {
	e.once.Do(func() { close(e.closed) })
	return nil
}

// readAllAsync reads r to its end on another goroutine and sends ReadAll's error.
func readAllAsync(r io.Reader) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(r)
		done <- err
	}()
	return done
}

// TestDecoder_CancelEndingInEOF pins that a stream a cancellation ended with io.EOF is the context's error and no
// complete stream, and that Close does not report the stopped decoder.
func TestDecoder_CancelEndingInEOF(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var d *blockedEOF
	r, err := Decompress(ctx, strings.NewReader("x"), Zstd, 1<<20, WithDecoder(Zstd, func(ctx context.Context, _ io.Reader, _ uint32) (io.ReadCloser, error) {
		d = newBlockedEOF(ctx)
		return d, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	done := readAllAsync(r)
	<-d.entered // the Read is pending in the decoder
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("ReadAll = %v, want context.Canceled", err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("Close = %v, want nil for a decoder the cancellation stopped", err)
	}
}

// TestDecoder_CloseDuringReadIsNoEnd pins the lifecycle: a Read pending when the caller's Close runs, and ended by
// that Close with io.EOF, fails as closed and never as a complete stream.
func TestDecoder_CloseDuringReadIsNoEnd(t *testing.T) {
	t.Parallel()
	d := newBlockedEOF(t.Context())
	r, err := Decompress(t.Context(), strings.NewReader("x"), Zstd, 1<<20, WithDecoder(Zstd, func(context.Context, io.Reader, uint32) (io.ReadCloser, error) { return d, nil }))
	if err != nil {
		t.Fatal(err)
	}
	done := readAllAsync(r)
	<-d.entered
	if err := r.Close(); err != nil {
		t.Errorf("Close = %v, want nil mid-stream", err)
	}
	if err := <-done; err != errClosed { //nolint:errorlint // the package's own value
		t.Errorf("ReadAll = %v, want the closed-stream error", err)
	}
	if n, err := r.Read(make([]byte, 8)); n != 0 || err != errClosed { //nolint:errorlint // the package's own value
		t.Errorf("Read after Close = %d, %v; want 0 and the closed-stream error", n, err)
	}
}

// blockingFinish is a decoder stream holding "data" whose Close, at the end of the stream, waits for ctx, as a
// decoder waiting for its child to exit does, and then returns err.
type blockingFinish struct {
	io.Reader
	ctx     context.Context //nolint:containedctx // the test decoder's own call context, as a Decoder may keep it
	err     error
	closing chan struct{}
}

func (b *blockingFinish) Close() error {
	close(b.closing)
	<-b.ctx.Done()
	return b.err
}

// TestDecoder_CancelReachesTheFinalClose pins that the context the Decoder is given ends a Close that blocks at the
// end of the stream, and that the call then reports the context's error, from the final Read and from Close, whether
// that Close fails or returns nil.
func TestDecoder_CancelReachesTheFinalClose(t *testing.T) {
	t.Parallel()
	for name, cerr := range map[string]error{"failing": errors.New("signal: killed"), "quiet": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			d := &blockingFinish{Reader: strings.NewReader("data"), err: cerr, closing: make(chan struct{})}
			r, err := Decompress(ctx, strings.NewReader("x"), Zstd, 1<<20, WithDecoder(Zstd, func(ctx context.Context, _ io.Reader, _ uint32) (io.ReadCloser, error) {
				d.ctx = ctx
				return d, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			done := readAllAsync(r)
			<-d.closing // the final Read is in the decoder's Close
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("ReadAll = %v, want context.Canceled", err)
			}
			if err := r.Close(); !errors.Is(err, context.Canceled) {
				t.Errorf("Close = %v, want the final Read's context.Canceled", err)
			}
		})
	}
}

// countingSource serves data and counts its reads; with fail set, every read fails once data is gone.
type countingSource struct {
	data  []byte
	reads atomic.Int32
	fail  bool
}

func (c *countingSource) Read(p []byte) (int, error) {
	c.reads.Add(1)
	if len(c.data) == 0 {
		if c.fail {
			return 0, errors.New("network down")
		}
		return 0, io.EOF
	}
	n := copy(p, c.data)
	c.data = c.data[n:]
	return n, nil
}

// swallower is a Decoder that reads its whole input and drops the read's error, as an adapter that loses its copy
// error does, then reports "data" and a clean end. It keeps its input, to read it again after the end.
type swallower struct {
	io.Reader
	in io.Reader
}

func (s *swallower) Close() error { return nil }

func swallow(_ context.Context, r io.Reader, _ uint32) (io.ReadCloser, error) {
	_, _ = io.ReadAll(r)
	return &swallower{Reader: strings.NewReader("data"), in: r}, nil
}

// TestDecoder_SourceFailureBeatsAnEnd pins that an end a Decoder reports after its source failed is a corrupt stream,
// from the final Read and from Close.
func TestDecoder_SourceFailureBeatsAnEnd(t *testing.T) {
	t.Parallel()
	src := &countingSource{data: []byte("compressed"), fail: true}
	r, err := Decompress(t.Context(), src, Zstd, 1<<20, WithDecoder(Zstd, swallow))
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := io.ReadAll(r)
	cerr := r.Close()
	if rerr != corrupt(Zstd) || cerr != corrupt(Zstd) { //nolint:errorlint // the package's own value
		t.Errorf("ReadAll = %v, Close = %v; want both a corrupt zst stream", rerr, cerr)
	}
}

// TestDecoder_InputSealed pins that a Decoder that has not read all its input, such as a worker still copying it,
// reads it no more once the stream has ended, or once its own setup failed: the boundary answers closed and the
// caller's source is not read.
func TestDecoder_InputSealed(t *testing.T) {
	t.Parallel()
	var d *swallower
	src := &countingSource{data: []byte("compressed")}
	r, err := Decompress(t.Context(), src, Zstd, 1<<20, WithDecoder(Zstd, func(_ context.Context, in io.Reader, _ uint32) (io.ReadCloser, error) {
		if _, err := io.ReadFull(in, make([]byte, 4)); err != nil { // part of its input, as a worker still copying has
			return nil, err
		}
		d = &swallower{Reader: strings.NewReader("data"), in: in}
		return d, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(r); err != nil || string(b) != "data" {
		t.Fatalf("ReadAll = %q, %v; want data", b, err)
	}
	reads := src.reads.Load()
	if n, err := d.in.Read(make([]byte, 8)); n != 0 || err != errClosed { //nolint:errorlint // the package's own value
		t.Errorf("input Read after the end = %d, %v; want 0 and the closed-stream error", n, err)
	}
	if got := src.reads.Load(); got != reads {
		t.Errorf("the source was read %d more times after the end", got-reads)
	}
	_ = r.Close()

	var in io.Reader
	src = &countingSource{data: []byte("compressed")}
	_, err = Decompress(t.Context(), src, Zstd, 1<<20, WithDecoder(Zstd, func(_ context.Context, r io.Reader, _ uint32) (io.ReadCloser, error) {
		in = r
		return nil, errors.New("setup failed")
	}))
	if err == nil {
		t.Fatal("Decompress = nil, want the setup failure")
	}
	if n, err := in.Read(make([]byte, 8)); n != 0 || err != errClosed || src.reads.Load() != 0 { //nolint:errorlint // the package's own value
		t.Errorf("input Read after a failed setup = %d, %v with %d source reads; want 0, closed, none", n, err, src.reads.Load())
	}
}

// TestDecoder_CloseKeepsTheFinalVerdict pins that Close reports the verdict the final Read reached from the decoder's
// Close, which a later cancellation does not change.
func TestDecoder_CloseKeepsTheFinalVerdict(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	_, opt := failingDecoder()
	r, err := Decompress(ctx, strings.NewReader("x"), Zstd, 1<<20, opt)
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := io.ReadAll(r)
	cancel()
	cerr := r.Close()
	want := corrupt(Zstd)
	if rerr != want || cerr != want { //nolint:errorlint // the package's own value
		t.Errorf("ReadAll = %v, Close = %v; want both %v", rerr, cerr, want)
	}
}

// overAndRefused returns n bytes with a dictionary refusal in one Read, or with io.EOF and a refusal from Close.
type overAndRefused struct {
	atClose bool
	n       int
}

func (o *overAndRefused) Read(p []byte) (int, error) {
	k := copy(p, bytes.Repeat([]byte{'a'}, o.n))
	if o.atClose {
		return k, io.EOF
	}
	return k, &LimitError{Limit: MaxDict, At: 1}
}

func (o *overAndRefused) Close() error {
	if o.atClose {
		return &LimitError{Limit: MaxDict, At: 1}
	}
	return nil
}

// TestDecoder_OverrunBeatsADictionaryRefusal pins the byte count's precedence: bytes past maxOut that come with a
// decoder's dictionary refusal, from Read or from the Close at the end, report MaxBytes at maxOut.
func TestDecoder_OverrunBeatsADictionaryRefusal(t *testing.T) {
	t.Parallel()
	for name, atClose := range map[string]bool{"with Read": false, "with Close": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &overAndRefused{n: 20, atClose: atClose}
			dec := func(context.Context, io.Reader, uint32) (io.ReadCloser, error) { return d, nil }
			got, err := decompress(t, []byte("x"), Zstd, 10, WithDecoder(Zstd, dec))
			if !isLimit(err, MaxBytes, 10) || len(got) > 10 {
				t.Errorf("Decompress = %d bytes, %v; want at most 10 and *LimitError{MaxBytes, 10}", len(got), err)
			}
		})
	}
}
