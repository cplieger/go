package serve

import (
	"bufio"
	"net"
	"net/http"
	"time"
)

// stillness is how long the other side may leave a piece of an answer lying.
const stillness = 30 * time.Second

// piece is so much of an answer as must be taken within that time.
const piece = 64 << 10

// patient writes every answer. Whoever never reads would hold a request, and
// with it the end of the app, for ever. And it puts the rules of a page on it
// at the last moment, so that no page drops one unnoticed.
type patient struct {
	http.ResponseWriter
	still        time.Duration
	rules        map[string]string // nil for a call, whose own are stricter
	begun, taken bool
}

func (p *patient) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func (p *patient) begin() {
	if p.begun {
		return
	}
	p.begun = true
	for name, value := range p.rules {
		p.Header().Set(name, value)
	}
}

func (p *patient) WriteHeader(status int) {
	if status >= http.StatusOK || status == http.StatusSwitchingProtocols {
		p.begin()
	}
	p.ResponseWriter.WriteHeader(status)
}

func (p *patient) Write(b []byte) (n int, err error) {
	p.begin()
	for first := true; err == nil && (first || len(b) > 0); first = false {
		some := b[:min(len(b), piece)]
		p.until(p.still)
		var m int
		m, err = p.ResponseWriter.Write(some)
		n, b = n+m, b[m:]
	}
	p.until(0) // whoever makes the next piece may take their time
	return n, err
}

func (p *patient) FlushError() error {
	p.begin()
	p.until(p.still)
	defer p.until(0)
	return http.NewResponseController(p.ResponseWriter).Flush()
}

func (p *patient) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, b, err := http.NewResponseController(p.ResponseWriter).Hijack()
	p.taken = err == nil
	return conn, b, err
}

// until sets when the other side must have taken what is on its way; 0 is
// never.
func (p *patient) until(d time.Duration) {
	var t time.Time
	if d > 0 {
		t = time.Now().Add(d)
	}
	_ = http.NewResponseController(p.ResponseWriter).SetWriteDeadline(t)
}

// patience is the innermost step of a port, below everything that writes.
func (f *front) patience(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := &patient{ResponseWriter: w, still: f.still}
		if !isCall(r) {
			p.rules = f.rules
		}
		defer func() { // what is still in the buffers goes out after this
			if !p.taken {
				p.until(p.still)
			}
		}()
		next.ServeHTTP(p, r)
	})
}
