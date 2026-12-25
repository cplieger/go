// Package measure gives an app the numbers Prometheus reads:
//
//	numbers := measure.New("subflux", version, log)
//	saved := numbers.Counter("saved_total", "Subtitles saved, by site.", measure.Label{Name: "site", Values: sites})
//	saved.Add(1, "opensubtitles") // subflux_saved_total{site="opensubtitles"}
//	http.Handle("/metrics", numbers)
//
// Whoever can read the page sees every label, so none may hold a name, a
// title or an address. A number is made once, when the app starts; a wrong
// name, one that stands twice, or a wrong number of label values is a mistake
// in the program and panics.
package measure

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/core/slogx"
)

// Label is one label of a number. If all labels of a Counter or a Histogram
// list the Values they can have, each combination shows from the start, so
// that an alarm sees the first failure too.
type Label struct {
	Name   string
	Values []string
}

// Registry holds an app's numbers and answers them over HTTP.
type Registry struct {
	app    string
	log    *slog.Logger
	page   sync.Mutex // one reader after the other
	mu     sync.Mutex
	all    []*family
	reads  []read
	readOK *Gauge
}

type read struct {
	name string
	do   func(context.Context) error
}

// family is all series of one name.
type family struct {
	log    *slog.Logger
	name   string
	help   string
	kind   string
	labels []Label
	bounds []float64 // of a histogram
	mu     sync.Mutex
	series map[string]*series
}

type series struct {
	labels string // as the page shows them
	value  float64
	counts []uint64 // of a histogram, one for each bound
	count  uint64
}

// New returns the numbers of an app. Each name gets app and "_" in front.
// version shows in app_build_info. The process's own numbers come with it.
func New(app, version string, log *slog.Logger) *Registry {
	r := &Registry{app: app, log: log}
	r.Gauge("build_info", "The running version.", Label{Name: "version"}).Set(1, version)
	r.readOK = r.Gauge("read_ok", "1 if these numbers could be read just now, 0 if they are from before.", Label{Name: "numbers"})
	return r
}

var goodName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func (r *Registry) add(kind, name, help string, bounds []float64, labels []Label) *family {
	f := &family{log: r.log, name: r.app + "_" + name, help: help, kind: kind, bounds: bounds, labels: labels, series: map[string]*series{}}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !goodName.MatchString(f.name) || slices.ContainsFunc(r.all, func(o *family) bool { return o.name == f.name }) {
		panic(fmt.Sprintf("measure: %q is no good name or stands twice", f.name))
	}
	for _, l := range labels {
		if !goodName.MatchString(l.Name) || l.Name == "le" {
			panic(fmt.Sprintf("measure: %s: %q is no good label", f.name, l.Name))
		}
	}
	r.all = append(r.all, f)
	return f
}

// Counter is a number that only grows.
type Counter struct{ f *family }

// Counter makes one; by custom its name ends in _total.
func (r *Registry) Counter(name, help string, labels ...Label) *Counter {
	c := &Counter{r.add("counter", name, help, nil, labels)}
	c.f.seed(nil)
	return c
}

// Add adds n, which must not be negative.
func (c *Counter) Add(n float64, values ...string) {
	if n >= 0 {
		c.f.change(values, func(s *series) { s.value += n })
	}
}

// Set sets a total that is kept elsewhere, such as in the store. Do not use
// it on one that Add counts.
func (c *Counter) Set(total float64, values ...string) {
	c.f.change(values, func(s *series) { s.value = total })
}

// Gauge is a number that goes up and down. It shows once it was set.
type Gauge struct{ f *family }

// Gauge makes one.
func (r *Registry) Gauge(name, help string, labels ...Label) *Gauge {
	return &Gauge{r.add("gauge", name, help, nil, labels)}
}

// Set sets it.
func (g *Gauge) Set(v float64, values ...string) {
	g.f.change(values, func(s *series) { s.value = v })
}

// SetTime sets it to t in Unix seconds; the name should end in
// _timestamp_seconds.
func (g *Gauge) SetTime(t time.Time, values ...string) {
	g.Set(float64(t.UnixMilli())/1000, values...)
}

// Only sets it to 1 for these values and to 0 for every other value of the
// last label, which must list its Values: the one state of many.
func (g *Gauge) Only(values ...string) {
	g.f.check(values)
	last := len(g.f.labels) - 1
	g.f.mu.Lock()
	defer g.f.mu.Unlock()
	for _, v := range g.f.labels[last].Values {
		g.f.get(append(slices.Clone(values[:last]), v)).value = 0
	}
	g.f.get(values).value = 1
}

// Replace puts what fill sets in place of everything there was, in one step.
// It is for numbers that come and go, such as one for each open problem.
func (g *Gauge) Replace(fill func(set func(v float64, values ...string))) {
	fresh := &family{log: g.f.log, name: g.f.name, labels: g.f.labels, series: map[string]*series{}}
	fill((&Gauge{fresh}).Set)
	g.f.mu.Lock()
	defer g.f.mu.Unlock()
	g.f.series = fresh.series
}

// Histogram counts how many of its values are at or below each bound.
type Histogram struct{ f *family }

