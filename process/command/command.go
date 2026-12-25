// Package command makes an app's calls its commands. The running app serves
// its ordinary list of calls on a socket only its own user can open, and
//
//	app calls              lists them
//	app calls people.make  says what one takes and answers
//	app call people.make '{"name": "Ann"}'
//	app call pictures.save '{"id": 7}' < picture.png
//	app run scan.start     starts a job and waits for its end
//
// reaches every one of them. Nothing is written per call: names, places of
// the fields and permissions come from the app's own OpenAPI description, so
// a new call is a command the same day.
package command

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/process/job"
	"github.com/cplieger/go/process/ownersock"
)

// The exit codes of [Run], part of what an app promises.
const (
	Done       = 0 // the app answered with success
	Refused    = 1 // the app refused, or what "run" or a command of Env.Stopped did failed
	WrongUse   = 2 // the command line is wrong; nothing was sent
	NotReached = 3 // no app answers at the socket; nothing was sent
	NotSure    = 4 // the app failed or gave no answer; look before you repeat
)

const asJSON = "application/json"

// maxInput is the longest input Run reads from a pipe.
const maxInput = 16 << 20

// drain is how long Serve waits for the calls still running at its end.
var drain = 5 * time.Second

// Serve answers h on the socket at path until ctx ends and the calls still
// running are done. It waits five seconds for them; an error then says that
// one still runs, so what it uses must not be closed yet. The directory is made
// for the app's user alone, and a connection from any other user is closed
// before a byte is read. An app that runs foreign code as its own user must
// not call it, that code could use every call: it sets [Env.Open] instead.
func Serve(ctx context.Context, path string, h http.Handler, log *slog.Logger) error {
	return ServeFor(ctx, path, os.Geteuid(), h, log)
}

// ServeFor is Serve for a program of two halves: the user guest may call too,
// see [ownersock.ListenFor]. h must not take every caller for the server
// itself: it gives them no more than the guest may do.
func ServeFor(ctx context.Context, path string, guest int, h http.Handler, log *slog.Logger) error {
	ln, err := ownersock.ListenFor(path, guest, log)
	if err != nil {
		return err
	}
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	drained := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), drain)
		defer cancel()
		err := s.Shutdown(end)
		if err != nil {
			_ = s.Close()
			err = fmt.Errorf("a command still runs: %w", err)
		}
		drained <- err
	})
	if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		stop()
		return err
	}
	return <-drained
}

// Env is where a command reads and writes.
type Env struct {
	In       io.Reader
	Out, Err io.Writer
	Describe []byte // the app's OpenAPI description
	Socket   string // the running app's socket

	// Open runs a call in the command's own process while the app is stopped:
	// always without a Socket, else when no app answers there. It locks and
	// opens the app's files, fails if the app holds them, and returns the calls
	// and what closes the files again. For "run" it also starts the app's jobs.
	Open func(context.Context) (http.Handler, func() error, error)

	// Stopped are commands of the app's own that need the app stopped, such as
	// "restore" (parts/stopped). "calls" lists them too.
	Stopped []Stopped
}

// Stopped is a command that works on the files of a stopped app.
type Stopped struct {
	Name  string
	Args  string // what it takes, for the list, such as "[<copy>]"
	About string
	// Run does it and writes what there is to know to out. It locks the files
	// it changes, and fails if the app holds them. ErrUse says that args are
	// not what it takes.
	Run func(ctx context.Context, args []string, out io.Writer) error
}

// ErrUse is a wrong command line.
var ErrUse = errors.New("wrong use")

