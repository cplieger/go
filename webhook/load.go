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
	// File is the file's name in the folder, "" for the folder itself.
	File string
	// Place is where in the file, as a JSON pointer, or "" for the whole file.
	Place  string
	Reason ProblemReason
}

// Load reads the templates that come with the package and those of the folder
// dir, one file each. A file named like one that comes along replaces it. When
// that file is broken, neither is there, and when the folder cannot be read or
// holds more than 100 files, no template is: nothing is sent in a form nobody
// meant. A dir that is "" or does not exist holds none.
func Load(ctx context.Context, dir string) (*Templates, []Problem) {
	out := &Templates{byID: map[string]*Template{}}
	files, _ := fs.ReadDir(shipped, "templates")
	for _, e := range files {
		b, _ := shipped.ReadFile("templates/" + e.Name())
		// A test reads each of them, so none is broken here.
		if t, bad := parseTemplate(b); bad == nil {
			out.put(e.Name(), t, false)
		}
	}
	if dir == "" {
		return out, nil
	}
	bad := out.loadOwn(ctx, dir)
	return out, bad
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
	var bad []Problem
	for _, name := range names {
		x, p := readOwn(ctx, root, name)
		if p != nil {
			delete(t.byID, strings.TrimSuffix(name, ending))
			bad = append(bad, *p)
			continue
		}
		t.put(name, x, true)
	}
	return bad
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

func readOwn(ctx context.Context, root *os.Root, name string) (*Template, *Problem) {
	if !filePattern.MatchString(name) {
		return nil, &Problem{File: line(name), Reason: ProblemFileName}
	}
	f, _, err := filesafe.OpenRegularInRoot(root, name)
	if err != nil {
		return nil, &Problem{File: name, Reason: ProblemUnreadable}
	}
	defer f.Close()
	b, err := filesafe.ReadBoundedFile(ctx, f, maxFile)
	switch {
	case errors.Is(err, filesafe.ErrFileTooLarge):
		return nil, &Problem{File: name, Reason: ProblemTooLarge}
	case err != nil:
		return nil, &Problem{File: name, Reason: ProblemUnreadable}
	}
	t, bad := parseTemplate(b)
	if bad != nil {
		return nil, &Problem{File: name, Place: bad.at, Reason: bad.why}
	}
	return t, nil
}
