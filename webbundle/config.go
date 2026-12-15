package webbundle

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cplieger/go/httpserver/v3"
)

const (
	maxEntries = 32
	maxOutput  = 64 << 20

	// bundleURLs is the define every module entry reads its classic entries'
	// served URLs from.
	bundleURLs = "BUNDLE_URLS"

	// cpBuild is the global Build declares atop the precache entry's output;
	// precacheURL is the literal URL ui's controller registers the worker at.
	cpBuild     = "CP_BUILD"
	precacheURL = "/sw.js"

	jsExt  = ".js"
	cssExt = ".css"

	defaultPagesFile  = "pages.gen.ts"
	defaultCorpusFile = "pages.corpus.gen.json"
)

var defaultPackages = []string{"@cplieger/*"}

// build is a checked Config: absolute Src and Out, defaults filled in, and
// each entry's path in the slash form esbuild's metafile names it by.
type build struct {
	define     map[string]string
	shortcuts  map[string]svgArt // each shortcut's ui icon, checked, by Icon
	theme      ThemeColor
	manifest   Manifest
	src        string
	out        string
	apiPrefix  string
	pagesFile  string
	corpusFile string
	shells     []string
	entries    []Entry
	rules      []closureRules // each entry's Forbid and Allow, by index
	pages      []Page
	packages   []string
	brand      brandArt
}

func newBuild(c *Config) (*build, error) {
	if c.Src == "" {
		return nil, errors.New("webbundle: Config.Src is empty")
	}
	if c.Out == "" {
		return nil, errors.New("webbundle: Config.Out is empty")
	}
	src, err := srcDir("Config.Src", c.Src)
	if err != nil {
		return nil, err
	}
	out, err := filepath.Abs(c.Out)
	if err != nil {
		return nil, fmt.Errorf("webbundle: Config.Out: %w", osErr(err))
	}
	if info, lerr := os.Lstat(out); lerr == nil && !info.IsDir() {
		return nil, errors.New("webbundle: Config.Out is not a directory")
	}
	if out, err = resolveExisting(out); err != nil {
		return nil, fmt.Errorf("webbundle: Config.Out: %w", osErr(err))
	}
	if filepath.Dir(out) == out {
		return nil, errors.New("webbundle: Config.Out is the root of its volume; Build clears Out, so it is a directory of its own")
	}
	if overlap(src, out) {
		return nil, errors.New("webbundle: Config.Out and Config.Src overlap; Build clears Out, so it sits beside Src")
	}
	b := &build{
		src:        src,
		out:        out,
		apiPrefix:  c.APIPrefix,
		pages:      slices.Clone(c.Pages),
		shells:     orDefault(c.Shells, []string{httpserver.DefaultShell}),
		packages:   orDefault(c.Packages, defaultPackages),
		pagesFile:  cmpOr(c.PagesFile, defaultPagesFile),
		corpusFile: cmpOr(c.PageCorpusFile, defaultCorpusFile),
		define:     maps.Clone(c.Define),
		theme:      c.ThemeColor,
		manifest:   c.Manifest,
	}
	for _, check := range []func() error{
		func() error { return b.checkEntries(c.Entries) },
		func() error { return checkDefine(c.Define) },
		func() error { return b.checkShells(c.Pages) },
		b.checkFiles,
		b.checkClosureItems,
		func() error { return b.checkBrand(&c.Brand) },
		func() error { return checkThemeColor(&c.ThemeColor) },
		func() error { return checkManifest(&c.Manifest) },
		b.checkShortcutIcons,
	} {
		if err := check(); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// srcDir returns Src absolute with every symlink resolved: esbuild names
// each input by its real path relative to its working directory, so a
// symlink in Src's own path would put every input outside it.
func srcDir(field, name string) (string, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", fmt.Errorf("webbundle: %s: %w", field, osErr(err))
	}
	info, err := os.Stat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("webbundle: %s does not exist", field)
	case err != nil:
		return "", fmt.Errorf("webbundle: %s: %w", field, osErr(err))
	case !info.IsDir():
		return "", fmt.Errorf("webbundle: %s is not a directory", field)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("webbundle: %s: %w", field, osErr(err))
	}
	return resolved, nil
}

// resolveExisting resolves the symlinks of p's longest existing prefix and
// joins the rest back, so a p that does not exist yet still compares with
// resolved paths.
func resolveExisting(p string) (string, error) {
	for d := p; ; d = filepath.Dir(d) {
		resolved, err := filepath.EvalSymlinks(d)
		switch {
		case err == nil:
			rest, rerr := filepath.Rel(d, p)
			return filepath.Join(resolved, rest), rerr
		case !errors.Is(err, fs.ErrNotExist):
			return "", err
		case filepath.Dir(d) == d:
			return p, nil
		}
	}
}

