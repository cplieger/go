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
	mode string
	mu   sync.Mutex
	cmds []*exec.Cmd
}

func (c *childDecoder) decode(r io.Reader, _ uint32) (io.ReadCloser, error) {
	out, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(os.Args[0])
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
	c.mu.Lock()
	c.cmds = append(c.cmds, cmd)
	c.mu.Unlock()
	return &child{cmd: cmd, out: out}, nil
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
	cmd   *exec.Cmd
	out   *os.File
	ended atomic.Bool
}

func (c *child) Read(p []byte) (int, error) {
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

// TestDecoder_ChildCancelled pins that a cancelled context stops a child that never writes, the call returning the
// context's error and the child reaped by the time Close returns.
func TestDecoder_ChildCancelled(t *testing.T) {
	t.Parallel()
	c := &childDecoder{mode: "hang"}
	ctx, cancel := context.WithCancel(t.Context())
	r, err := Decompress(ctx, strings.NewReader("input"), Zstd, 1<<20, WithDecoder(Zstd, c.decode))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, cancel)
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(r)
		done <- err
	}()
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
	return cc, WithDecoder(Zstd, func(io.Reader, uint32) (io.ReadCloser, error) { return cc, nil })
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

// eofOnClose is a decoder stream whose pending Read ends with io.EOF once Close runs, as a killed child's pipe can.
// entered is closed when the first Read starts.
type eofOnClose struct {
	closed  chan struct{}
	entered chan struct{}
	once    sync.Once
	in      sync.Once
}

func (e *eofOnClose) Read([]byte) (int, error) {
	e.in.Do(func() { close(e.entered) })
	<-e.closed
	return 0, io.EOF
}

func (e *eofOnClose) Close() error {
	e.once.Do(func() { close(e.closed) })
	return errors.New("signal: killed")
}

// TestDecoder_CancelEndingInEOF pins that a stream ended by the cancellation's Close is the context's error and no
// complete stream, so Close does not report the killed decoder.
func TestDecoder_CancelEndingInEOF(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	d := &eofOnClose{closed: make(chan struct{}), entered: make(chan struct{})}
	r, err := Decompress(ctx, strings.NewReader("x"), Zstd, 1<<20, WithDecoder(Zstd, func(io.Reader, uint32) (io.ReadCloser, error) { return d, nil }))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		<-d.entered // the Read is pending in the decoder
		cancel()
	}()
	if _, err := io.ReadAll(r); !errors.Is(err, context.Canceled) {
		t.Errorf("ReadAll = %v, want context.Canceled", err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("Close = %v, want nil for a decoder the cancellation closed", err)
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
			dec := func(io.Reader, uint32) (io.ReadCloser, error) { return d, nil }
			got, err := decompress(t, []byte("x"), Zstd, 10, WithDecoder(Zstd, dec))
			if !isLimit(err, MaxBytes, 10) || len(got) > 10 {
				t.Errorf("Decompress = %d bytes, %v; want at most 10 and *LimitError{MaxBytes, 10}", len(got), err)
			}
		})
	}
}
