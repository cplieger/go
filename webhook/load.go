package webhook

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/cplieger/go/core/filesafe"
)

//go:embed templates/*.json
var shipped embed.FS

const (
	maxFile  = 64 << 10
	maxFiles = 100
	ending   = ".json"
)

var filePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}\.json$`)

// ProblemReason says what is wrong with a template file.
type ProblemReason string

// The reasons. The set only grows.
const (
	ProblemUnreadable  ProblemReason = "unreadable"
	ProblemTooLarge    ProblemReason = "too_large"
	ProblemTooMany     ProblemReason = "too_many"
	ProblemFileName    ProblemReason = "file_name"
	ProblemMalformed   ProblemReason = "malformed"
	ProblemVersion     ProblemReason = "version"
	ProblemMissing     ProblemReason = "missing"
	ProblemValue       ProblemReason = "value"
	ProblemUnknownKey  ProblemReason = "unknown_key"
	ProblemUnknownName ProblemReason = "unknown_name"
)

// String returns the reason as a log line shows it, such as "too_large".
func (r ProblemReason) String() string { return string(r) }

// Problem is a template file that is left out, or a folder that cannot be read.
type Problem struct {
	// File is the file's name, "" for the folder itself or for what [WithTemplates] got.
	File string
	// Place is where in the file, as a JSON pointer, or "" for the whole file.
	Place  string
	Reason ProblemReason
}

// LoadOption says which templates come with an app.
type LoadOption func(*loading)

type loading struct {
	app     fs.FS
	shipped []string
	some    bool
}

// WithTemplates adds templates of the app itself, each <id>.json at the top of files, such as
// an embed.FS that [fs.Sub] has opened. One named like a template of the package replaces it.
// A broken one is a [Problem] like any other, and so are files without a template at their top.
// Let a test of the app expect none. The last call counts.
func WithTemplates(files fs.FS) LoadOption {
	return func(l *loading) { l.app = files }
}

// WithShipped leaves of the package's own templates those with these IDs, and with no ID none
// of them. An ID that the package does not have is a [Problem]. The last call counts.
func WithShipped(ids ...string) LoadOption {
	return func(l *loading) { l.shipped, l.some = ids, true }
}

// Load reads the templates that come with the package, those of the app and those
// of the folder dir, one file each. A file of the folder named like one that comes along
// replaces it. When that file is broken, neither is there, and when the folder cannot be read or
// holds more than 100 template files, no template is: nothing is sent in a form nobody
// meant. A dir that is "" or does not exist holds none.
func Load(ctx context.Context, dir string, opts ...LoadOption) (*Templates, []Problem) {
	var l loading
	for _, opt := range opts {
		if opt != nil {
			opt(&l)
		}
	}
	out := &Templates{byID: map[string]*Template{}}
	own, _ := fs.Sub(shipped, "templates")
	bad := out.loadAlong(own) // a test reads each of them, so none is broken here
	if l.some {
		bad = append(bad, out.leave(l.shipped)...)
	}
	if l.app != nil {
		bad = append(bad, out.loadAlong(l.app)...)
	}
	if dir != "" {
		bad = append(bad, out.loadOwn(ctx, dir)...)
	}
	return out, bad
}

// leave takes out every template but these.
func (t *Templates) leave(ids []string) []Problem {
	all := t.byID
	t.byID = map[string]*Template{}
	var bad []Problem
	for _, id := range ids {
		if x := all[id]; x != nil {
			t.byID[id] = x
		} else {
			bad = append(bad, Problem{File: id + ending, Reason: ProblemMissing})
		}
	}
	return bad
}

// loadAlong reads what is compiled into the app. Files that hold no template at their top are
// the wrong ones, such as an embed.FS that is one folder too high, and then no template is there.
func (t *Templates) loadAlong(files fs.FS) []Problem {
	names, _ := fs.Glob(files, "*"+ending)
	if len(names) == 0 {
		clear(t.byID)
		return []Problem{{Reason: ProblemMissing}}
	}
	return t.take(names, false, func(name string) ([]byte, ProblemReason) {
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, ProblemUnreadable
		}
		return b, ""
	})
}

// take puts each of these files in the place of a template of that name. One that is broken
// leaves neither.
func (t *Templates) take(names []string, own bool, read func(name string) ([]byte, ProblemReason)) []Problem {
	var bad []Problem
	for _, name := range names {
		x, p := parseFile(name, read)
		if p != nil {
			delete(t.byID, strings.TrimSuffix(name, ending))
			bad = append(bad, *p)
			continue
		}
		t.put(name, x, own)
	}
	return bad
}

func parseFile(name string, read func(name string) ([]byte, ProblemReason)) (*Template, *Problem) {
	if !filePattern.MatchString(name) {
		return nil, &Problem{File: line(name), Reason: ProblemFileName}
	}
	b, why := read(name)
	if why != "" {
		return nil, &Problem{File: name, Reason: why}
	}
	t, bad := parseTemplate(b)
	if bad != nil {
		return nil, &Problem{File: name, Place: bad.at, Reason: bad.why}
	}
	return t, nil
}

func (t *Templates) put(file string, x *Template, own bool) {
	x.ID, x.Own = strings.TrimSuffix(file, ending), own
	t.byID[x.ID] = x
}

func (t *Templates) loadOwn(ctx context.Context, dir string) []Problem {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// A link that leads nowhere is no missing folder.
		if _, gone := os.Lstat(dir); errors.Is(gone, fs.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		clear(t.byID)
		return []Problem{{Reason: ProblemUnreadable}}
	}
	defer root.Close()
	names, err := jsonFiles(root)
	if err != nil || len(names) > maxFiles {
		clear(t.byID)
		if err == nil {
			return []Problem{{Reason: ProblemTooMany}}
		}
		return []Problem{{Reason: ProblemUnreadable}}
	}
	return t.take(names, true, func(name string) ([]byte, ProblemReason) { return readOwn(ctx, root, name) })
}

// jsonFiles are the names in the folder that end in .json, sorted.
func jsonFiles(root *os.Root) ([]string, error) {
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	all, err := d.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(n string) bool { return !strings.HasSuffix(n, ending) })
	slices.Sort(all)
	return all, nil
}

func readOwn(ctx context.Context, root *os.Root, name string) ([]byte, ProblemReason) {
	f, _, err := filesafe.OpenRegularInRoot(root, name)
	if err != nil {
		return nil, ProblemUnreadable
	}
	defer f.Close()
	b, err := filesafe.ReadBoundedFile(ctx, f, maxFile)
	switch {
	case errors.Is(err, filesafe.ErrFileTooLarge):
		return nil, ProblemTooLarge
	case err != nil:
		return nil, ProblemUnreadable
	}
	return b, ""
}
