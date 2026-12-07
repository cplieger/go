package webbundle

import (
	"errors"
	"fmt"
	"image/png"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

// The PNG sizes Build writes: the browser tab, apple-touch-icon, and the
// manifest's two icons.
const (
	tabIcon   = 32
	touchIcon = 180
	smallIcon = 192
	largeIcon = 512
)

// pngSizes are the PNGs each purpose needs; only an "any" icon is shown
// outside an installed app, so only it has the tab and touch sizes.
var pngSizes = map[IconPurpose][]int{
	PurposeAny:        {tabIcon, touchIcon, smallIcon, largeIcon},
	PurposeMaskable:   {smallIcon, largeIcon},
	PurposeMonochrome: {smallIcon, largeIcon},
}

// purposes is the order the manifest lists the icons in.
var purposes = []IconPurpose{PurposeAny, PurposeMaskable, PurposeMonochrome}

func purposeName(p IconPurpose) string {
	if p == PurposeAny {
		return "any"
	}
	return string(p)
}

var hexColour = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// checkIcons checks Icon, IconPNGs and Manifest.
func (b *build) checkIcons(c *Config) error {
	committed, err := splitIconPNGs(c.IconPNGs)
	if err != nil {
		return err
	}
	switch {
	case c.Icon == "" && len(committed) > 0:
		return errors.New("webbundle: Config.IconPNGs is set and Config.Icon is not; the PNGs are the icon's")
	case c.Icon != "" && committed[PurposeAny] == nil:
		return fmt.Errorf("webbundle: Config.Icon is set and Config.IconPNGs names no PurposeAny PNG; commit %s as PNGs at %d, %d, %d and %d px and name each in Config.IconPNGs", c.Icon, tabIcon, touchIcon, smallIcon, largeIcon)
	case c.Manifest != "" && c.Icon == "":
		return errors.New("webbundle: Config.Manifest is set and Config.Icon is not; the manifest's icons come from Config.IconPNGs")
	}
	for _, p := range purposes[1:] {
		if committed[p] != nil && c.Manifest == "" {
			return fmt.Errorf("webbundle: Config.IconPNGs holds %s PNGs and Config.Manifest is not set; a %s icon is listed only in the manifest", p, p)
		}
	}
	if c.Icon != "" {
		if ierr := b.checkIcon(c.Icon, committed); ierr != nil {
			return ierr
		}
	}
	if c.Manifest != "" {
		b.manifest, err = b.readManifest(c.Manifest)
	}
	return err
}

// checkIcon checks the SVG Icon names and each committed PNG.
func (b *build) checkIcon(icon string, committed map[IconPurpose]map[int]string) error {
	p, err := b.srcFile("Icon", icon)
	if err != nil {
		return err
	}
	if path.Ext(p) != ".svg" {
		return fmt.Errorf("webbundle: Icon %s is not an .svg file", icon)
	}
	b.icon, b.pngs = p, map[IconPurpose]map[int]string{}
	for purpose, pngs := range committed {
		if b.pngs[purpose], err = b.checkIconPNGs(pngs); err != nil {
			return err
		}
	}
	return nil
}

// splitIconPNGs sorts IconPNGs by purpose, refusing a purpose or size Build
// writes no PNG for and a purpose missing one of its sizes.
func splitIconPNGs(pngs map[IconPNG]string) (map[IconPurpose]map[int]string, error) {
	out := map[IconPurpose]map[int]string{}
	for k, name := range pngs {
		sizes, ok := pngSizes[k.Purpose]
		switch {
		case !ok:
			return nil, fmt.Errorf("webbundle: Config.IconPNGs holds purpose %q; the purposes are PurposeAny, PurposeMaskable and PurposeMonochrome", k.Purpose)
		case !slices.Contains(sizes, k.Size):
			return nil, fmt.Errorf("webbundle: Config.IconPNGs holds a %d px %s PNG; the %s sizes are %v", k.Size, purposeName(k.Purpose), purposeName(k.Purpose), sizes)
		case out[k.Purpose] == nil:
			out[k.Purpose] = map[int]string{}
		}
		out[k.Purpose][k.Size] = name
	}
	for _, p := range purposes {
		for _, size := range pngSizes[p] {
			if _, ok := out[p][size]; out[p] != nil && !ok {
				return nil, fmt.Errorf("webbundle: Config.IconPNGs has no %d px %s PNG; it names one for each of %v", size, purposeName(p), pngSizes[p])
			}
		}
	}
	return out, nil
}

// checkIconPNGs checks that each committed PNG is a PNG file of its size
// and returns their resolved paths by size.
func (b *build) checkIconPNGs(committed map[int]string) (map[int]string, error) {
	pngs := make(map[int]string, len(committed))
	for size, name := range committed {
		p, err := b.srcFile("icon PNG", name)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(filepath.Join(b.src, filepath.FromSlash(p)))
		if err != nil {
			return nil, fmt.Errorf("webbundle: icon PNG %s: %w", p, err)
		}
		cfg, err := png.DecodeConfig(f)
		f.Close()
		switch {
		case err != nil:
			return nil, fmt.Errorf("webbundle: icon PNG %s is no PNG: %w", p, err)
		case cfg.Width != size || cfg.Height != size:
			return nil, fmt.Errorf("webbundle: icon PNG %s is %dx%d, not %d px square", p, cfg.Width, cfg.Height, size)
		}
		pngs[size] = p
	}
	return pngs, nil
}

// writeIcons writes the icon, its PNGs and the manifest into t as hashed
// files under assets/ and returns the attributes of the link elements each
// shell's head ends with.
func (b *build) writeIcons(t *tree) ([][]html.Attribute, error) {
	if b.icon == "" {
		return nil, nil
	}
	svgPath, err := b.copyHashed(t, b.icon, ".svg")
	if err != nil {
		return nil, err
	}
	written := map[IconPurpose]map[int]string{}
	for purpose, pngs := range b.pngs {
		written[purpose] = make(map[int]string, len(pngs))
		for size, p := range pngs {
			if written[purpose][size], err = b.copyHashed(t, p, ".png"); err != nil {
				return nil, err
			}
		}
	}
	shown := written[PurposeAny]
	links := make([][]html.Attribute, 0, len(iconRels)+1)
	links = append(links,
		[]html.Attribute{{Key: relAttr, Val: relIcon}, {Key: hrefAttr, Val: "/" + svgPath}, {Key: typeAttr, Val: "image/svg+xml"}},
		[]html.Attribute{{Key: relAttr, Val: relIcon}, {Key: hrefAttr, Val: "/" + shown[tabIcon]}, {Key: "sizes", Val: fmt.Sprintf("%[1]dx%[1]d", tabIcon)}, {Key: typeAttr, Val: "image/png"}},
		[]html.Attribute{{Key: relAttr, Val: relTouchIcon}, {Key: hrefAttr, Val: "/" + shown[touchIcon]}},
	)
	if b.manifest == nil {
		return links, nil
	}
	var icons []any
	for _, purpose := range purposes {
		if pngs, ok := written[purpose]; ok {
			icons = append(icons, manifestIcons(pngs, purpose)...)
		}
	}
	p, err := b.manifest.write(t, b.src, icons)
	if err != nil {
		return nil, err
	}
	return append(links, []html.Attribute{{Key: relAttr, Val: relManifest}, {Key: hrefAttr, Val: "/" + p}}), nil
}

// copyHashed writes the file at p, a slash path under Src, into t as a
// hashed asset named after it.
func (b *build) copyHashed(t *tree, p, ext string) (string, error) {
	body, err := os.ReadFile(filepath.Join(b.src, filepath.FromSlash(p)))
	if err != nil {
		return "", fmt.Errorf("webbundle: icon %s: %w", p, err)
	}
	return t.writeHashed(strings.TrimSuffix(path.Base(p), ext), ext, body)
}

// iconFiles lists every file under Src writeIcons copies into the tree: the
// SVG, the PNGs, the manifest and its src files.
func (b *build) iconFiles() []string {
	var files []string
	if b.icon != "" {
		files = append(files, b.icon)
	}
	for _, pngs := range b.pngs {
		files = append(files, slices.Collect(maps.Values(pngs))...)
	}
	if b.manifest != nil {
		files = append(files, b.manifest.path)
		for _, s := range b.manifest.srcs {
			files = append(files, s.file)
		}
	}
	return files
}

// manifestIcons lists the manifest's 192 and 512 px icons of one purpose;
// an icon is never listed with two purposes, since art drawn for a mask's
// safe zone looks small unmasked and art drawn to the edge loses its edges
// under a mask (https://www.w3.org/TR/appmanifest/#icon-masks).
func manifestIcons(pngs map[int]string, purpose IconPurpose) []any {
	icons := make([]any, 0, 2)
	for _, size := range []int{smallIcon, largeIcon} {
		icon := map[string]any{srcMember: "/" + pngs[size], "sizes": fmt.Sprintf("%[1]dx%[1]d", size), "type": "image/png"}
		if purpose != PurposeAny {
			icon["purpose"] = string(purpose)
		}
		icons = append(icons, icon)
	}
	return icons
}

// iconRels are the link relations Build writes for the icon, so a shell
// carrying one of its own would name a second icon.
var iconRels = []string{relIcon, relTouchIcon, relManifest}

const (
	relIcon      = "icon"
	relTouchIcon = "apple-touch-icon"
	relManifest  = "manifest"
)