// Run is the commands "calls", "call" and "run", and those of e.Stopped; args
// begins with one of them. It returns the exit code. What the app answered goes
// to Out as it came, JSON with a line end behind it; words about the command
// itself go to Err.
func Run(ctx context.Context, e Env, args []string) int {
	calls, err := read(e.Describe)
	if err != nil {
		return e.fail(WrongUse, "the app's description cannot be read: %v", err)
	}
	switch {
	case len(args) == 1 && args[0] == "calls":
		return e.list(calls)
	case len(args) == 2 && args[0] == "calls":
		return e.explain(calls, args[1])
	case (len(args) == 2 || len(args) == 3) && args[0] == "call":
		w := &way{Env: e}
		return w.end(w.call(ctx, calls, args[1:], e.Out))
	case (len(args) == 2 || len(args) == 3) && args[0] == "run":
		w := &way{Env: e}
		return w.end(w.run(ctx, calls, args[1:]))
	}
	if len(args) > 0 {
		if i := slices.IndexFunc(e.Stopped, func(s Stopped) bool { return s.Name == args[0] }); i >= 0 {
			return e.stopped(ctx, e.Stopped[i], args[1:])
		}
	}
	return e.fail(WrongUse, "use: calls | calls <name> | call <name> ['{json}' | -] | run <name> ['{json}' | -]%s", e.others())
}

func (e Env) stopped(ctx context.Context, s Stopped, args []string) int {
	err := s.Run(ctx, args, e.Out)
	switch {
	case errors.Is(err, ErrUse):
		return e.fail(WrongUse, "use: %s %s", s.Name, s.Args)
	case err != nil:
		return e.fail(Refused, "%s: %v", s.Name, err)
	}
	return Done
}

func (e Env) others() string {
	var names strings.Builder
	for _, s := range e.Stopped {
		names.WriteString(strings.TrimRight(" | "+s.Name+" "+s.Args, " "))
	}
	return names.String()
}

func (e Env) fail(code int, format string, args ...any) int {
	fmt.Fprintf(e.Err, format+"\n", args...)
	return code
}

func (e Env) list(calls []call) int {
	for _, c := range calls {
		fmt.Fprintf(e.Out, "%s\t%s\t%s\n", c.Name, c.Permission, c.About)
	}
	for _, s := range e.Stopped {
		fmt.Fprintf(e.Out, "%s\tapp stopped\t%s\n", strings.TrimSpace(s.Name+" "+s.Args), s.About)
	}
	return Done
}

func (e Env) explain(calls []call, name string) int {
	c, ok := find(calls, name)
	if !ok {
		return e.unknown(calls, name)
	}
	out, err := json.MarshalIndent(c.explain(), "", "  ")
	if err != nil {
		return e.fail(WrongUse, "%v", err)
	}
	fmt.Fprintf(e.Out, "%s\n", out)
	return Done
}

// unknown names the calls that have the most words in common with a name that
// is none. That name is not said again: it may be a secret in the wrong place.
func (e Env) unknown(calls []call, name string) int {
	var near []string
	most := 1
	for _, c := range calls {
		n := alike(c.Name, name)
		if n > most {
			near, most = nil, n
		}
		if n == most {
			near = append(near, c.Name)
		}
	}
	if near == nil {
		return e.fail(WrongUse, "no such call; \"calls\" lists all")
	}
	return e.fail(WrongUse, "no such call; near it are %s, and \"calls\" lists all", strings.Join(near, ", "))
}

// alike counts the words of a call that stand in a name too, or begin alike.
func alike(call, name string) (n int) {
	words := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return strings.ContainsRune("._-", r) })
	}
	for _, a := range words(call) {
		if slices.ContainsFunc(words(name), func(b string) bool {
			return a == b || min(len(a), len(b)) > 2 && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
		}) {
			n++
		}
	}
	return n
}

// way is where the calls of one command go: to the running app, or to what
// Open gave.
type way struct {
	Env
	calls      http.Handler // nil while Open was not needed
	closeFiles func() error
	reached    bool // the running app has answered, so Open is no way out anymore
	waits      bool // the command stays until the job it starts has ended
}

func (w *way) end(code int) int {
	if w.closeFiles != nil {
		if err := w.closeFiles(); err != nil {
			return w.fail(NotSure, "the app's files did not close well: %v", err)
		}
	}
	return code
}

