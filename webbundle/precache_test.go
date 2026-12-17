package webbundle_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/webbundle"
)

// precacheApp registers the worker by the literal URL, as ui's controller
// does, so the module entry reads the precache entry.
const precacheApp = `import { PAGES } from "../pages.gen";
import { greet } from "@cplieger/fixture-a";
greet(PAGES.library);
navigator.serviceWorker.register("/sw.js", { scope: "/" });
`

// precacheWorker is the app's two-line worker over a fixture package's
// ./worker export, with CP_BUILD declared as ui's Build type declares it.
const precacheWorker = `import { startWorker } from "@cplieger/fixture-ui/worker";
declare const CP_BUILD: { id: string; name: string; precache: string[]; icon: string; badge: string };
startWorker(self, CP_BUILD);
`

const precacheExport = `import { queue } from "./queue.js";
import { id } from "../notifications/shared/ids.js";
export function startWorker(scope, build) { queue.push(id(build.id)); scope.addEventListener("install", () => scope.postMessage(queue)); }
`

func precacheEntry() webbundle.Entry {
	return webbundle.Entry{Name: "sw", Path: "src/sw.ts", Kind: webbundle.Classic, URL: "/sw.js", Precache: true, Allow: []string{"@cplieger/fixture-ui/worker"}}
}

// precacheFixture is the fixture app with a service worker entry, with
// extra laid over it.
func precacheFixture(t *testing.T, extra files) webbundle.Config {
	t.Helper()
	f := workerCopy("node_modules/@cplieger/fixture-ui/", "2.0.0", precacheExport)
	f["src/app.ts"] = precacheApp
	f["src/sw.ts"] = precacheWorker
	maps.Copy(f, extra)
	c := newFixture(t, f)
	c.Entries = append(c.Entries, precacheEntry())
	return c
}

// cpBuild is CP_BUILD's members, in the order Build writes them.
type cpBuild struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Precache []string `json:"precache"`
	Icon     string   `json:"icon"`
	Badge    string   `json:"badge"`
}

var (
	cpBuildLine  = regexp.MustCompile(`^(?:"use strict";)?const CP_BUILD=(.*);\n`)
	cpBuildOrder = regexp.MustCompile(`^\{"id":"[0-9a-f]{16}","name":".*","precache":\[.*\],"icon":"[^"]+","badge":"[^"]+"\}$`)
)

// readCPBuild returns the JSON of the statement opening out's sw.js and
// what it decodes to, failing t when the file does not open with one.
func readCPBuild(t *testing.T, out string) (string, cpBuild) {
	t.Helper()
	m := cpBuildLine.FindSubmatch(readFile(t, out, "sw.js"))
	if m == nil {
		t.Fatalf("sw.js does not open with a CP_BUILD statement:\n%s", readFile(t, out, "sw.js"))
	}
	dec := json.NewDecoder(bytes.NewReader(m[1]))
	dec.DisallowUnknownFields()
	var v cpBuild
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("CP_BUILD %s: %v", m[1], err)
	}
	return string(m[1]), v
}

// wantBuildID is the id of docs/output-tree.md over the files b lists.
func wantBuildID(b httpserver.Bundle) string {
	var lines []string
	for name, sum := range b.Files {
		if name != "sw.js" && !strings.HasPrefix(name, "licenses/") {
			lines = append(lines, name+" "+sum+"\n")
		}
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "")))
	return hex.EncodeToString(sum[:8])
}

