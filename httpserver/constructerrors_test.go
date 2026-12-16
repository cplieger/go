package httpserver_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/cplieger/go/httpserver/v3"
)

// canary is in every refused value and every failing path below; no
// construction error may carry it.
const canary = "canary7Q"

// readFailFS is tree, but reading the file fail answers err; with open set,
// opening it does. Without open, opening and stating fail still work, so the
// refusal comes from the read.
type readFailFS struct {
	tree fstest.MapFS
	err  error
	fail string
	open bool
}

func (f readFailFS) Open(name string) (fs.File, error) {
	if name == f.fail && f.open {
		return nil, f.err
	}
	file, err := f.tree.Open(name)
	if err != nil || name != f.fail {
		return file, err
	}
	return readFailFile{File: file, err: f.err}, nil
}

type readFailFile struct {
	fs.File
	err error
}

func (f readFailFile) Read([]byte) (int, error) { return 0, f.err }

// secretPathErr is a read failure whose path holds the canary, as a
// configured path holding a secret would.
var secretPathErr = &fs.PathError{Op: "read", Path: "/run/secrets/" + canary + "/f", Err: syscall.EACCES}

func manifestTree(t *testing.T, tree fstest.MapFS, files map[string]string, entries []httpserver.BundleEntry) fstest.MapFS {
	t.Helper()
	raw, err := json.Marshal(httpserver.Bundle{Files: files, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	tree = maps.Clone(tree)
	if tree == nil {
		tree = fstest.MapFS{}
	}
	tree[httpserver.BundlePath] = &fstest.MapFile{Data: raw}
	return tree
}

// listedPlace is name's place in spaListed sorted, as the errors number a
// listed file.
func listedPlace(name string) string {
	return strconv.Itoa(slices.Index(slices.Sorted(slices.Values(spaListed)), name) + 1)
}

func TestConstructionErrorsNameValuesByPlace(t *testing.T) {
	js := &fstest.MapFile{Data: []byte("x")}
	jsHash := sha256Hex("x")
	asset := "assets/" + canary + ".js"
	denied := ": " + syscall.EACCES.Error()
	spaWith := func(fsys fs.FS, pages []httpserver.Page) error {
		c := spaConfig(t, nil)
		c.Assets = fsys
		if pages != nil {
			c.Pages = pages
		}
		_, err := httpserver.SPA(c)
		return err
	}
	spaTree := func() fstest.MapFS { return bundleTree(t, spaFiles(), spaListed, spaEntries) }
	readBundle := func(fsys fs.FS) error {
		_, _, err := httpserver.ReadBundle(fsys)
		return err
	}
	pages := func(p ...httpserver.Page) error { return httpserver.CheckPages(p) }
	policy := func(add map[string][]string) error {
		_, err := httpserver.SPAPolicy(add)
		return err
	}
	static := func(fsys fs.FS, opts ...httpserver.StaticOption) error {
		_, err := httpserver.StaticHandler(fsys, opts...)
		return err
	}
	tags := func(m map[string]string) httpserver.StaticOption { return httpserver.WithStaticETags(m) }
	cases := []struct {
		name  string
		run   func() error
		want  string
		class error // errors.Is reaches it; nil for none
	}{
		{
			"the manifest does not read", func() error {
				return readBundle(readFailFS{tree: spaTree(), fail: httpserver.BundlePath, err: secretPathErr})
			},
			"httpserver: bundle.json does not read" + denied, fs.ErrPermission,
		},
		{
			"the manifest read fails with text and no class", func() error {
				return readBundle(readFailFS{tree: spaTree(), fail: httpserver.BundlePath, err: errors.New("/run/secrets/" + canary + ": driver text")})
			},
			"httpserver: bundle.json does not read", nil,
		},
		{
			"the manifest has an unknown key", func() error {
				return readBundle(fstest.MapFS{httpserver.BundlePath: {Data: []byte(`{"files":{},"` + canary + `":1}`)}})
			},
			"httpserver: bundle.json does not decode as a manifest", nil,
		},
		{
			"a listed path with a dot segment", func() error {
				return readBundle(manifestTree(t, fstest.MapFS{"assets/." + canary + ".js": js}, map[string]string{"assets/." + canary + ".js": jsHash}, nil))
			},
			"httpserver: bundle.json file 1 in path order: a segment starts with a dot", nil,
		},
		{"a hash that is not SHA-256 hex, after a valid file", func() error {
			return readBundle(manifestTree(t, fstest.MapFS{asset: js, "assets/a.js": js}, map[string]string{"assets/a.js": jsHash, asset: canary}, nil))
		}, "httpserver: bundle.json file 2 in path order: its hash is not a lowercase hex SHA-256", nil},
		{
			"a listed file that is absent", func() error { return readBundle(manifestTree(t, nil, map[string]string{asset: jsHash}, nil)) },
			"httpserver: bundle.json file 1 in path order does not stat: " + fs.ErrNotExist.Error(), fs.ErrNotExist,
		},
		{
			"a listed directory", func() error {
				return readBundle(manifestTree(t, fstest.MapFS{asset + "/x.js": js}, map[string]string{asset: jsHash}, nil))
			},
			"httpserver: bundle.json file 1 in path order is not a regular file", nil,
		},
		{
			"an entry of an unknown kind", func() error {
				return readBundle(manifestTree(t, fstest.MapFS{asset: js}, map[string]string{asset: jsHash}, []httpserver.BundleEntry{{Name: canary, Kind: canary, Path: asset}}))
			},
			"httpserver: bundle.json entry 1: its kind is not module, classic or style", nil,
		},
		{"two entries with one logical path", func() error {
			return readBundle(manifestTree(t, fstest.MapFS{asset: js}, map[string]string{asset: jsHash}, []httpserver.BundleEntry{
				{Name: canary, Kind: httpserver.BundleModule, Path: asset}, {Name: canary, Kind: httpserver.BundleClassic, Path: asset},
			}))
		}, "httpserver: bundle.json entry 2 builds the same logical path as entry 1", nil},
		{
			"a stable entry under assets", func() error {
				return readBundle(manifestTree(t, fstest.MapFS{asset: js}, map[string]string{asset: jsHash}, []httpserver.BundleEntry{{Name: canary, Kind: httpserver.BundleClassic, Path: asset, Stable: true}}))
			},
			"httpserver: bundle.json entry 1 is stable, so its path must be one .js file at the root", nil,
		},
		{
			"an entry outside assets", func() error {
				return readBundle(manifestTree(t, fstest.MapFS{"licenses/" + canary + ".js": js}, map[string]string{"licenses/" + canary + ".js": jsHash}, []httpserver.BundleEntry{{Name: canary, Kind: httpserver.BundleModule, Path: "licenses/" + canary + ".js"}}))
			},
			"httpserver: bundle.json entry 1 is not stable, so its path must be under assets/", nil,
		},
		{
			"an entry at an unlisted path", func() error {
				return readBundle(manifestTree(t, nil, map[string]string{}, []httpserver.BundleEntry{{Name: canary, Kind: httpserver.BundleModule, Path: asset}}))
			},
			"httpserver: bundle.json entry 1's path is not a file the manifest lists", nil,
		},
		{
			"a page name that is no identifier", func() error { return pages(httpserver.Page{Name: canary + "-x", Pattern: "/a"}) },
			"httpserver: page 1's name is not an ASCII identifier", nil,
		},
		{
			"a page name used twice", func() error {
				return pages(httpserver.Page{Name: canary, Pattern: "/a"}, httpserver.Page{Name: canary, Pattern: "/b"})
			},
			"httpserver: page 2's name is page 1's too", nil,
		},
		{
			"a shell in a folder", func() error { return pages(httpserver.Page{Name: "a", Pattern: "/a", Shell: canary + "/x.html"}) },
			"httpserver: page 1's shell is not an .html file name at the bundle's root", nil,
		},
		{
			"a pattern with a method", func() error { return pages(httpserver.Page{Name: "a", Pattern: "GET /" + canary}) },
			"httpserver: page 1's pattern is not a path with no method and no host", nil,
		},
		{
			"a pattern ServeMux refuses", func() error { return pages(httpserver.Page{Name: "a", Pattern: "/" + canary + "/{"}) },
			"httpserver: page 1's pattern is not a valid ServeMux pattern", nil,
		},
		{
			"two conflicting patterns", func() error {
				return pages(httpserver.Page{Name: "a", Pattern: "/" + canary + "/{x}"}, httpserver.Page{Name: "b", Pattern: "/{y}/" + canary})
			},
			"httpserver: page 2's pattern conflicts with page 1's: both match some path and neither is more specific", nil,
		},
		{
			"an API prefix that is not clean", func() error { _, err := httpserver.NewPageMatcher(nil, "/"+canary+"/"); return err },
			`httpserver: the API prefix is not a clean path such as "/api"`, nil,
		},
		{"a page under the API prefix", func() error {
			_, err := httpserver.NewPageMatcher([]httpserver.Page{{Name: "a", Pattern: "/" + canary + "/x"}}, "/"+canary)
			return err
		}, "httpserver: page 1's pattern is at or under the API prefix", nil},
		{
			"a page shell the manifest does not list", func() error {
				return spaWith(spaTree(), []httpserver.Page{{Name: "a", Pattern: "/a", Shell: canary + ".html"}})
			},
			"httpserver: bundle.json does not list page 1's shell", nil,
		},
		{
			"a page shell that does not read", func() error { return spaWith(readFailFS{tree: spaTree(), fail: "login.html", err: secretPathErr}, nil) },
			"httpserver: page 7's shell does not read" + denied, fs.ErrPermission,
		},
		{
			"an asset that does not read", func() error { return spaWith(readFailFS{tree: spaTree(), fail: moduleAsset, err: secretPathErr}, nil) },
			"httpserver: bundle.json file " + listedPlace(moduleAsset) + " in path order does not read" + denied, fs.ErrPermission,
		},
		{
			"a notice that does not read", func() error { return spaWith(readFailFS{tree: spaTree(), fail: noticeFile, err: secretPathErr}, nil) },
			"httpserver: bundle.json file " + listedPlace(noticeFile) + " in path order does not read" + denied, fs.ErrPermission,
		},
		{
			"a CSPAdd directive outside the set, after a valid one", func() error { return policy(map[string][]string{"img-src": {"data:"}, "x-" + canary: {"data:"}}) },
			"httpserver: CSPAdd key 2 in sorted order extends a directive other than img-src, media-src, font-src", nil,
		},
		{
			"a CSPAdd source outside the set, after a valid one", func() error {
				return policy(map[string][]string{"img-src": {"blob:", "https://" + canary + ".example"}})
			},
			"httpserver: CSPAdd gives img-src, as its source 2, a source other than blob: and data:", nil,
		},
		{"a static tag for no file, after a valid one", func() error {
			return static(etagTestFS(), tags(map[string]string{"assets/app-1.js": `"aaaa"`, "assets/z-" + canary + ".js": `"aaaa"`}))
		}, "httpserver: WithStaticETags entry 2 in path order names no file in the tree", nil},
		{"a static tag that is weak, after a valid one", func() error {
			return static(etagTestFS(), tags(map[string]string{"index.html": `"aaaa"`, "licenses/app.txt": `W/"` + canary + `"`}))
		}, "httpserver: WithStaticETags entry 2 in path order: its tag is not a quoted strong entity-tag", nil},
		{
			"a static file that does not read", func() error {
				return static(readFailFS{tree: etagTestFS(), fail: "assets/app-1.js", err: secretPathErr})
			},
			"httpserver: StaticHandler cannot read a file in its tree" + denied, fs.ErrPermission,
		},
		{
			"a static directory that does not list", func() error {
				return static(readFailFS{tree: etagTestFS(), fail: "assets", err: secretPathErr, open: true})
			},
			"httpserver: StaticHandler cannot list its tree" + denied, fs.ErrPermission,
		},
		{"an outage Style with no entry", func() error {
			c := outageConfig(t)
			c.Style = canary + ".css"
			_, err := httpserver.OutagePage(c)
			return err
		}, "httpserver: OutageConfig.Style must name a style entry bundle.json lists", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil {
				t.Fatalf("no error, want %q", tc.want)
			}
			if got := err.Error(); got != tc.want {
				t.Errorf("error = %q, want %q", got, tc.want)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("error %q holds the refused value", err)
			}
			if tc.class != nil && !errors.Is(err, tc.class) {
				t.Errorf("errors.Is(%q, %v) = false", err, tc.class)
			}
			if _, ok := errors.AsType[*fs.PathError](err); ok {
				t.Errorf("error %q holds an *fs.PathError, whose text names the path", err)
			}
		})
	}
}
