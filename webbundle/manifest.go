package webbundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The limits of the app's manifest members. The rune caps follow the
// platforms' displays: Chrome truncates a short_name past about 12
// characters under a launcher icon, and 45 runes holds every install
// dialog's name line.
const (
	maxName        = 45
	maxShortName   = 12
	maxDescription = 300
	maxShortcuts   = 3
	maxShortcutURL = 512
)

// uiIconName is a @cplieger/ui icon's file stem under icons/svg/.
var uiIconName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func checkManifest(m *Manifest) error {
	for _, f := range []struct {
		field, value string
		limit        int
	}{
		{"Name", m.Name, maxName},
		{"ShortName", m.ShortName, maxShortName},
		{"Description", m.Description, maxDescription},
	} {
		if err := checkText("Config.Manifest."+f.field, f.value, f.limit); err != nil {
			return err
		}
	}
	if n := len(m.Shortcuts); n > maxShortcuts {
		return fmt.Errorf("webbundle: Config.Manifest.Shortcuts holds %d shortcuts, more than %d", n, maxShortcuts)
	}
	for i := range m.Shortcuts {
		if err := checkShortcut(fmt.Sprintf("Config.Manifest.Shortcuts[%d]", i), &m.Shortcuts[i]); err != nil {
			return err
		}
	}
	return nil
}

func checkShortcut(at string, s *Shortcut) error {
	if err := checkText(at+".Name", s.Name, maxName); err != nil {
		return err
	}
	if err := checkShortcutURL(s.URL); err != nil {
		return fmt.Errorf("webbundle: %s.URL %w", at, err)
	}
	if !uiIconName.MatchString(s.Icon) {
		return fmt.Errorf(`webbundle: %s.Icon %q is not a @cplieger/ui icon name such as "library"`, at, s.Icon)
	}
	return nil
}

// checkText checks one member of text a platform shows: present, valid
// UTF-8, at most limit runes, no control character and no white space at
// either end.
func checkText(field, s string, limit int) error {
	var why string
	n := utf8.RuneCountInString(s)
	r, ctl := control(s)
	switch {
	case s == "":
		why = "is empty"
	case !utf8.ValidString(s):
		why = "is not valid UTF-8"
	case n > limit:
		why = fmt.Sprintf("is %d runes, over %d", n, limit)
	case ctl:
		why = fmt.Sprintf("holds the control character %U", r)
	case strings.TrimSpace(s) != s:
		why = "starts or ends with white space"
	default:
		return nil
	}
	return fmt.Errorf("webbundle: %s %q %s", field, s, why)
}

// control returns the first control character of s (U+0000 to U+001F,
// U+007F to U+009F).
func control(s string) (rune, bool) {
	for _, r := range s {
		if unicode.IsControl(r) {
			return r, true
		}
	}
	return 0, false
}

// checkShortcutURL refuses a shortcut URL that is not a valid path from the
// origin's root: a browser resolves "//host" and "/\host" to another host,
// and a JSON encoder writes invalid UTF-8 as U+FFFD, so the manifest would
// hold another URL. Its reasons never quote the URL, which can carry a
// credential.
func checkShortcutURL(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("is not valid UTF-8")
	}
	if r, ok := control(s); ok {
		return fmt.Errorf("holds the control character %U", r)
	}
	if n := len(pathEncoded(s)); n > maxShortcutURL {
		return fmt.Errorf("is %d bytes as written to the manifest, over %d", n, maxShortcutURL)
	}
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsRune(s, '\\') {
		return errors.New(`is not a root-relative URL such as "/app/"`)
	}
	// PathUnescape reads every escape, the query's and fragment's too.
	if _, err := url.PathUnescape(s); err != nil {
		return errors.New(`holds a "%" that two hex digits do not follow`)
	}
	if dotSegment(s[:pathEnd(s)]) {
		return errors.New("holds a dot segment")
	}
	return nil
}

// pathEncoded is the root-relative URL s with each raw '|' and '^' of its
// path written %7C and %5E, which httpserver.CanonicalPaths requires and a
// browser does not do for it. Its escapes, query and fragment are left as
// written.
func pathEncoded(s string) string {
	end := pathEnd(s)
	return pathReserved.Replace(s[:end]) + s[end:]
}

// pathEnd is the length of the URL s's path, up to its query or fragment.
func pathEnd(s string) int {
	if end := strings.IndexAny(s, "?#"); end >= 0 {
		return end
	}
	return len(s)
}

var pathReserved = strings.NewReplacer("|", "%7C", "^", "%5E")

// webManifest is the manifest Build writes, its members in this order.
type webManifest struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	ShortName       string        `json:"short_name"`
	Description     string        `json:"description"`
	StartURL        string        `json:"start_url"`
	Scope           string        `json:"scope"`
	Display         string        `json:"display"`
	LaunchHandler   launchHandler `json:"launch_handler"`
	ThemeColor      string        `json:"theme_color"`
	BackgroundColor string        `json:"background_color"`
	ColorSchemeDark colourScheme  `json:"color_scheme_dark"`
	Icons           []webIcon     `json:"icons"`
	Shortcuts       []webShortcut `json:"shortcuts,omitempty"`
}

type launchHandler struct {
	ClientMode string `json:"client_mode"`
}

type colourScheme struct {
	ThemeColor      string `json:"theme_color"`
	BackgroundColor string `json:"background_color"`
}

type webIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose,omitempty"`
}

type webShortcut struct {
	Name  string    `json:"name"`
	URL   string    `json:"url"`
	Icons []webIcon `json:"icons"`
}

// writeManifest writes the manifest as a hashed asset, the app's members
// from b and the icons Build drew; shortcutIcons holds each shortcut
// icon's served URL by its name.
func (b *build) writeManifest(t *tree, icons []webIcon, shortcutIcons map[string]string) (string, error) {
	m := webManifest{
		ID:              "/",
		Name:            b.manifest.Name,
		ShortName:       b.manifest.ShortName,
		Description:     b.manifest.Description,
		StartURL:        "/",
		Scope:           "/",
		Display:         "standalone",
		LaunchHandler:   launchHandler{ClientMode: "focus-existing"},
		ThemeColor:      b.theme.Light.Shell,
		BackgroundColor: b.theme.Light.Page,
		ColorSchemeDark: colourScheme{ThemeColor: b.theme.Dark.Shell, BackgroundColor: b.theme.Dark.Page},
		Icons:           icons,
	}
	for _, s := range b.manifest.Shortcuts {
		m.Shortcuts = append(m.Shortcuts, webShortcut{Name: s.Name, URL: pathEncoded(s.URL), Icons: []webIcon{pngIcon(shortcutIcons[s.Icon], smallIcon, "")}})
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return "", fmt.Errorf("webbundle: the manifest: %w", err)
	}
	return t.writeHashed("manifest", ".webmanifest", body.Bytes())
}

func pngIcon(src string, size int, purpose string) webIcon {
	return webIcon{Src: src, Sizes: fmt.Sprintf("%[1]dx%[1]d", size), Type: "image/png", Purpose: purpose}
}
