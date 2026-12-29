package httpserver_test

import (
	"bytes"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// The class sentences and the closing lines docs/spa.md publishes for the
// page, with "seadex-scout" as the app.
var outageSentences = map[httpserver.OutageClass]string{
	httpserver.OutageDamaged:        "The file is damaged.",
	httpserver.OutageFormat:         "The file was written by another version of seadex-scout, or is not seadex-scout's file.",
	httpserver.OutageNewer:          "The file was written by a newer version of seadex-scout.",
	httpserver.OutageUnreadable:     "The file cannot be read.",
	httpserver.OutageKey:            "The key file is missing or does not match this accounts file.",
	httpserver.OutageUnwritable:     "The file cannot be written. Free space on its disk.",
	httpserver.OutageUpgradeBlocked: "The file needs an upgrade step or a fix that this version of seadex-scout cannot apply.",
}

// The seven classes in the order docs/spa.md lists them.
var outageClassList = []httpserver.OutageClass{
	httpserver.OutageDamaged, httpserver.OutageFormat, httpserver.OutageNewer,
	httpserver.OutageUnreadable, httpserver.OutageKey, httpserver.OutageUnwritable,
	httpserver.OutageUpgradeBlocked,
}

const (
	reloadLine  = "The steps that recover the files are in the server log. Reload this page once they are done."
	restartLine = "The steps that recover the files are in the server log. Follow them or restart the container, then reload this page."
	outageTitle = "seadex-scout cannot start"
	accountsSet = "ACCOUNTS_PATH"
	noticeLine  = "Sign-in is off until the accounts file opens."
)

func outageConfig(t *testing.T) httpserver.OutageConfig {
	t.Helper()
	return httpserver.OutageConfig{
		Assets:    bundleTree(t, spaFiles(), spaListed, spaEntries),
		Style:     "app.css",
		Title:     outageTitle,
		App:       "seadex-scout",
		Files:     []httpserver.OutageFile{{Setting: accountsSet, Class: httpserver.OutageKey}},
		Notice:    noticeLine,
		APIPrefix: "/api",
	}
}

func newOutage(t *testing.T, c httpserver.OutageConfig) http.Handler {
	t.Helper()
	h, err := httpserver.OutagePage(c)
	if err != nil {
		t.Fatalf("OutagePage: %v", err)
	}
	if h == nil {
		t.Fatal("OutagePage returned a nil handler and no error")
	}
	return h
}

var tagPattern = regexp.MustCompile(`<[^>]*>`)

// pageText is every text run between tags in body, unescaped and trimmed:
// what a reader of the page sees, the <title> first.
func pageText(body string) []string {
	var out []string
	for _, run := range tagPattern.Split(body, -1) {
		if s := strings.TrimSpace(html.UnescapeString(run)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func wantOutagePage(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	res := rec.Result()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html; charset=utf-8", ct)
	}
	if cc := res.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if et := res.Header.Get("ETag"); et != "" {
		t.Errorf("ETag = %q, want none on a no-store page", et)
	}
}

func TestOutagePageAnswers503NoStore(t *testing.T) {
	h := newOutage(t, outageConfig(t))
	page := spaServe(h, http.MethodGet, "/").Body.String()
	if !strings.Contains(page, "<h1>"+outageTitle+"</h1>") {
		t.Fatalf("GET / body %q is not the page", page)
	}
	for _, target := range []string{"/", "/library", "/library/12?tab=files", "/assets/missing.js", "/index.html", "/favicon.ico", "/apis"} {
		t.Run("GET"+pathName(target), func(t *testing.T) {
			rec := spaServe(h, http.MethodGet, target)
			wantOutagePage(t, rec)
			if rec.Body.String() != page {
				t.Errorf("body = %q, want the page", rec.Body.String())
			}
			wantPolicy(t, rec, defaultPolicy)
		})
	}
	t.Run("HEAD answers the headers and length only", func(t *testing.T) {
		rec := spaServe(h, http.MethodHead, "/")
		wantOutagePage(t, rec)
		wantPolicy(t, rec, defaultPolicy)
		if rec.Body.Len() != 0 {
			t.Errorf("HEAD body = %q, want empty", rec.Body.String())
		}
		if got, want := rec.Header().Get("Content-Length"), strconv.Itoa(len(page)); got != want {
			t.Errorf("Content-Length = %q, want %q", got, want)
		}
	})
}

func TestOutagePageLeavesAPIPrefix(t *testing.T) {
	h := newOutage(t, outageConfig(t))
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, target := range []string{"/api", "/api/", "/api/library", "/ap%69/x", "/api/../api/x"} {
			t.Run(method+pathName(target), func(t *testing.T) {
				wantRefusal(t, spaServe(h, method, target), http.StatusNotFound, "not_found")
			})
		}
	}
}

func TestOutagePageRefusesOtherMethods(t *testing.T) {
	h := newOutage(t, outageConfig(t))
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		t.Run(method, func(t *testing.T) {
			rec := spaServe(h, method, "/library")
			wantRefusal(t, rec, http.StatusMethodNotAllowed, "method_not_allowed")
			if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
				t.Errorf("Allow = %q, want GET, HEAD", got)
			}
		})
	}
}