func TestBuildWritesCPBuild(t *testing.T) {
	t.Parallel()
	// A dynamic import writes assets/chunks/, and the style's image
	// assets/chunks-<hash>.svg, which sorts before it by whole path.
	c := precacheFixture(t, files{
		"src/app.ts":     precacheApp + "void import(\"./lazy\");\n",
		"src/lazy.ts":    "console.log(\"lazy\");\n",
		"src/app.css":    ".fixture-app { color: rgb(10 20 30); background: url(\"./chunks.svg\"); }\n",
		"src/chunks.svg": fixtureBrandMark,
	})
	mustBuild(t, c)
	b := readBundle(t, c.Out)
	raw, v := readCPBuild(t, c.Out)
	sw := readFile(t, c.Out, "sw.js")

	t.Run("MemberOrder", func(t *testing.T) {
		if !cpBuildOrder.MatchString(raw) {
			t.Errorf("CP_BUILD = %s, want the members id, name, precache, icon, badge in that order", raw)
		}
	})
	t.Run("ID", func(t *testing.T) {
		if want := wantBuildID(b); v.ID != want {
			t.Errorf("id = %q, want %q", v.ID, want)
		}
	})
	t.Run("Name", func(t *testing.T) {
		if v.Name != c.Manifest.ShortName {
			t.Errorf("name = %q, want Manifest.ShortName %q", v.Name, c.Manifest.ShortName)
		}
	})
	t.Run("Precache", func(t *testing.T) {
		var want []string
		for name := range b.Files {
			if strings.HasPrefix(name, "assets/") {
				want = append(want, "/"+name)
			}
		}
		slices.Sort(want)
		chunk := slices.IndexFunc(want, func(u string) bool { return strings.HasPrefix(u, "/assets/chunks/") })
		image := slices.IndexFunc(want, func(u string) bool { return strings.HasPrefix(u, "/assets/chunks-") })
		if chunk < 0 || image < 0 {
			t.Fatalf("the fixture wrote no chunk or no assets/chunks-<hash> file: %q", want)
		}
		if !slices.Equal(v.Precache, want) {
			t.Errorf("precache = %q, want every file under assets/, sorted: %q", v.Precache, want)
		}
	})
	t.Run("Icons", func(t *testing.T) {
		icon := listed(b, regexp.MustCompile(`^assets/icon-any-192-[0-9a-f]{16}\.png$`))
		badge := listed(b, regexp.MustCompile(`^assets/icon-monochrome-96-[0-9a-f]{16}\.png$`))
		if len(icon) != 1 || v.Icon != "/"+icon[0] {
			t.Errorf("icon = %q, want the any-192 PNG of %q", v.Icon, icon)
		}
		if len(badge) != 1 || v.Badge != "/"+badge[0] {
			t.Errorf("badge = %q, want the monochrome-96 PNG of %q", v.Badge, badge)
		}
	})
	t.Run("OneStatement", func(t *testing.T) {
		if n := bytes.Count(sw, []byte("CP_BUILD=")); n != 1 {
			t.Errorf("sw.js defines CP_BUILD %d times:\n%s", n, sw)
		}
		if !bytes.Contains(sw, []byte("cp-")) {
			t.Errorf("sw.js lost the worker's own code:\n%s", sw)
		}
	})
	t.Run("BundleHash", func(t *testing.T) {
		if got, want := b.Files["sw.js"], sha256Hex(sw); got != want {
			t.Errorf("%s hashes sw.js as %s, want the rewritten file's %s", httpserver.BundlePath, got, want)
		}
	})
}

// Under a strict tsconfig esbuild opens the worker with a "use strict"
// directive, which stays a directive only as the script's first statement
// (ECMA-262 14.1.1).
func TestBuildKeepsTheWorkersStrictDirective(t *testing.T) {
	t.Parallel()
	c := precacheFixture(t, files{"tsconfig.json": `{"compilerOptions": {"strict": true}}`})
	mustBuild(t, c)
	sw := readFile(t, c.Out, "sw.js")
	if !bytes.HasPrefix(sw, []byte(`"use strict";const CP_BUILD=`)) {
		t.Errorf("sw.js does not open with the directive, then CP_BUILD:\n%s", sw)
	}
	if n := bytes.Count(sw, []byte(`"use strict"`)); n != 1 {
		t.Errorf("sw.js holds the directive %d times:\n%s", n, sw)
	}
	if _, v := readCPBuild(t, c.Out); v.Name != c.Manifest.ShortName {
		t.Errorf("name = %q, want Manifest.ShortName %q", v.Name, c.Manifest.ShortName)
	}
}

func TestBuildIDFollowsTheTree(t *testing.T) {
	t.Parallel()
	c := precacheFixture(t, nil)
	mustBuild(t, c)
	_, first := readCPBuild(t, c.Out)
	sw := readFile(t, c.Out, "sw.js")

	mustBuild(t, c)
	if _, again := readCPBuild(t, c.Out); again.ID != first.ID {
		t.Errorf("a rebuild of one input gave id %q, then %q", first.ID, again.ID)
	}
	if again := readFile(t, c.Out, "sw.js"); !bytes.Equal(again, sw) {
		t.Errorf("a rebuild of one input wrote other sw.js bytes:\n%s\nthen\n%s", sw, again)
	}
	seen := []string{first.ID}
	for _, tc := range []struct{ name, file, from, to string }{
		{name: "Style", file: "src/app.css", from: "rgb(10 20 30)", to: "rgb(10 20 31)"},
		{name: "Shell", file: "index.html", from: "<title>Fixture</title>", to: "<title>Fixturf</title>"},
	} {
		body := string(readFile(t, c.Src, tc.file))
		if !strings.Contains(body, tc.from) {
			t.Fatalf("%s holds no %q", tc.file, tc.from)
		}
		writeFiles(t, c.Src, files{tc.file: strings.Replace(body, tc.from, tc.to, 1)})
		mustBuild(t, c)
		_, v := readCPBuild(t, c.Out)
		if slices.Contains(seen, v.ID) {
			t.Errorf("%s: one changed byte in %s left the id %q, one seen before", tc.name, tc.file, v.ID)
		}
		seen = append(seen, v.ID)
	}
}

func TestBuildEscapesCPBuild(t *testing.T) {
	t.Parallel()
	const name = "Fi<x\u2028ure"
	c := precacheFixture(t, nil)
	c.Manifest.ShortName = name
	mustBuild(t, c)
	raw, v := readCPBuild(t, c.Out)
	if strings.ContainsAny(raw, "<\u2028") {
		t.Errorf("CP_BUILD holds a raw '<' or U+2028: %q", raw)
	}
	if !strings.Contains(raw, `Fi\u003cx\u2028ure`) {
		t.Errorf("CP_BUILD = %q, want the name written Fi\\u003cx\\u2028ure", raw)
	}
	if v.Name != name {
		t.Errorf("name = %q, want %q", v.Name, name)
	}
}