// run calls what starts a job, waits for the job and gives it as it ended. If
// the app goes away meanwhile it gives what was heard of the job last.
func (w *way) run(ctx context.Context, calls []call, args []string) int {
	if !startsJob(calls, args[0]) {
		return w.fail(WrongUse, "run takes a call that starts a job, such as scan.start")
	}
	w.waits = true
	var heard, answer bytes.Buffer
	var started struct {
		Job job.Job `json:"job"`
	}
	code := w.call(ctx, calls, args, &answer)
	if code == Done && (json.Unmarshal(answer.Bytes(), &started) != nil || started.Job.ID == "") {
		code = w.fail(NotSure, "%s was called, but it starts no job to wait for", args[0])
	}
	for code == Done {
		heard, answer = answer, bytes.Buffer{}
		if code = w.call(ctx, calls, []string{"jobs.wait", `{"id": ` + strconv.Quote(started.Job.ID) + `}`}, &answer); code != Done {
			break
		}
		var over bool
		if over, code = w.ended(answer.Bytes(), started.Job.ID); over {
			break
		}
	}
	if answer.Len() == 0 {
		answer = heard
	}
	if _, err := answer.WriteTo(w.Out); err != nil {
		return w.fail(NotSure, "the answer was not written: %v", err)
	}
	return code
}

// ended reads an answer of jobs.wait: whether the job id is over, and with what
// exit code.
func (w *way) ended(answer []byte, id string) (over bool, code int) {
	var now job.Job
	switch err := json.Unmarshal(answer, &now); {
	case err != nil || now.ID != id || now.State == "":
		return true, w.fail(NotSure, "the app answered something else than the job")
	case !now.State.Ended():
		return false, Done
	case now.State == job.Done || now.State == job.Partly:
		return true, Done
	}
	return true, w.fail(Refused, "the job ended as %s %s", now.State, now.Code)
}

// startsJob reports whether name is a start call of package parts/jobs.
func startsJob(calls []call, name string) bool {
	_, waits := find(calls, "jobs.wait")
	return waits && strings.HasSuffix(name, ".start")
}

func (w *way) call(ctx context.Context, calls []call, args []string, out io.Writer) int {
	c, ok := find(calls, args[0])
	if !ok {
		return w.unknown(calls, args[0])
	}
	input, err := w.input(args[1:])
	if err != nil {
		return w.fail(WrongUse, "%v", err)
	}
	req, err := c.request(ctx, input, w.In)
	if err != nil {
		return w.fail(WrongUse, "%s: %v", c.Name, err)
	}
	if w.Open != nil && !w.waits && startsJob(calls, c.Name) {
		w.Open = func(context.Context) (http.Handler, func() error, error) {
			return nil, nil, fmt.Errorf("no app runs, and the job would end with this command: use \"run %s\"", c.Name)
		}
	}
	status, header, code := w.send(req, out)
	if status == 0 {
		return code
	}
	if strings.HasPrefix(header.Get("Content-Type"), asJSON) {
		fmt.Fprintln(out)
	}
	if tag := header.Get("ETag"); tag != "" && status/100 == 2 && savedWith(calls, c.path) {
		fmt.Fprintf(w.Err, "to save it, send along \"If-Match\": %s\n", strconv.Quote(tag))
	}
	switch {
	case code != Done:
		return code
	case status/100 == 2:
		return Done
	case status/100 == 4:
		return Refused
	}
	return NotSure
}

// savedWith reports whether something at path is saved with the ETag of the last
// read, which stands in no answer but in its header.
func savedWith(calls []call, path string) bool {
	return slices.ContainsFunc(calls, func(c call) bool {
		return c.path == path && slices.ContainsFunc(c.params, func(p param) bool { return p.In == "header" && strings.EqualFold(p.Name, "If-Match") })
	})
}