func TestOutagePageErrorsResponderAnswersRefusals(t *testing.T) {
	var codes []errcode.Code
	c := outageConfig(t)
	c.Errors = func(w http.ResponseWriter, _ *http.Request, status int, code errcode.Code, _ string) {
		if w.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%s: the policy is not set before the responder runs", code)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control = %q before the responder runs, want no-store", code, cc)
		}
		codes = append(codes, code)
		w.WriteHeader(status)
	}
	h := newOutage(t, c)
	spaServe(h, http.MethodGet, "/api/x")
	spaServe(h, http.MethodPost, "/")
	spaServe(h, http.MethodGet, "/"+styleAsset, "If-Match", `"other"`)
	if want := []errcode.Code{"not_found", "method_not_allowed", "precondition_failed"}; !slices.Equal(codes, want) {
		t.Errorf("responder codes = %v, want %v", codes, want)
	}
}

func TestOutagePageWritesEachClassSentence(t *testing.T) {
	for class, sentence := range outageSentences {
		t.Run(string(class), func(t *testing.T) {
			c := outageConfig(t)
			c.Files = []httpserver.OutageFile{{Setting: accountsSet, Class: class}}
			text := pageText(spaServe(newOutage(t, c), http.MethodGet, "/").Body.String())
			i := slices.Index(text, accountsSet)
			if i < 0 || i+1 >= len(text) || text[i+1] != sentence {
				t.Errorf("page text %q does not write %q then %q", text, accountsSet, sentence)
			}
		})
	}
	t.Run("every failed file in order", func(t *testing.T) {
		c := outageConfig(t)
		c.Files = []httpserver.OutageFile{
			{Setting: accountsSet, Class: httpserver.OutageKey},
			{Setting: "SETTINGS_PATH", Class: httpserver.OutageNewer},
		}
		text := strings.Join(pageText(spaServe(newOutage(t, c), http.MethodGet, "/").Body.String()), "\n")
		want := strings.Join([]string{
			accountsSet, outageSentences[httpserver.OutageKey],
			"SETTINGS_PATH", outageSentences[httpserver.OutageNewer],
		}, "\n")
		if !strings.Contains(text, want) {
			t.Errorf("page text %q does not hold %q", text, want)
		}
	})
}

// The page's text is exactly the configured strings and the fixed lines, so
// no other text, an error's included, can reach it.
func TestOutagePageWritesNoErrorText(t *testing.T) {
	t.Run("the text is the configured strings and fixed lines only", func(t *testing.T) {
		c := outageConfig(t)
		c.Files = nil
		var want []string
		want = append(want, outageTitle, outageTitle)
		for _, class := range outageClassList {
			setting := "FILE_" + strings.ToUpper(string(class))
			c.Files = append(c.Files, httpserver.OutageFile{Setting: setting, Class: class})
			want = append(want, setting, outageSentences[class])
		}
		want = append(want, noticeLine, reloadLine)
		got := pageText(spaServe(newOutage(t, c), http.MethodGet, "/").Body.String())
		if !slices.Equal(got, want) {
			t.Errorf("page text = %q, want %q", got, want)
		}
	})
	t.Run("an error string as a class is refused", func(t *testing.T) {
		c := outageConfig(t)
		c.Files = []httpserver.OutageFile{{Setting: accountsSet, Class: "open /config/accounts.db: key id 3f2a does not match"}}
		h, err := httpserver.OutagePage(c)
		if err == nil || h != nil {
			t.Fatalf("OutagePage = %v, %v; want a nil handler and an error", h, err)
		}
		if strings.Contains(err.Error(), "/config") || strings.Contains(err.Error(), "3f2a") {
			t.Errorf("error %q quotes the refused class", err)
		}
	})
}

