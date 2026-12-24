package httpcache

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxBytes = 32 << 20

	// entryOverhead is what an entry costs beside its bytes.
	entryOverhead = 512

	// entryShare is the part of the whole one entry may take, so that one large
	// answer does not drive the others out.
	entryShare = 4

	// maxValidator is the longest validator that is sent back: it travels with
	// every later request.
	maxValidator = 1 << 10
)

// Config configures a cache. The zero value is ready to use.
type Config struct {
	// Held are the header fields the app reads from an answer, such as Link. A
	// served answer has them from the kept one where the 304 leaves them out; every
	// other field is the 304's. Set-Cookie is never kept.
	Held []HeldField
	// MaxBytes limits what the cache keeps, 32 MiB for 0; the answer not used for
	// longest goes first. Below 0 it keeps nothing.
	MaxBytes int64
	// FreeNotModified says that the server does not bill a 304 to a request with
	// an Authorization header, for State.Saved.
	FreeNotModified bool
}

// HeldField is a header field a kept answer keeps. When the 304 leaves a Required
// one out, the kept answer is not served and the whole one is fetched: use it for
// a field whose old value would mislead, such as a total.
type HeldField struct {
	Name     string
	Required bool
}

// State counts what a cache did since it was built.
type State struct {
	Hits   int   // reads the kept answer served
	Misses int   // other reads the server answered
	Saved  int   // hits the server did not bill
	Bytes  int64 // what the cache holds now
}

// Cache keeps answers for a client that decodes them itself; see [Cache.Begin].
// It is safe for concurrent use.
type Cache struct {
	index map[string]*list.Element // of *entry
	order *list.List               // the last used first
	held  []HeldField
	max   int64
	free  bool

	mu    sync.Mutex
	state State
	gen   int // counts Clear, so that a read begun before it keeps nothing
}

// New returns a cache.
func New(cfg Config) *Cache {
	c := &Cache{index: map[string]*list.Element{}, order: list.New(), max: cfg.MaxBytes, free: cfg.FreeNotModified}
	if c.max == 0 {
		c.max = defaultMaxBytes
	}
	for _, f := range cfg.Held {
		if http.CanonicalHeaderKey(f.Name) == "Set-Cookie" {
			continue // it is for the one caller that got it
		}
		c.held = append(c.held, HeldField{Name: http.CanonicalHeaderKey(f.Name), Required: f.Required})
	}
	return c
}

// State returns what the cache did and holds.
func (c *Cache) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Clear drops every answer, also for the reads that are under way.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	clear(c.index)
	c.order.Init()
	c.state.Bytes = 0
}

func (c *Cache) generation() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

func (c *Cache) lookup(key string) *entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.index[key]
	if !ok {
		return nil
	}
	e, _ := el.Value.(*entry)
	return e
}

// put replaces what is kept under key by e, or by nothing for a nil e or one that
// is too large. A read of an older generation changes nothing.
func (c *Cache) put(key string, gen int, e *entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	c.drop(c.index[key])
	if e == nil || e.cost() > c.max/entryShare {
		return
	}
	c.index[key] = c.order.PushFront(e)
	c.state.Bytes += e.cost()
	for c.state.Bytes > c.max {
		c.drop(c.order.Back())
	}
}

func (c *Cache) drop(el *list.Element) {
	if el == nil {
		return
	}
	e, _ := c.order.Remove(el).(*entry)
	delete(c.index, e.key)
	c.state.Bytes -= e.cost()
}

// count counts a read the server answered.
func (c *Cache) count(hit, billed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !hit:
		c.state.Misses++
	case c.free && !billed:
		c.state.Hits++
		c.state.Saved++
	default:
		c.state.Hits++
	}
}

// key names a GET by all of it that reaches the server, less the validators the
// cache itself sets, and by variant. It is a digest, so no credential is kept.
func key(variant string, r *http.Request) string {
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	parts := []string{variant, host, r.URL.String()}
	for _, name := range slices.Sorted(maps.Keys(r.Header)) {
		if !isValidator(name) {
			parts = append(parts, name, strconv.Itoa(len(r.Header[name])))
			parts = append(parts, r.Header[name]...)
		}
	}
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write(append(strconv.AppendInt(nil, int64(len(p)), 10), ':'))
		_, _ = h.Write([]byte(p))
	}
	return string(h.Sum(nil))
}