// input is what a call is given: the JSON on the command line, or with "-" that
// on In.
func (w *way) input(given []string) ([]byte, error) {
	switch {
	case len(given) == 0:
		return []byte("{}"), nil
	case given[0] != "-":
		return []byte(given[0]), nil
	}
	input, err := io.ReadAll(io.LimitReader(w.In, maxInput+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read the input: %w", err)
	}
	if len(input) > maxInput {
		return nil, fmt.Errorf("the input is longer than %d MiB", maxInput>>20)
	}
	return input, nil
}

// send sends req and copies the answer to out. It returns the answer's status
// and header; without a whole answer it has said why and returns the exit code.
func (w *way) send(req *http.Request, out io.Writer) (status int, header http.Header, code int) {
	if w.calls == nil && w.Socket != "" {
		resp, err := ownersock.Client(w.Socket).Do(req) //nolint:gosec // G704: the client reaches the app's socket whatever the address says
		if err == nil {
			w.reached = true
			return w.copy(resp, out)
		}
		if w.Open == nil || w.reached || !errors.Is(err, ownersock.ErrNotReached) {
			return 0, nil, w.unanswered(err)
		}
		// Nothing of req was read, so the calls of Open can have it.
	}
	if w.calls == nil {
		if w.Open == nil {
			return 0, nil, w.fail(NotReached, "the app has no socket")
		}
		h, closeFiles, err := w.Open(req.Context())
		if err != nil {
			return 0, nil, w.fail(NotReached, "%v", err)
		}
		w.calls, w.closeFiles = h, closeFiles
	}
	return w.here(req, out)
}

func (w *way) copy(resp *http.Response, out io.Writer) (status int, header http.Header, code int) {
	defer resp.Body.Close()
	if _, err := io.Copy(out, resp.Body); err != nil {
		return 0, nil, w.fail(NotSure, "the answer broke off: %v", err)
	}
	return resp.StatusCode, resp.Header, Done
}

func (w *way) unanswered(err error) int {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err // without the address, which holds parts of the input
	}
	if errors.Is(err, ownersock.ErrNotReached) && !w.reached {
		return w.fail(NotReached, "%v", err)
	}
	return w.fail(NotSure, "no answer, the app may have ended or refused this user: %v", err)
}

// here serves req in this process, for a stopped app.
func (w *way) here(req *http.Request, out io.Writer) (status int, header http.Header, code int) {
	a := &answer{out: out, header: http.Header{}}
	defer func() {
		if p := recover(); p != nil {
			status, code = 0, w.fail(NotSure, "the call crashed: %s", slogx.Crash(p))
		}
	}()
	if req.Body == nil {
		req.Body = http.NoBody
	}
	req.RemoteAddr, req.RequestURI = "@", req.URL.RequestURI() // as from a socket
	w.calls.ServeHTTP(a, req)
	if a.status == 0 && req.Context().Err() != nil {
		return 0, nil, w.fail(NotSure, "stopped before there was an answer")
	}
	a.WriteHeader(http.StatusOK)
	if a.err != nil {
		return 0, nil, w.fail(NotSure, "the answer broke off: %v", a.err)
	}
	return a.status, a.header, Done
}

// answer is an http.ResponseWriter that writes the body to out.
type answer struct {
	out    io.Writer
	header http.Header
	err    error
	status int
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(status int) {
	if a.status == 0 && status >= 200 {
		a.status = status
	}
}

func (a *answer) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	n, err := a.out.Write(b)
	if err != nil && a.err == nil {
		a.err = err
	}
	return n, err
}

func find(calls []call, name string) (call, bool) {
	i := slices.IndexFunc(calls, func(c call) bool { return c.Name == name })
	if i < 0 {
		return call{}, false
	}
	return calls[i], true
}

// target is where a request goes, put together from its parts.
type target struct {
	path   string // escaped
	query  url.Values
	header http.Header
}

// put sets the parameter p.
func (t *target) put(p param, v any) error {
	texts, err := plain(v)
	if err != nil {
		return fmt.Errorf("%s: %w", p.Name, err)
	}
	switch p.In {
	case "path":
		if len(texts) != 1 || texts[0] == "" || texts[0] == "." || texts[0] == ".." {
			return fmt.Errorf("%s cannot stand in an address", p.Name)
		}
		t.path = strings.ReplaceAll(t.path, "{"+p.Name+"}", url.PathEscape(texts[0]))
	case "query":
		t.query[p.Name] = texts
	case "header":
		t.header[http.CanonicalHeaderKey(p.Name)] = texts
	default:
		return fmt.Errorf("%s belongs into a %s, which a command cannot send", p.Name, p.In)
	}
	return nil
}