func TestOutagePageRefusesUnknownClass(t *testing.T) {
	for _, class := range []httpserver.OutageClass{"", "Damaged", "corrupt", "locked", " key", "Unwritable", "unwritable ", "unwriteable", "full", "upgrade-blocked", "Upgrade_Blocked", "upgrade"} {
		t.Run(strconv.Quote(string(class)), func(t *testing.T) {
			c := outageConfig(t)
			c.Files = []httpserver.OutageFile{{Setting: "DATA_PATH", Class: httpserver.OutageDamaged}, {Setting: accountsSet, Class: class}}
			h, err := httpserver.OutagePage(c)
			if err == nil || h != nil {
				t.Fatalf("OutagePage = %v, %v; want a nil handler and an error", h, err)
			}
			if !strings.HasPrefix(err.Error(), "httpserver: outage file 2 has no outage class; want ") || strings.Contains(err.Error(), accountsSet) {
				t.Errorf("error %q does not name the file by its position 2 alone", err)
			}
			if class != "" && strings.Contains(err.Error(), strconv.Quote(string(class))) {
				t.Errorf("error %q quotes the refused class", err)
			}
			_, want, ok := strings.Cut(err.Error(), "; want ")
			if !ok {
				t.Fatalf("error %q does not list the classes", err)
			}
			listed := strings.Split(strings.ReplaceAll(want, " or ", ", "), ", ")
			var classes []string
			for _, c := range outageClassList {
				classes = append(classes, string(c))
			}
			if !slices.Equal(listed, classes) {
				t.Errorf("error lists classes %q; want %q", listed, classes)
			}
		})
	}
}

func TestOutagePageRefusesBadConfig(t *testing.T) {
	for name, edit := range map[string]func(*httpserver.OutageConfig){
		"no title":              func(c *httpserver.OutageConfig) { c.Title = "" },
		"no app":                func(c *httpserver.OutageConfig) { c.App = "" },
		"a blank title":         func(c *httpserver.OutageConfig) { c.Title = " \t" },
		"a blank app":           func(c *httpserver.OutageConfig) { c.App = " \t" },
		"no API prefix":         func(c *httpserver.OutageConfig) { c.APIPrefix = "" },
		"an unclean API prefix": func(c *httpserver.OutageConfig) { c.APIPrefix = "/api/" },
		"a style the bundle does not build": func(c *httpserver.OutageConfig) {
			c.Style = "admin.css"
		},
		"a style that is a script entry": func(c *httpserver.OutageConfig) {
			c.Style = "worker.css"
		},
		"a file with no setting": func(c *httpserver.OutageConfig) {
			c.Files = []httpserver.OutageFile{{Class: httpserver.OutageKey}}
		},
		"a broken bundle": func(c *httpserver.OutageConfig) {
			c.Assets = bundleTree(t, spaFiles(), append(slices.Clone(spaListed), "missing.html"), spaEntries)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := outageConfig(t)
			edit(&c)
			if h, err := httpserver.OutagePage(c); err == nil || h != nil {
				t.Errorf("OutagePage error = %v, handler nil = %t; want an error and a nil handler", err, h == nil)
			}
		})
	}
}

func TestOutagePageWritesNotice(t *testing.T) {
	t.Run("the notice under the files, before the closing line", func(t *testing.T) {
		text := pageText(spaServe(newOutage(t, outageConfig(t)), http.MethodGet, "/").Body.String())
		want := []string{outageTitle, outageTitle, accountsSet, outageSentences[httpserver.OutageKey], noticeLine, reloadLine}
		if !slices.Equal(text, want) {
			t.Errorf("page text = %q, want %q", text, want)
		}
	})
	none := outageConfig(t)
	none.Notice = ""
	noneBody := spaServe(newOutage(t, none), http.MethodGet, "/").Body.String()
	t.Run("no notice draws none", func(t *testing.T) {
		if got, want := strings.Count(noneBody, "<p>"), len(none.Files)+1; got != want {
			t.Errorf("body %q holds %d paragraphs, want %d (each file and the closing line)", noneBody, got, want)
		}
	})
	t.Run("a notice that cleans to blank draws none", func(t *testing.T) {
		c := outageConfig(t)
		c.Notice = "\n \x1b"
		if body := spaServe(newOutage(t, c), http.MethodGet, "/").Body.String(); body != noneBody {
			t.Errorf("body = %q, want the page with no notice %q", body, noneBody)
		}
	})
}

