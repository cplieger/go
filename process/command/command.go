// Package command makes an app's calls its commands. The running app serves
// its ordinary list of calls on a socket only its own user can open, and
//
//	app calls              lists them
//	app calls people.make  says what one takes and answers
//	app call people.make '{"name": "Ann"}'
//
// reaches every one of them. Nothing is written per call: names, places of
// the fields and permissions come from the app's own OpenAPI description, so
// a new call is a command the same day.
package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/process/ownersock"
)

// The exit codes of [Run], part of what an app promises.
const (
	Done       = 0 // the app answered with success
	Refused    = 1 // the app refused; nothing was done
	WrongUse   = 2 // the command line is wrong; nothing was sent
	NotReached = 3 // no app answers at the socket; nothing was sent
	NotSure    = 4 // the app failed or gave no answer; look before you repeat
)

// maxInput is the longest input Run reads from a pipe.
const maxInput = 16 << 20

// Serve answers h on the socket at path until ctx ends and the calls still
// running are done, five seconds at most. The directory is made
// for the app's user alone, and a connection from any other user is closed
// before a byte is read. An app that runs foreign code as its own user must
// not call it: that code could use every call.
func Serve(ctx context.Context, path string, h http.Handler, log *slog.Logger) error {
	ln, err := ownersock.Listen(ownersock.Config{Path: path, Logger: log})
	if err != nil {
		return err
	}
	s := &http.Server{Handler: h, ConnContext: ownersock.ConnContext, ReadHeaderTimeout: 10 * time.Second}
	drained := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(drained)
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if s.Shutdown(end) != nil {
			_ = s.Close()
		}
	})
	if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		stop()
		return err
	}
	<-drained // the calls still running have ended before the app closes what they use
	return nil
}

// Env is where a command reads and writes.
type Env struct {
	In       io.Reader
	Out, Err io.Writer
	Socket   string // the running app's socket
	Describe []byte // the app's OpenAPI description
}

// Run is the commands "calls" and "call"; args begins with one of them. It
// returns the exit code. What the app answered goes to Out as it came, JSON
// with a line end behind it; words about the command itself go to Err.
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
		return e.call(ctx, calls, args[1:])
	}
	return e.fail(WrongUse, "use: calls | calls <name> | call <name> ['{json}' | -]")
}

func (e Env) fail(code int, format string, args ...any) int {
	fmt.Fprintf(e.Err, format+"\n", args...)
	return code
}

func (e Env) list(calls []call) int {
	for _, c := range calls {
		fmt.Fprintf(e.Out, "%s\t%s\t%s\n", c.Name, c.Permission, c.About)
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

func (e Env) unknown(calls []call, name string) int {
	area, _, _ := strings.Cut(name, ".")
	var near []string
	for _, c := range calls {
		if strings.HasPrefix(c.Name, area+".") {
			near = append(near, c.Name)
		}
	}
	if near != nil {
		return e.fail(WrongUse, "no call %q; there are %s", name, strings.Join(near, ", "))
	}
	return e.fail(WrongUse, "no call %q; \"calls\" lists all", name)
}

func (e Env) call(ctx context.Context, calls []call, args []string) int {
	c, ok := find(calls, args[0])
	if !ok {
		return e.unknown(calls, args[0])
	}
	input := []byte("{}")
	if len(args) == 2 {
		input = []byte(args[1])
		if args[1] == "-" {
			var err error
			if input, err = io.ReadAll(io.LimitReader(e.In, maxInput+1)); err != nil {
				return e.fail(WrongUse, "cannot read the input: %v", err)
			}
			if len(input) > maxInput {
				return e.fail(WrongUse, "the input is longer than %d MiB", maxInput>>20)
			}
		}
	}
	req, err := c.request(ctx, input)
	if err != nil {
		return e.fail(WrongUse, "%s: %v", c.Name, err)
	}
	client := ownersock.Client(e.Socket)
	// A redirect would send the input on to another call.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err // without the address, which holds parts of the input
		}
		oe, ok := errors.AsType[*ownersock.Error](err)
		switch {
		case !ok:
			return e.fail(NotSure, "no answer: %v", err)
		case oe.Code == ownersock.CodePeerRefused:
			// The app may also have ended in the middle of the call.
			return e.fail(NotSure, "%s: %s", oe.Code, oe.Hint)
		}
		return e.fail(NotReached, "%s: %s", oe.Code, oe.Hint)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(e.Out, resp.Body); err != nil {
		return e.fail(NotSure, "the answer broke off: %v", err)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		fmt.Fprintln(e.Out)
	}
	switch resp.StatusCode / 100 {
	case 2:
		return Done
	case 3, 4:
		return Refused
	}
	return NotSure
}

func find(calls []call, name string) (call, bool) {
	i := slices.IndexFunc(calls, func(c call) bool { return c.Name == name })
	if i < 0 {
		return call{}, false
	}
	return calls[i], true
}

// request puts each field of input where the description says it goes: into
// the address, the query, a header, and the rest into the body. A body with a
// field that is also a part of the address is given apart, as "body".
func (c call) request(ctx context.Context, input []byte) (*http.Request, error) {
	d := json.NewDecoder(bytes.NewReader(input))
	d.UseNumber()
	var fields map[string]any
	if err := d.Decode(&fields); err != nil {
		return nil, fmt.Errorf("the input is not a JSON object: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("something stands after the JSON object")
	}
	content, apart := fields["body"]
	if apart = apart && !c.bodyHas("body"); apart {
		delete(fields, "body")
	}
	path, query, header := c.path, url.Values{}, http.Header{}
	for _, p := range c.params {
		v, given := fields[p.Name]
		if given && !apart && c.bodyHas(p.Name) {
			return nil, fmt.Errorf("%s stands in the %s and in the body: give the body apart, {\"%s\": ..., \"body\": {...}}", p.Name, p.In, p.Name)
		}
		delete(fields, p.Name)
		if !given || v == nil {
			if p.Required {
				return nil, fmt.Errorf("%s is missing", p.Name)
			}
			continue
		}
		texts, err := plain(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Name, err)
		}
		switch p.In {
		case "path":
			if len(texts) != 1 || texts[0] == "" || texts[0] == "." || texts[0] == ".." {
				return nil, fmt.Errorf("%s cannot stand in an address", p.Name)
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(texts[0]))
		case "query":
			query[p.Name] = texts
		case "header":
			header[http.CanonicalHeaderKey(p.Name)] = texts
		default:
			return nil, fmt.Errorf("%s belongs into a %s, which a command cannot send", p.Name, p.In)
		}
	}
	var body io.Reader
	switch {
	case c.body == "application/json" && (!apart || len(fields) == 0):
		if !apart {
			content = fields
		}
		b, err := json.Marshal(content)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
		header.Set("Content-Type", c.body)
	case c.body != "" && c.body != "application/json":
		return nil, fmt.Errorf("it takes %s, which a command cannot send yet", c.body)
	case len(fields) > 0:
		names := make([]string, 0, len(fields))
		for n := range fields {
			names = append(names, n)
		}
		slices.Sort(names)
		return nil, fmt.Errorf("it does not take %s", strings.Join(names, ", "))
	}
	u := url.URL{Scheme: "http", Host: "app", RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, c.method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if req.URL.Path, err = url.PathUnescape(path); err != nil {
		return nil, err
	}
	req.URL.RawPath = path
	req.Header = header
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
		return []string{fmt.Sprint(v)}, nil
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