// within reports whether p is dir or inside it.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

// overlap reports whether a and b are one directory or one holds the other.
// Paths alone miss an alias, such as Web for web on a case-insensitive
// volume or a bind mount, so each is also compared by file identity with
// the other and its existing ancestors.
func overlap(a, b string) bool {
	return within(a, b) || within(b, a) || ancestorOf(a, b) || ancestorOf(b, a)
}

// ancestorOf reports whether dir exists and is p or one of p's existing
// ancestors, compared by os.SameFile.
func ancestorOf(dir, p string) bool {
	di, err := os.Stat(dir)
	if err != nil {
		return false
	}
	for d := p; ; d = filepath.Dir(d) {
		if info, err := os.Stat(d); err == nil && os.SameFile(di, info) {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

func orDefault(v, def []string) []string {
	if v == nil {
		return slices.Clone(def)
	}
	return slices.Clone(v)
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func (b *build) checkEntries(entries []Entry) error {
	if len(entries) > maxEntries {
		return fmt.Errorf("webbundle: %d entries, more than %d", len(entries), maxEntries)
	}
	logical := map[string]bool{}
	for _, e := range entries {
		p, err := b.srcFile("entry", e.Path)
		if err != nil {
			return err
		}
		if err := checkEntryName(&e); err != nil {
			return err
		}
		if err := checkEntryKind(&e, p); err != nil {
			return err
		}
		l := logicalPath(&e)
		if logical[l] {
			return fmt.Errorf("webbundle: two entries are %s", l)
		}
		logical[l] = true
		e.Path, e.Forbid, e.Allow = p, slices.Clone(e.Forbid), slices.Clone(e.Allow)
		b.entries = append(b.entries, e)
	}
	if err := checkEntryURLs(b.entries); err != nil {
		return err
	}
	return checkPrecache(b.entries)
}

// checkPrecache refuses Precache on any entry but the one at precacheURL;
// checkEntryURLs, which runs first, keeps a URL to one classic entry.
func checkPrecache(entries []Entry) error {
	for _, e := range entries {
		if e.Precache && e.URL != precacheURL {
			return fmt.Errorf("webbundle: %s entry %q at URL %q has Precache; the precache entry is a classic entry at URL %q, the URL ui's controller registers", e.Kind, e.Name, e.URL, precacheURL)
		}
	}
	return nil
}

// checkEntryURLs refuses a URL that is not one file "/<file>.js" at the
// root, one on an entry that is not Classic, and one equal, ignoring case,
// to another entry's URL or logical path: two files whose names differ only
// in case are one file on a case-insensitive file system, and a shell's
// logical path would name the other entry.
func checkEntryURLs(entries []Entry) error {
	taken := map[string]string{}
	for _, e := range entries {
		taken[strings.ToLower(logicalPath(&e))] = fmt.Sprintf("%s entry %q", e.Kind, e.Name)
	}
	for _, e := range entries {
		if e.URL == "" {
			continue
		}
		if e.Kind != Classic {
			return fmt.Errorf("webbundle: %s entry %q has URL %q; only a classic entry, a script with its whole closure, is written at a URL of its own", e.Kind, e.Name, e.URL)
		}
		if !rootScriptURL(e.URL) {
			return fmt.Errorf("webbundle: classic entry %q has URL %q; a URL is \"/<file>.js\" at the root, the file name of ASCII letters, digits, '-', '.', '_' and '~', not starting with '.'", e.Name, e.URL)
		}
		key := strings.ToLower(e.URL)
		if other, ok := taken[key]; ok && key != strings.ToLower(logicalPath(&e)) {
			return fmt.Errorf("webbundle: classic entry %q has URL %q, which is also %s", e.Name, e.URL, other)
		}
		taken[key] = fmt.Sprintf("the URL of classic entry %q", e.Name)
	}
	return nil
}

// rootScriptURL reports whether u is "/<file>.js", the file name of URL
// unreserved characters (RFC 3986 section 2.3), so it is served at u as
// written, and not a dot-file, which httpserver.ReadBundle refuses.
func rootScriptURL(u string) bool {
	name, ok := strings.CutPrefix(u, "/")
	stem, js := strings.CutSuffix(name, jsExt)
	if !ok || !js || stem == "" || name[0] == '.' {
		return false
	}
	for _, r := range name {
		if !unreserved(r) {
			return false
		}
	}
	return true
}

func unreserved(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-._~", r)
}

// checkEntryName keeps a logical name an identifier: a module reads a classic
// entry's URL as BUNDLE_URLS.<Name>, a dotted define esbuild refuses for any
// other name, and the same name is the file name "/<Name>.js".
func checkEntryName(e *Entry) error {
	if e.Name == "" {
		return fmt.Errorf("webbundle: entry %s has no name", e.Path)
	}
	for i, r := range e.Name {
		if (r < 'a' || r > 'z') && (i == 0 || (r < '0' || r > '9') && r != '_') {
			return fmt.Errorf("webbundle: entry name %q holds %q; a name is a lower-case letter, then lower-case letters, digits and '_', so BUNDLE_URLS.<name> reads it", e.Name, r)
		}
	}
	return nil
}

func checkEntryKind(e *Entry, p string) error {
	css := path.Ext(p) == cssExt
	switch e.Kind {
	case Module, Classic:
		if css {
			return fmt.Errorf("webbundle: %s entry %q is a stylesheet, %s; make it a Style entry", e.Kind, e.Name, e.Path)
		}
	case Style:
		if !css {
			return fmt.Errorf("webbundle: style entry %q is %s, not a .css file", e.Name, e.Path)
		}
	default:
		return fmt.Errorf("webbundle: entry %q (%s) has kind %q, not module, classic or style", e.Name, e.Path, e.Kind)
	}
	return nil
}

func logicalPath(e *Entry) string {
	if e.Kind == Style {
		return "/" + e.Name + cssExt
	}
	return "/" + e.Name + jsExt
}

func checkDefine(define map[string]string) error {
	for name, value := range define {
		if name == bundleURLs || strings.HasPrefix(name, bundleURLs+".") {
			return fmt.Errorf("webbundle: define %s is Build's own: it holds the classic entries' URLs", name)
		}
		if name == cpBuild || strings.HasPrefix(name, cpBuild+".") {
			return fmt.Errorf("webbundle: define %s is Build's own: it opens the precache entry's output", name)
		}
		if !json.Valid([]byte(value)) {
			return fmt.Errorf("webbundle: define %s is %q, not a JSON value", name, value)
		}
	}
	return nil
}

func (b *build) checkShells(pages []Page) error {
	if !slices.Contains(b.shells, httpserver.DefaultShell) {
		return fmt.Errorf("webbundle: Config.Shells has no %s, the shell httpserver.SPA answers a path that is no page with", httpserver.DefaultShell)
	}
	seen := map[string]bool{}
	for _, s := range b.shells {
		if strings.ContainsAny(s, `/\`) || strings.HasPrefix(s, ".") || path.Ext(s) != ".html" || s == ".html" {
			return fmt.Errorf("webbundle: shell %q is not an .html file name at Src's root", s)
		}
		if seen[s] {
			return fmt.Errorf("webbundle: shell %s is listed twice", s)
		}
		seen[s] = true
		if _, err := b.srcFile("shell", s); err != nil {
			return err
		}
	}
	for _, p := range pages {
		shell := cmpOr(p.Shell, httpserver.DefaultShell)
		if !seen[shell] {
			return fmt.Errorf("webbundle: page %q answers with %s, which Config.Shells does not list", p.Name, shell)
		}
	}
	return nil
}

func (b *build) checkFiles() error {
	for _, f := range []struct{ field, name string }{{"PagesFile", b.pagesFile}, {"PageCorpusFile", b.corpusFile}} {
		if !filepath.IsLocal(filepath.FromSlash(f.name)) {
			return fmt.Errorf("webbundle: Config.%s %q is not a path under Src", f.field, f.name)
		}
	}
	for _, p := range b.packages {
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("webbundle: Config.Packages holds %q: %w", p, err)
		}
	}
	return nil
}

// srcFile checks that name, a slash path, is a regular file under Src and
// returns its slash path under Src with every symlink resolved, the path
// esbuild's metafile names it by (a pnpm package directory is a symlink into
// node_modules/.pnpm). A symlink leading out of Src is refused: its bytes
// would ship.
func (b *build) srcFile(what, name string) (string, error) {
	clean := path.Clean(filepath.ToSlash(name))
	if name == "" || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", fmt.Errorf("webbundle: %s %q is not a path under Src", what, name)
	}
	full := filepath.Join(b.src, filepath.FromSlash(clean))
	info, err := os.Stat(full)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("webbundle: %s %s does not exist under Src", what, name)
	case err != nil:
		return "", fmt.Errorf("webbundle: %s %s: %w", what, name, osErr(err))
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("webbundle: %s %s is not a regular file", what, name)
	}
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", fmt.Errorf("webbundle: %s %s: %w", what, name, osErr(err))
	}
	rel, err := filepath.Rel(b.src, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("webbundle: %s %s is a link to %s, outside Src", what, name, fromDir(b.src, resolved))
	}
	return filepath.ToSlash(rel), nil
}