func TestOutagePageClosingLine(t *testing.T) {
	t.Run("reload by default", func(t *testing.T) {
		text := pageText(spaServe(newOutage(t, outageConfig(t)), http.MethodGet, "/").Body.String())
		if text[len(text)-1] != reloadLine || slices.Contains(text, restartLine) {
			t.Errorf("page text %q, want it to end %q with no restart line", text, reloadLine)
		}
	})
	t.Run("restart when Restart is set", func(t *testing.T) {
		c := outageConfig(t)
		c.Restart = true
		text := pageText(spaServe(newOutage(t, c), http.MethodGet, "/").Body.String())
		if text[len(text)-1] != restartLine || slices.Contains(text, reloadLine) {
			t.Errorf("page text %q, want it to end %q with no reload line", text, restartLine)
		}
	})
}

func TestOutagePageCleansTheNotice(t *testing.T) {
	t.Run("one line with no control or bidi rune", func(t *testing.T) {
		c := outageConfig(t)
		c.Notice = "Sign-in is off\u2028forged\u202e notice\r\n\x1b[2J\u2066\u0085line"
		body := spaServe(newOutage(t, c), http.MethodGet, "/").Body.String()
		for _, bad := range []string{"\u202e", "\r", "\n\x1b", "\x1b", "\u2028", "\u2066", "\u0085"} {
			if strings.Contains(body, bad) {
				t.Errorf("body %q holds %q", body, bad)
			}
		}
		if text := pageText(body); !slices.Contains(text, "Sign-in is off forged  notice   [2J  line") {
			t.Errorf("page text %q does not hold the cleaned notice", text)
		}
	})
	t.Run("cut at 512 bytes", func(t *testing.T) {
		long := strings.Repeat("a", 600)
		c := outageConfig(t)
		c.Notice = "B" + long
		text := pageText(spaServe(newOutage(t, c), http.MethodGet, "/").Body.String())
		if want := "B" + long[:508] + "..."; !slices.Contains(text, want) {
			t.Errorf("page text holds no notice cut at 512 bytes")
		}
	})
}

// The page goes to any browser before any sign-in, so what an app knows about
// its files, a path, a container name or a command that recovers them, never
// reaches it, and a refusal of a Setting quotes nothing of it.
func TestOutagePageShowsNoServerData(t *testing.T) {
	t.Run("a setting that carries more than a name is refused unquoted", func(t *testing.T) {
		for _, setting := range []string{
			"ACCOUNTS_PATH, /config/accounts.db", "/config/accounts.db", "ACCOUNTS_PATH=/config/accounts.db",
			"docker exec seadex-scout seadex-scout accounts restore <archive>", "accounts_path", "Accounts_Path",
			"_ACCOUNTS", "1ACCOUNTS", "ACCOUNTS-PATH", "ACCOUNTS PATH", "ACCOUNTS_PATH\n", " ACCOUNTS_PATH", "ACCÖUNTS",
			"A" + strings.Repeat("B", 128),
		} {
			t.Run(strconv.Quote(setting), func(t *testing.T) {
				c := outageConfig(t)
				c.Files = []httpserver.OutageFile{{Setting: "DATA_PATH", Class: httpserver.OutageDamaged}, {Setting: setting, Class: httpserver.OutageKey}}
				h, err := httpserver.OutagePage(c)
				if err == nil || h != nil {
					t.Fatalf("OutagePage = %v, %v; want a nil handler and an error", h, err)
				}
				const want = "httpserver: outage file 2 needs a Setting such as ACCOUNTS_PATH: an upper-case letter, then upper-case letters, digits or _, 1 to 128 bytes"
				if err.Error() != want {
					t.Errorf("error = %q, want exactly %q", err, want)
				}
			})
		}
	})
	t.Run("the shortest and the longest setting names are drawn whole", func(t *testing.T) {
		longest := "A" + strings.Repeat("_9", 63) + "Z"
		c := outageConfig(t)
		c.Files = []httpserver.OutageFile{{Setting: "A", Class: httpserver.OutageKey}, {Setting: longest, Class: httpserver.OutageDamaged}}
		text := pageText(spaServe(newOutage(t, c), http.MethodGet, "/").Body.String())
		if !slices.Contains(text, "A") || !slices.Contains(text, longest) {
			t.Errorf("page text %q does not draw %q and the 128-byte %q whole", text, "A", longest)
		}
	})
	t.Run("a style the bundle does not build is refused unquoted", func(t *testing.T) {
		c := outageConfig(t)
		c.Style = "/srv/marker-path/app.css"
		_, err := httpserver.OutagePage(c)
		if err == nil || strings.Contains(err.Error(), "marker-path") {
			t.Errorf("OutagePage error = %v, want a refusal that quotes no Style", err)
		}
	})
	t.Run("the page holds the title, settings, sentences, notice and closing line only", func(t *testing.T) {
		c := outageConfig(t)
		c.Restart = true
		rec := spaServe(newOutage(t, c), http.MethodGet, "/srv/marker-path?run=marker-command&host=marker-container")
		wantOutagePage(t, rec)
		body := rec.Body.String()
		want := []string{outageTitle, outageTitle, accountsSet, outageSentences[httpserver.OutageKey], noticeLine, restartLine}
		if got := pageText(body); !slices.Equal(got, want) {
			t.Errorf("page text = %q, want %q", got, want)
		}
		for _, leak := range []string{"marker-path", "marker-command", "marker-container", "/config", "docker exec"} {
			if strings.Contains(body, leak) || strings.Contains(html.UnescapeString(body), leak) {
				t.Errorf("body %q holds %q", body, leak)
			}
		}
	})
}