// Seconds are bounds for the time a request or a short work takes.
var Seconds = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300}

// Histogram makes one. The bounds must grow.
func (r *Registry) Histogram(name, help string, bounds []float64, labels ...Label) *Histogram {
	h := &Histogram{r.add("histogram", name, help, slices.Clone(bounds), labels)}
	h.f.seed(nil)
	return h
}

// Observe counts v.
func (h *Histogram) Observe(v float64, values ...string) {
	h.f.change(values, func(s *series) {
		s.value += v
		s.count++
		for i, b := range h.f.bounds {
			if v <= b {
				s.counts[i]++
			}
		}
	})
}

// Requests makes the two numbers every web app has, http_requests_total and
// http_request_duration_seconds, and returns what counts one request, for
// serve.Config.Count. route must be the address as the app wrote it, with its
// placeholders, never as it was asked for.
func (r *Registry) Requests() func(method, route string, status int, took time.Duration) {
	n := r.Counter("http_requests_total", "Answered requests.", Label{Name: "method"}, Label{Name: "path"}, Label{Name: "status"})
	d := r.Histogram("http_request_duration_seconds", "How long answers took.", Seconds)
	known := []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	return func(method, route string, status int, took time.Duration) {
		if !slices.Contains(known, method) {
			method = "other" // a caller can invent as many as they like
		}
		n.Add(1, method, route, strconv.Itoa(status))
		d.Observe(took.Seconds())
	}
}

// Read has do called each time somebody asks for the page, to set the numbers
// that are not counted as they happen. When it fails, what it has not set
// stays as it was and app_read_ok{numbers="name"} is 0.
func (r *Registry) Read(name string, do func(context.Context) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, read{name, do})
}

// many is the number of series of one name that is surely a mistake.
const many = 2000

func (f *family) check(values []string) {
	if len(values) != len(f.labels) {
		panic(fmt.Sprintf("measure: %s has %d labels, not %d", f.name, len(f.labels), len(values)))
	}
}

// change changes the series with these label values.
func (f *family) change(values []string, change func(*series)) {
	f.check(values)
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.get(values))
}

// get returns the series with these label values, which it makes if needed.
// The caller holds mu.
func (f *family) get(values []string) *series {
	key := strings.Join(values, "\xff")
	s := f.series[key]
	if s == nil {
		s = &series{labels: f.show(values), counts: make([]uint64, len(f.bounds))}
		f.series[key] = s
		if len(f.series) == many {
			f.log.Warn("a number has very many label values, look for one that never repeats", "name", f.name, "series", many)
		}
	}
	return s
}

// seed makes a series for each combination of the values the labels list, if
// all of them do.
func (f *family) seed(values []string) {
	if len(values) == len(f.labels) {
		f.change(values, func(*series) {})
		return
	}
	for _, v := range f.labels[len(values)].Values {
		f.seed(append(slices.Clone(values), v))
	}
}

var escape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func (f *family) show(values []string) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = f.labels[i].Name + `="` + escape.Replace(strings.ToValidUTF8(v, "\uFFFD")) + `"`
	}
	return strings.Join(parts, ",")
}

// ServeHTTP answers all numbers in Prometheus' text format 0.0.4.
func (r *Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.page.Lock()
	defer r.page.Unlock()
	r.mu.Lock()
	reads, all := slices.Clone(r.reads), slices.Clone(r.all)
	r.mu.Unlock()
	for _, one := range reads {
		ok := 1.0
		if err := one.safely(req.Context()); err != nil {
			ok = 0
			r.log.Warn("numbers could not be read, the page shows them as they were", "numbers", one.name, "error", err)
		}
		r.readOK.Set(ok, one.name)
	}
	var page []byte
	for _, f := range all {
		page = f.write(page)
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write(process(page))
}

func (r read) safely(ctx context.Context) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = errors.New("it crashed: " + slogx.Crash(p))
		}
	}()
	return r.do(ctx)
}

func (f *family) write(page []byte) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.series) == 0 {
		return page
	}
	page = head(page, f.name, f.help, f.kind)
	for _, key := range slices.Sorted(maps.Keys(f.series)) {
		s := f.series[key]
		if f.kind != "histogram" {
			page = line(page, f.name, s.labels, s.value)
			continue
		}
		with := s.labels
		if with != "" {
			with += ","
		}
		for i, b := range f.bounds {
			page = line(page, f.name+"_bucket", with+`le="`+number(b)+`"`, float64(s.counts[i]))
		}
		page = line(page, f.name+"_bucket", with+`le="+Inf"`, float64(s.count))
		page = line(page, f.name+"_sum", s.labels, s.value)
		page = line(page, f.name+"_count", s.labels, float64(s.count))
	}
	return page
}

func head(page []byte, name, help, kind string) []byte {
	return fmt.Appendf(page, "# HELP %s %s\n# TYPE %s %s\n", name, strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(help), name, kind)
}

func line(page []byte, name, labels string, v float64) []byte {
	if labels != "" {
		labels = "{" + labels + "}"
	}
	return fmt.Appendf(page, "%s%s %s\n", name, labels, number(v))
}

// number writes v as Prometheus reads it; +Inf, -Inf and NaN too.
func number(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