// A style's image keeps its file name under assets/, where a '%' reads as an
// escape; each precache URL, parsed as a browser parses it, requests the
// file written.
func TestBuildEscapesThePrecacheURLs(t *testing.T) {
	t.Parallel()
	c := precacheFixture(t, files{
		"src/app.css":  ".fixture-app { background: url(\"./100%.svg\"); }\n",
		"src/100%.svg": fixtureBrandMark,
	})
	mustBuild(t, c)
	b := readBundle(t, c.Out)
	if len(listed(b, regexp.MustCompile(`^assets/100%-`))) != 1 {
		t.Fatalf("the fixture wrote no assets/100%%-<hash> file: %q", slices.Sorted(maps.Keys(b.Files)))
	}
	_, v := readCPBuild(t, c.Out)
	for _, raw := range v.Precache {
		u, err := url.Parse(raw)
		if err != nil || u.Fragment != "" || u.RawQuery != "" {
			t.Errorf("precache URL %q parses as %+v (%v); want a path alone", raw, u, err)
			continue
		}
		if _, ok := b.Files[strings.TrimPrefix(u.Path, "/")]; !ok {
			t.Errorf("precache URL %q requests %q, which %s does not list", raw, u.Path, httpserver.BundlePath)
		}
	}
}

func TestBuildRefusesPrecache(t *testing.T) {
	t.Parallel()
	withEntry := func(e webbundle.Entry) func(*webbundle.Config) {
		return func(c *webbundle.Config) { c.Entries[len(c.Entries)-1] = e }
	}
	moved := func(edit func(*webbundle.Entry)) webbundle.Entry {
		e := precacheEntry()
		edit(&e)
		return e
	}
	for _, tc := range []struct {
		name  string
		shell string
		edit  func(*webbundle.Config)
		want  []string
		// unnamed is a URL of the config the error must not hold.
		unnamed string
	}{
		{name: "Module", edit: withEntry(moved(func(e *webbundle.Entry) { e.Kind, e.URL = webbundle.Module, "" })), want: []string{`entry "sw"`, "Precache", `"/sw.js"`}},
		{name: "HashedURL", edit: withEntry(moved(func(e *webbundle.Entry) { e.URL = "" })), want: []string{`entry "sw"`, "Precache", `"/sw.js"`}},
		{name: "OtherURL", edit: withEntry(moved(func(e *webbundle.Entry) { e.URL = "/worker.js" })), want: []string{`entry "sw" has Precache`, `at URL "/sw.js"`}, unnamed: "worker.js"},
		{name: "TwoEntries", edit: func(c *webbundle.Config) {
			c.Entries = append(c.Entries, moved(func(e *webbundle.Entry) { e.Name = "sw2" }))
		}, want: []string{`classic entry "sw2" has a URL that is, ignoring case, the URL of classic entry "sw"`}, unnamed: "sw.js"},
		{name: "ShellNamesIt", shell: strings.Replace(fixtureShell, "</body>", "<script src=\"/sw.js\"></script>\n</body>", 1), want: []string{"shell index.html", `precache entry "sw"`}},
		{name: "DefineCPBuild", edit: func(c *webbundle.Config) { c.Define = map[string]string{"CP_BUILD": "{}"} }, want: []string{"define CP_BUILD", "Build's own"}},
		{name: "DefineCPBuildMember", edit: func(c *webbundle.Config) { c.Define = map[string]string{"CP_BUILD.id": `"x"`} }, want: []string{"define CP_BUILD.id", "Build's own"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var extra files
			if tc.shell != "" {
				extra = files{"index.html": tc.shell}
			}
			c := precacheFixture(t, extra)
			if tc.edit != nil {
				tc.edit(&c)
			}
			buildRefused(t, c, tc.want...)
			if _, err := webbundle.Build(c); tc.unnamed != "" && strings.Contains(err.Error(), tc.unnamed) {
				t.Errorf("Build error %q names the URL's %q", err, tc.unnamed)
			}
			outMissing(t, c.Out)
		})
	}
}

func TestBuildWithoutPrecacheWritesNoCPBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		c    func(t *testing.T) webbundle.Config
	}{
		{name: "NoWorker", c: func(t *testing.T) webbundle.Config { return newFixture(t, nil) }},
		{name: "WorkerWithoutPrecache", c: func(t *testing.T) webbundle.Config { return stableFixture(t, "sw", "/sw.js") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.c(t)
			r := mustBuild(t, c)
			if len(r.Outputs) == 0 {
				t.Fatal("Result.Outputs lists no script")
			}
			for name := range r.Outputs {
				if body := readFile(t, c.Out, name); bytes.Contains(body, []byte("CP_BUILD")) {
					t.Errorf("%s holds CP_BUILD:\n%s", name, body)
				}
			}
		})
	}
}