func TestOutagePageLinksStyleEntry(t *testing.T) {
	link := `<link rel="stylesheet" href="/` + styleAsset + `">`
	t.Run("the style entry's hashed path", func(t *testing.T) {
		if body := spaServe(newOutage(t, outageConfig(t)), http.MethodGet, "/").Body.String(); !strings.Contains(body, link) {
			t.Errorf("body %q does not link %s", body, link)
		}
	})
	for name, edit := range map[string]func(*httpserver.OutageConfig){
		"no style":       func(c *httpserver.OutageConfig) { c.Style = "" },
		"an unbuilt app": func(c *httpserver.OutageConfig) { c.Assets = nil },
	} {
		t.Run(name+" is unstyled", func(t *testing.T) {
			c := outageConfig(t)
			edit(&c)
			if body := spaServe(newOutage(t, c), http.MethodGet, "/").Body.String(); strings.Contains(body, "<link") {
				t.Errorf("body %q links a stylesheet", body)
			}
		})
	}
}

// The classes the page writes, each one @cplieger/ui's system.css ships.
var outageClasses = []string{"cp", "cp-gate", "cp-mono", "cp-panel", "cp-stack"}

var classAttr = regexp.MustCompile(`\sclass="([^"]*)"`)

func TestOutagePageHasNoInlineScriptOrStyle(t *testing.T) {
	c := outageConfig(t)
	c.Files = append(c.Files, httpserver.OutageFile{Setting: "DATA_PATH", Class: httpserver.OutageDamaged})
	for name, cfg := range map[string]httpserver.OutageConfig{"styled": c, "unstyled": func() httpserver.OutageConfig { u := c; u.Assets = nil; return u }()} {
		t.Run(name, func(t *testing.T) {
			body := spaServe(newOutage(t, cfg), http.MethodGet, "/").Body.String()
			if !strings.Contains(body, outageTitle) || !strings.Contains(body, "class=") {
				t.Fatalf("body %q is not the page", body)
			}
			if err := httpserver.CheckShell([]byte(body)); err != nil {
				t.Errorf("CheckShell: %v", err)
			}
			if strings.Contains(strings.ToLower(body), "<script") {
				t.Errorf("body %q holds a script element", body)
			}
			for _, m := range classAttr.FindAllStringSubmatch(body, -1) {
				for class := range strings.FieldsSeq(m[1]) {
					if !slices.Contains(outageClasses, class) {
						t.Errorf("class %q is not a system class the page may write", class)
					}
				}
			}
		})
	}
}