// request puts each field of input where the description says it goes: into
// the address, the query, a header, and the rest into the body. A body with a
// field that is also a part of the address is given apart, as "body". A body
// that is no JSON is a file, which comes from in.
func (c call) request(ctx context.Context, input []byte, in io.Reader) (*http.Request, error) {
	fields, err := object(input)
	if err != nil {
		return nil, err
	}
	content, apart := fields["body"]
	if apart = apart && !c.bodyHas("body"); apart {
		delete(fields, "body")
	}
	t, err := c.place(fields, apart)
	if err != nil {
		return nil, err
	}
	isJSON := slices.Contains(c.bodies, asJSON)
	if isJSON && !apart {
		content, fields = fields, nil
	}
	var body io.Reader
	switch {
	case len(fields) > 0:
		err = fmt.Errorf("it does not take %s", strings.Join(slices.Sorted(maps.Keys(fields)), ", "))
	case isJSON:
		var b []byte
		b, err = json.Marshal(content)
		body = bytes.NewReader(b)
		t.header.Set("Content-Type", asJSON)
	case apart:
		err = errors.New("it does not take a body")
	case len(c.bodies) > 0:
		body, err = c.file(in, t.header)
	}
	if err != nil {
		return nil, err
	}
	return t.request(ctx, c.method, body)
}

// place takes the parameters out of fields.
func (c call) place(fields map[string]any, apart bool) (t target, err error) {
	t = target{path: c.path, query: url.Values{}, header: http.Header{}}
	for _, p := range c.params {
		v, given := fields[p.Name]
		if given && !apart && c.bodyHas(p.Name) {
			return t, fmt.Errorf("%s stands in the %s and in the body: give the body apart, {\"%s\": ..., \"body\": {...}}", p.Name, p.In, p.Name)
		}
		delete(fields, p.Name)
		switch {
		case given && v != nil:
			err = t.put(p, v)
		case p.Required:
			err = fmt.Errorf("%s is missing", p.Name)
		}
		if err != nil {
			return t, err
		}
	}
	return t, nil
}

func object(input []byte) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(input))
	d.UseNumber()
	var fields map[string]any
	if err := d.Decode(&fields); err != nil {
		return nil, fmt.Errorf("the input is not a JSON object: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("something stands after the JSON object")
	}
	return fields, nil
}

// file is the body from in, with the type its first bytes show if the call
// takes that one.
func (c call) file(in io.Reader, h http.Header) (io.Reader, error) {
	body := bufio.NewReader(in)
	start, err := body.Peek(512)
	if len(start) == 0 {
		return nil, errors.Join(errors.New("it takes a file: call it with < file"), err)
	}
	kind := c.bodies[0]
	if is, _, _ := strings.Cut(http.DetectContentType(start), ";"); slices.Contains(c.bodies, is) {
		kind = is
	}
	h.Set("Content-Type", kind)
	return body, nil
}

func (t *target) request(ctx context.Context, method string, body io.Reader) (*http.Request, error) {
	u := url.URL{Scheme: "http", Host: "app", RawQuery: t.query.Encode()}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if req.URL.Path, err = url.PathUnescape(t.path); err != nil {
		return nil, err
	}
	req.URL.RawPath = t.path
	req.Header = t.header
	return req, nil
}

// plain is v as the texts an address or a header carries.
func plain(v any) ([]string, error) {
	switch v := v.(type) {
	case string:
		return []string{v}, nil
	case json.Number:
		return []string{v.String()}, nil
	case bool:
		return []string{strconv.FormatBool(v)}, nil
	case []any:
		var all []string
		for _, one := range v {
			t, err := plain(one)
			if err != nil || len(t) != 1 {
				return nil, errors.New("a list here holds plain values only")
			}
			all = append(all, t[0])
		}
		return all, nil
	}
	return nil, errors.New("a plain value is wanted here")
}
