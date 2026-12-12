package webbundle

import (
	"fmt"
	"image"
	"net/url"
	"path"
	"strings"
)

// The icon sizes Build draws, in px.
const (
	tabIcon   = 32 // rel=icon
	badgeIcon = 96 // the notification badge
	touchIcon = 180
	smallIcon = 192
	largeIcon = 512
)

// uiIcons is the folder of the installed @cplieger/ui package a shortcut's
// icon is read from, the one ui's ./icons/svg/* export names.
const uiIcons = "node_modules/@cplieger/ui/icons/svg/"

// iconSet is what writeIcons wrote: the served URLs the shells link and
// CP_BUILD names, and every file under Src it shipped or drew from.
type iconSet struct {
	mark, tab, touch, manifest string
	icon, badge                string
	files                      []string
}

// composition draws one output of the icon set at a size.
type composition func(size int) (image.Image, error)

// iconOutput is one composition of the icon set, drawn at each size.
type iconOutput struct {
	draw  composition
	stem  string
	sizes []int
}

// iconOutputs are the PNGs of docs/icons.md's icon set.
func (br *brandArt) iconOutputs() []iconOutput {
	return []iconOutput{
		{br.anyIcon, "icon-any", []int{tabIcon, touchIcon, smallIcon, largeIcon}},
		{br.maskableIcon, "icon-maskable", []int{smallIcon, largeIcon}},
		{br.monochromeIcon, "icon-monochrome", []int{badgeIcon, smallIcon, largeIcon}},
	}
}

func (br *brandArt) anyIcon(size int) (image.Image, error) {
	if br.tile != nil {
		return composeOverride(*br.tile, br.fill, size)
	}
	return composeTile(br.mark, br.fill, size, tileBox)
}

func (br *brandArt) maskableIcon(size int) (image.Image, error) {
	if br.maskable != nil {
		return composeOverride(*br.maskable, br.fill, size)
	}
	return composeTile(br.mark, br.fill, size, maskableBox)
}

func (br *brandArt) monochromeIcon(size int) (image.Image, error) {
	if br.monochrome != nil {
		return composeMonochrome(*br.monochrome, size, monochromeBox)
	}
	return composeMonochrome(br.mark, size, monochromeBox)
}

// writeIcons draws the icon set, the mark and the shortcut icons into t as
// hashed files under assets/, then writes the manifest listing them.
func (b *build) writeIcons(t *tree) (iconSet, error) {
	br := &b.brand
	urls, err := br.writePNGs(t)
	if err != nil {
		return iconSet{}, err
	}
	mark, err := writeHashedFile(t, br.mark.file, br.mark.body)
	if err != nil {
		return iconSet{}, err
	}
	set := iconSet{
		mark: servedURL(mark), tab: urls["icon-any-32"], touch: urls["icon-any-180"],
		icon: urls["icon-any-192"], badge: urls["icon-monochrome-96"], files: br.files(),
	}
	shortcutIcons := map[string]string{}
	for _, s := range b.manifest.Shortcuts {
		if _, ok := shortcutIcons[s.Icon]; ok {
			continue
		}
		a := b.shortcuts[s.Icon]
		u, serr := b.writeShortcutIcon(t, s.Icon, a)
		if serr != nil {
			return iconSet{}, serr
		}
		shortcutIcons[s.Icon], set.files = u, append(set.files, a.file)
	}
	manifest, err := b.writeManifest(t, manifestIcons(urls), shortcutIcons)
	if err != nil {
		return iconSet{}, err
	}
	set.manifest = servedURL(manifest)
	return set, nil
}

// writePNGs checks that each of the brand's SVGs draws something, then
// writes the icon set and returns each PNG's served URL by its stem.
func (br *brandArt) writePNGs(t *tree) (map[string]string, error) {
	for _, a := range []*svgArt{&br.mark, br.tile, br.maskable, br.monochrome} {
		if a == nil {
			continue
		}
		if err := checkDraws(*a); err != nil {
			return nil, err
		}
	}
	urls := map[string]string{}
	for _, o := range br.iconOutputs() {
		for _, size := range o.sizes {
			stem := fmt.Sprintf("%s-%d", o.stem, size)
			p, err := writeIcon(t, stem, size, o.draw)
			if err != nil {
				return nil, err
			}
			urls[stem] = servedURL(p)
		}
	}
	return urls, nil
}

// manifestIcons lists the manifest's 192 and 512 px icons of each purpose;
// an icon is never listed with two purposes, since art drawn for a mask's
// safe zone looks small unmasked and art drawn to the edge loses its edges
// under a mask (https://www.w3.org/TR/appmanifest/#icon-masks).
func manifestIcons(urls map[string]string) []webIcon {
	icons := make([]webIcon, 0, 6)
	for _, purpose := range []string{"", "maskable", "monochrome"} {
		stem := "icon-" + cmpOr(purpose, "any")
		for _, size := range []int{smallIcon, largeIcon} {
			icons = append(icons, pngIcon(urls[fmt.Sprintf("%s-%d", stem, size)], size, purpose))
		}
	}
	return icons
}

// checkShortcutIcons reads and checks each shortcut's ui icon, once per
// Icon, before Out is cleared.
func (b *build) checkShortcutIcons() error {
	b.shortcuts = map[string]svgArt{}
	for i, s := range b.manifest.Shortcuts {
		if _, ok := b.shortcuts[s.Icon]; ok {
			continue
		}
		a, err := b.readSVG(fmt.Sprintf("Config.Manifest.Shortcuts[%d].Icon %q", i, s.Icon), uiIcons+s.Icon+".svg", false)
		if err != nil {
			return err
		}
		b.shortcuts[s.Icon] = a
	}
	return nil
}

// writeShortcutIcon draws a, the ui icon named icon, as a tile and returns
// its served URL.
func (b *build) writeShortcutIcon(t *tree, icon string, a svgArt) (string, error) {
	if err := checkDraws(a); err != nil {
		return "", err
	}
	p, err := writeIcon(t, "shortcut-"+icon+"-192", smallIcon, func(size int) (image.Image, error) {
		return composeTile(a, b.brand.fill, size, tileBox)
	})
	return servedURL(p), err
}

// writeIcon draws one PNG at size and writes it as assets/<stem>-<hash>.png.
func writeIcon(t *tree, stem string, size int, draw composition) (string, error) {
	img, err := draw(size)
	if err != nil {
		return "", err
	}
	body, err := encodePNG(img)
	if err != nil {
		return "", err
	}
	return t.writeHashed(stem, ".png", body)
}

// writeHashedFile writes body, the bytes of the file at p under Src, into t
// as a hashed asset named after it.
func writeHashedFile(t *tree, p string, body []byte) (string, error) {
	ext := path.Ext(p)
	return t.writeHashed(strings.TrimSuffix(path.Base(p), ext), ext, body)
}

// servedURL is the root URL a browser requests the file at p, a slash path
// in the tree, by: each segment escaped, so a '#', '?' or '%' in a
// committed file's name is part of the path, not a fragment, a query or an
// escape (https://url.spec.whatwg.org/#path-state).
func servedURL(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return "/" + strings.Join(segs, "/")
}