func TestOutagePageServesListedAssets(t *testing.T) {
	h := newOutage(t, outageConfig(t))
	files := spaFiles()
	t.Run("the stylesheet and a font answer their bytes", func(t *testing.T) {
		for name, ct := range map[string]string{styleAsset: "text/css; charset=utf-8", fontAsset: "font/woff2"} {
			rec := spaServe(h, http.MethodGet, "/"+name)
			if rec.Code != http.StatusOK || rec.Body.String() != files[name] {
				t.Errorf("GET /%s = %d %q, want 200 and the file", name, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != ct {
				t.Errorf("GET /%s Content-Type = %q, want %q", name, got, ct)
			}
			if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
				t.Errorf("GET /%s Cache-Control = %q, want immutable", name, got)
			}
			if got, want := rec.Header().Get("ETag"), `"`+sha256Hex(files[name])+`"`; got != want {
				t.Errorf("GET /%s ETag = %q, want the manifest hash %q", name, got, want)
			}
			wantPolicy(t, rec, defaultPolicy)
		}
	})
	t.Run("every listed asset answers as SPA answers it", func(t *testing.T) {
		spa := newSPA(t, spaConfig(t, nil))
		for _, name := range []string{moduleAsset, classicAsset, styleAsset, chunkAsset, fontAsset} {
			for _, header := range [][]string{nil, {"Accept-Encoding", "gzip"}, {"If-None-Match", `"` + sha256Hex(files[name]) + `"`}, {"If-Match", `"other"`}, {"Range", "bytes=0-0"}} {
				want := spaServe(spa, http.MethodGet, "/"+name, header...)
				got := spaServe(h, http.MethodGet, "/"+name, header...)
				// A refusal's envelope carries its own request id, so only its status is compared.
				if got.Code != want.Code || (got.Code != http.StatusPreconditionFailed && !bytes.Equal(got.Body.Bytes(), want.Body.Bytes())) {
					t.Errorf("GET /%s %q = %d (%d bytes), SPA answers %d (%d bytes)", name, header, got.Code, got.Body.Len(), want.Code, want.Body.Len())
				}
				for _, k := range []string{"Content-Type", "Cache-Control", "ETag", "Vary", "Content-Encoding", "Content-Security-Policy"} {
					if g, w := got.Header().Values(k), want.Header().Values(k); !slices.Equal(g, w) {
						t.Errorf("GET /%s %q %s = %q, SPA answers %q", name, header, k, g, w)
					}
				}
			}
		}
	})
	t.Run("a stable entry answers as SPA answers it", func(t *testing.T) {
		sw := strings.Repeat("self.addEventListener('fetch', () => {});\n", 40)
		sc, oc := spaConfig(t, nil), outageConfig(t)
		sc.Assets, oc.Assets = stableTree(t, sw), stableTree(t, sw)
		spa, outage := newSPA(t, sc), newOutage(t, oc)
		for _, header := range [][]string{nil, {"Accept-Encoding", "gzip"}} {
			want := spaServe(spa, http.MethodGet, "/"+stableAsset, header...)
			got := spaServe(outage, http.MethodGet, "/"+stableAsset, header...)
			if got.Code != http.StatusOK || want.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
				t.Errorf("GET /%s %q = %d (%d bytes), SPA answers %d (%d bytes), want both 200 alike", stableAsset, header, got.Code, got.Body.Len(), want.Code, want.Body.Len())
			}
			for _, k := range []string{"Content-Type", "Cache-Control", "ETag", "Vary", "Content-Encoding", "Content-Security-Policy"} {
				if g, w := got.Header().Values(k), want.Header().Values(k); !slices.Equal(g, w) {
					t.Errorf("GET /%s %q %s = %q, SPA answers %q", stableAsset, header, k, g, w)
				}
			}
		}
	})
	t.Run("an unlisted path answers the page", func(t *testing.T) {
		page := spaServe(h, http.MethodGet, "/").Body.String()
		for _, target := range []string{"/assets/missing.css", "/" + moduleAsset + ".map", "/assets/.keep", "/stray.js", "/" + noticeIndex, "/" + httpserver.BundlePath, "/index.html"} {
			rec := spaServe(h, http.MethodGet, target)
			wantOutagePage(t, rec)
			if rec.Body.String() != page {
				t.Errorf("GET %s body = %q, want the page", target, rec.Body.String())
			}
		}
	})
}
