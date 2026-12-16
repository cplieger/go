package unpack

import (
	"io"
	"sync/atomic"
)

// budget is one call's spend against its bounds, and the only way the call reads past its input: the decoded stream
// is read through its meter, which charges every byte a decoder produced before it looks at any failure that came
// with them.
//
// It is also the call's one error projection. Every reader it hands out returns only io.EOF itself, the context's
// error, a *LimitError it raised or a corrupt stream; project turns any other error, whatever a source, a [Decoder]
// or a standard library decoder returned, into one of those and drops it.
type budget struct {
	ctxErr   func() error
	fault    atomic.Pointer[LimitError] // the first limit this budget raised; a decoder's Close may raise one too
	maxBytes int64
	f        Format
	streamed int64
}

// project is err, which a source or a decoder returned, as the call reports it: the context's error once the context
// is done, else the limit this budget raised beneath the decoder, else a corrupt stream. err itself is never
// inspected and is dropped, so no foreign text, type or method reaches the caller.
func (b *budget) project(error) error {
	if cerr := b.ctxErr(); cerr != nil {
		return cerr
	}
	if le := b.fault.Load(); le != nil {
		c := *le // a copy: the caller may change the one it gets
		return &c
	}
	return corrupt(b.f)
}

// limit raises the crossing of l, configured at at, and records it for project; the first limit raised wins.
func (b *budget) limit(l Limit, at int64) error {
	b.fault.CompareAndSwap(nil, &LimitError{Limit: l, At: at})
	return b.project(nil)
}

// overrun raises the meter's crossing of l at at over a limit the decoder raised in the same read: the bytes came
// first, so they decide. No earlier read can have raised one, since the stream returns its first error ever after.
func (b *budget) overrun(l Limit, at int64) error {
	b.fault.Store(&LimitError{Limit: l, At: at})
	return b.project(nil)
}

// input is src, the caller's source, read so that each read checks the call's context before and after it, and so
// that only io.EOF itself ends it: any other error src returns, one wrapping io.EOF or the source's own cancellation
// included, is a corrupt stream, and no byte that came with it is used. A read already blocked in src returns only
// when src does. It touches no budget state, so a decoder may read it from a goroutine of its own.
func (b *budget) input(src io.Reader) io.Reader { return &ingress{r: src, ctxErr: b.ctxErr, f: b.f} }

// stream meters the decoded stream against MaxBytes.
func (b *budget) stream(r io.Reader) io.Reader {
	return &meter{r: r, b: b, total: &b.streamed, limit: MaxBytes, at: b.maxBytes}
}

// meter counts the bytes read through it into total, failing past at, and projects every error but io.EOF. total
// never passes at, so it cannot wrap whatever at is.
type meter struct {
	r       io.Reader
	b       *budget
	total   *int64
	at      int64
	limit   Limit
	crossed bool
}

// Read returns no data with the limit error: io.ReadFull drops an error that arrives with the bytes it asked for, so
// the limit would pass unseen. The bytes a read returns are charged before its error is looked at, so a stream that
// overruns the limit and is corrupt, or also over its dictionary, reports this limit. The context is checked after
// the read before anything else, so a cancellation wins over the end or the overrun that read produced. The probe
// byte past the room may land in p, which io.Reader lets a Read use; it is never counted in n.
func (m *meter) Read(p []byte) (int, error) {
	if err := m.b.ctxErr(); err != nil {
		return 0, err
	}
	if m.crossed {
		return 0, m.b.limit(m.limit, m.at)
	}
	room := m.at - *m.total
	if int64(len(p)) > room {
		p = p[:room+1] // one byte past the room tells an overrun from a stream that ends at the limit
	}
	n, err := m.r.Read(p)
	if cerr := m.b.ctxErr(); cerr != nil {
		return 0, cerr
	}
	if int64(n) > room {
		m.crossed = true
		return 0, m.b.overrun(m.limit, m.at)
	}
	*m.total += int64(n)
	if err == nil || end(err) {
		return n, err
	}
	return 0, m.b.project(err)
}

// ingress is budget.input's reader.
type ingress struct {
	r      io.Reader
	ctxErr func() error
	f      Format
}

func (g *ingress) Read(p []byte) (int, error) {
	if err := g.ctxErr(); err != nil {
		return 0, err
	}
	n, err := g.r.Read(p)
	if cerr := g.ctxErr(); cerr != nil {
		return 0, cerr
	}
	if err == nil || end(err) {
		return n, err
	}
	return 0, corrupt(g.f)
}