func isValidator(name string) bool {
	name = http.CanonicalHeaderKey(name)
	return name == "If-None-Match" || name == "If-Modified-Since"
}

func hasValidator(h http.Header) bool {
	for name := range h {
		if isValidator(name) {
			return true
		}
	}
	return false
}

// entry is one kept answer. It is never changed, since a reader can have it. Its
// strings are copies: one taken from a response keeps all its headers in memory.
type entry struct {
	fields   http.Header // the held fields it had
	key      string
	etag     string
	modified string
	body     []byte
}

// newEntry is what is kept of an answer with the header h, nil when it has no
// validator or must not be kept.
func newEntry(key string, held []HeldField, h http.Header) *entry {
	e := &entry{key: key, etag: strings.Clone(entityTag(h)), modified: strings.Clone(httpDate(h))}
	if noStore(h) || h.Get("Vary") == "*" || e.etag == "" && e.modified == "" {
		return nil
	}
	e.fields = heldFields(held, h)
	return e
}

func heldFields(held []HeldField, h http.Header) http.Header {
	fields := http.Header{}
	for _, f := range held {
		for _, line := range h[f.Name] {
			fields[f.Name] = append(fields[f.Name], strings.Clone(line))
		}
	}
	return fields
}

func (e *entry) cost() int64 {
	n := entryOverhead + len(e.key) + len(e.etag) + len(e.modified) + len(e.body)
	for name, lines := range e.fields {
		n += len(name)
		for _, line := range lines {
			n += len(line) + 16 // the string's own header
		}
	}
	return int64(n)
}

// servedBy reports whether a 304 with the header h speaks of this entry: it names
// no other version, and leaves no required field out.
func (e *entry) servedBy(held []HeldField, h http.Header) bool {
	for _, f := range held {
		if f.Required && e.fields.Get(f.Name) != "" && len(h[f.Name]) == 0 {
			return false
		}
	}
	weak := func(tag string) string { return strings.TrimPrefix(tag, "W/") }
	if len(h.Values("ETag")) > 0 && weak(entityTag(h)) != weak(e.etag) {
		return false
	}
	now, was := parseTime(h.Get("Last-Modified")), parseTime(e.modified)
	return h.Get("Last-Modified") == "" || e.modified == "" || !now.IsZero() && now.Equal(was)
}

func parseTime(s string) time.Time {
	t, _ := http.ParseTime(s)
	return t
}

// refreshed is the entry after a 304 with the header h, which can bring new values
// for the held fields.
func (e *entry) refreshed(held []HeldField, h http.Header) *entry {
	fresh := *e
	fresh.fields = maps.Clone(e.fields)
	maps.Copy(fresh.fields, heldFields(held, h))
	return &fresh
}

// header is the header of the served answer.
func (e *entry) header(live http.Header) http.Header {
	out := live.Clone()
	for name, lines := range e.fields {
		if len(out[name]) == 0 {
			out[name] = slices.Clone(lines)
		}
	}
	return out
}

func (e *entry) copyBody() []byte { return bytes.Clone(e.body) }

// entityTag returns the ETag when it is one tag, else "": "*" or a list, sent
// back, would match other versions too.
func entityTag(h http.Header) string {
	tags := h.Values("ETag")
	if len(tags) != 1 || len(tags[0]) > maxValidator {
		return ""
	}
	inner, quoted := strings.CutPrefix(strings.TrimPrefix(tags[0], "W/"), `"`)
	inner, closed := strings.CutSuffix(inner, `"`)
	outside := func(r rune) bool { return r < 0x21 || r == '"' || r == 0x7f }
	if !quoted || !closed || strings.ContainsFunc(inner, outside) {
		return ""
	}
	return tags[0]
}

func httpDate(h http.Header) string {
	dates := h.Values("Last-Modified")
	if len(dates) != 1 || len(dates[0]) > maxValidator || parseTime(dates[0]).IsZero() {
		return ""
	}
	return dates[0]
}

func noStore(h http.Header) bool {
	for name, lines := range h {
		if http.CanonicalHeaderKey(name) != "Cache-Control" {
			continue
		}
		for directive := range strings.SplitSeq(strings.Join(lines, ","), ",") {
			if strings.EqualFold(strings.TrimSpace(directive), "no-store") {
				return true
			}
		}
	}
	return false
}
