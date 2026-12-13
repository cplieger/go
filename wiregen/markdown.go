package wiregen

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/textsafe"
)

// mdKind is the field a text fills, which sets its limit and whether it may
// hold headings.
type mdKind uint8

const (
	mdRowDescription mdKind = iota + 1
	mdAreaDescription
	mdInfoDescription
	mdConceptBody
)

func (k mdKind) limit() int {
	if k == mdRowDescription || k == mdAreaDescription {
		return 16 << 10
	}
	return 64 << 10
}

type mdBlockKind uint8

const (
	mdParagraph mdBlockKind = iota + 1
	mdHeading
	mdBulletList
	mdOrderedList
	mdCodeBlock
)

type mdBlock struct {
	info   string       // mdCodeBlock
	inline []mdInline   // mdParagraph, mdHeading
	items  [][]mdInline // mdBulletList, mdOrderedList
	code   []string     // mdCodeBlock, verbatim
	level  int          // mdHeading: 1 or 2
	kind   mdBlockKind
}

type mdInlineKind uint8

const (
	mdText mdInlineKind = iota + 1
	mdSoftBreak
	mdCode
	mdEmph
	mdStrong
	mdLink
	mdAutolink
)

type mdInline struct {
	text     string // mdText, mdCode, mdAutolink's URL
	target   string // mdLink: an https URL or #<logical anchor>
	children []mdInline
	kind     mdInlineKind
}

type mdLineKind uint8

const (
	mdLineText mdLineKind = iota + 1
	mdLineFence
	mdLineHeading
	mdLineBullet
	mdLineOrdered
)

type mdLine struct {
	content string // the text after a heading's or item's marker, a fence's info
	number  string // mdLineOrdered
	at      int    // the offset of content
	level   int    // mdLineHeading
	indent  int    // a list item's continuation indent
	kind    mdLineKind
}

type mdParser struct {
	h1    map[string]int
	h2    map[string]int
	field string
	src   string
	kind  mdKind
	seen1 bool
}

// parseMarkdown parses text as wiregen's Markdown subset for the field an
// error names ("row jobs.list Description"). The subset is a strict subset of
// CommonMark 0.31.2 with CommonMark's meaning, since OAS 3.1.1 section 4.3
// makes every description CommonMark and other viewers read the served
// document: text CommonMark reads as anything else is refused with a fix.
// CRLF becomes LF first, so the limit and every position count the result.
func parseMarkdown(field string, kind mdKind, text string) ([]mdBlock, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if len(text) > kind.limit() {
		return nil, fmt.Errorf("wiregen: %s: the text is %d bytes, over its limit of %d; shorten it", field, len(text), kind.limit())
	}
	p := &mdParser{field: field, kind: kind, src: text, h1: map[string]int{}, h2: map[string]int{}}
	if err := p.checkRunes(); err != nil {
		return nil, err
	}
	return p.blocks()
}

func (p *mdParser) errAt(off int, what, fix string) error {
	line, col := 1, 1
	for _, r := range p.src[:off] {
		if r == '\n' {
			line, col = line+1, 1
		} else {
			col++
		}
	}
	return fmt.Errorf("wiregen: %s, line %d column %d: %s; %s", p.field, line, col, what, fix)
}

func (p *mdParser) lineOf(off int) int { return strings.Count(p.src[:off], "\n") + 1 }

// checkRunes refuses what textsafe.IsUnsafeMultiLine reports, U+FEFF and a
// lone CR; a tab is the block pass's, since a fenced block may hold one.
func (p *mdParser) checkRunes() error {
	for off, r := range p.src {
		switch {
		case r == utf8.RuneError && !strings.HasPrefix(p.src[off:], "\uFFFD"):
			return p.errAt(off, "a byte that is not UTF-8", "save the text as UTF-8")
		case r == '\r':
			return p.errAt(off, "a carriage return outside a CRLF line ending", "delete it")
		case r == '\uFEFF':
			return p.errAt(off, "U+FEFF, a byte order mark", "delete it")
		case r != '\t' && textsafe.IsUnsafeMultiLine(r):
			return p.errAt(off, fmt.Sprintf("U+%04X, a control, bidi or line-separator character", r), "delete it")
		}
	}
	return nil
}

func (p *mdParser) blocks() ([]mdBlock, error) {
	lines := strings.Split(p.src, "\n")
	starts := make([]int, len(lines))
	for i, off := 0, 0; i < len(lines); i++ {
		starts[i] = off
		off += len(lines[i]) + 1
	}
	var out []mdBlock
	for i := 0; i < len(lines); {
		if lines[i] == "" {
			i++
			continue
		}
		b, next, err := p.block(lines, starts, i)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
		i = next
	}
	return out, nil
}

func (p *mdParser) block(lines []string, starts []int, i int) (mdBlock, int, error) {
	l, err := p.classify(lines[i], starts[i])
	if err != nil {
		return mdBlock{}, 0, err
	}
	switch l.kind {
	case mdLineFence:
		return p.fence(lines, starts, i, l.content)
	case mdLineHeading:
		b, err := p.heading(l, starts[i])
		return b, i + 1, err
	case mdLineBullet, mdLineOrdered:
		if i > 0 && lines[i-1] != "" {
			return mdBlock{}, 0, p.errAt(starts[i], "a list with no blank line before it", "leave a blank line above the list")
		}
		return p.list(lines, starts, i, l)
	default:
		return p.paragraph(lines, starts, i)
	}
}

func (p *mdParser) lineChecks(line string, off int) error {
	if t := strings.TrimRight(line, " \t"); len(t) < len(line) {
		return p.errAt(off+len(t), "white space at the end of a line", "delete it")
	}
	if i := strings.IndexByte(line, '\t'); i >= 0 {
		return p.errAt(off+i, "a tab outside a code block", "use spaces")
	}
	return nil
}

func (p *mdParser) classify(line string, off int) (mdLine, error) {
	if err := p.lineChecks(line, off); err != nil {
		return mdLine{}, err
	}
	if line[0] == ' ' {
		return mdLine{}, p.errAt(off, "an indented line, which CommonMark reads as code from four spaces", "remove the indentation, or use a fenced code block")
	}
	return p.blockStart(line, off)
}

// blockStart reads which block a line at column 0 opens, refusing each line
// CommonMark would read as a block the subset lacks.
func (p *mdParser) blockStart(s string, off int) (mdLine, error) {
	switch {
	case strings.HasPrefix(s, "```"):
		return p.fenceStart(s, off)
	case strings.HasPrefix(s, "~~~"):
		return mdLine{}, p.errAt(off, "a ~~~ fence", "fence the block with ```")
	case s[0] == '#':
		return p.headingStart(s, off)
	case s[0] == '>':
		return mdLine{}, p.errAt(off, "a block quote", `escape the > as \>`)
	case s[0] == '|':
		return mdLine{}, p.errAt(off, "a table row", "write the rows as a list")
	case strings.Trim(s, "=") == "" || strings.Trim(s, "-") == "":
		return mdLine{}, p.errAt(off, "a line of only = or -, which CommonMark reads as a heading underline or a rule", `delete it, or escape its first character with \`)
	case isThematicBreak(s):
		return mdLine{}, p.errAt(off, "a thematic break", "delete it")
	}
	return p.listStart(s, off)
}

func (p *mdParser) fenceStart(s string, off int) (mdLine, error) {
	info := s[3:]
	switch {
	case info == "" || isFenceInfo(info):
		return mdLine{kind: mdLineFence, content: info}, nil
	case info[0] == '`':
		return mdLine{}, p.errAt(off, "a fence of more than three backticks", "open and close the block with exactly ```")
	default:
		return mdLine{}, p.errAt(off, "a fence info string other than 1 to 16 of a-z, 0-9 and -", "write ```go, or ``` alone")
	}
}

func isFenceInfo(s string) bool {
	if len(s) > 16 {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func (p *mdParser) headingStart(s string, off int) (mdLine, error) {
	n := len(s) - len(strings.TrimLeft(s, "#"))
	rest := s[n:]
	switch {
	case n > 6 || rest != "" && rest[0] != ' ':
		return mdLine{}, p.errAt(off, "a # at a line's start that is not a heading", `escape it as \#`)
	case rest == "":
		return mdLine{}, p.errAt(off, "an empty heading", "give it text or delete the line")
	case n > 2:
		return mdLine{}, p.errAt(off, fmt.Sprintf("a level %d heading", n), "the subset has # and ## only")
	case p.kind == mdRowDescription:
		return mdLine{}, p.errAt(off, "a heading, which a row description cannot hold", "drop the #, or move the text to the area's description")
	case rest[1] == ' ':
		return mdLine{}, p.errAt(off, "more than one space after the #", "leave one")
	}
	text := rest[1:]
	if t := strings.TrimRight(text, "#"); len(t) < len(text) && (t == "" || strings.HasSuffix(t, " ")) {
		return mdLine{}, p.errAt(off, "a heading closed with #", "drop the closing #s")
	}
	return mdLine{kind: mdLineHeading, level: n, content: text, at: off + n + 1}, nil
}

func isThematicBreak(s string) bool {
	t := strings.ReplaceAll(s, " ", "")
	return len(t) >= 3 && strings.Trim(t, t[:1]) == "" && strings.ContainsAny(t[:1], "*-_")
}

func (p *mdParser) listStart(s string, off int) (mdLine, error) {
	switch {
	case strings.HasPrefix(s, "- "):
		return p.item(mdLine{kind: mdLineBullet, indent: 2}, s, off)
	case s == "*" || s == "+" || strings.HasPrefix(s, "* ") || strings.HasPrefix(s, "+ "):
		return mdLine{}, p.errAt(off, "a * or + bullet", "write the item as - text")
	}
	d := len(s) - len(strings.TrimLeft(s, "0123456789"))
	if d == 0 || d > 9 || d == len(s) || s[d] != '.' && s[d] != ')' {
		return mdLine{kind: mdLineText}, nil
	}
	rest := s[d+1:]
	switch {
	case rest == "":
		return mdLine{}, p.errAt(off, "an empty list item", "give the item text or delete the line")
	case rest[0] != ' ':
		return mdLine{kind: mdLineText}, nil
	case s[d] == ')':
		return mdLine{}, p.errAt(off, fmt.Sprintf("a %s list marker", s[:d+1]), "write it as "+s[:d]+".")
	}
	return p.item(mdLine{kind: mdLineOrdered, indent: d + 2, number: s[:d]}, s, off)
}

func (p *mdParser) item(l mdLine, s string, off int) (mdLine, error) {
	if len(s) == l.indent {
		return mdLine{}, p.errAt(off, "an empty list item", "give the item text or delete the line")
	}
	if s[l.indent] == ' ' {
		return mdLine{}, p.errAt(off, "more than one space after the list marker", "leave one")
	}
	l.content, l.at = s[l.indent:], off+l.indent
	return l, nil
}

func (p *mdParser) fence(lines []string, starts []int, i int, info string) (mdBlock, int, error) {
	b := mdBlock{kind: mdCodeBlock, info: info}
	for j := i + 1; j < len(lines); j++ {
		line := lines[j]
		if line == "```" {
			return b, j + 1, nil
		}
		if t := strings.TrimRight(line, " \t"); len(t) < len(line) {
			return mdBlock{}, 0, p.errAt(starts[j]+len(t), "white space at the end of a line", "delete it")
		}
		if t := strings.TrimLeft(line, " "); len(line)-len(t) < 4 && strings.HasPrefix(t, "```") {
			return mdBlock{}, 0, p.errAt(starts[j], "a code block line that starts with ```", "indent it by four spaces or change it")
		}
		b.code = append(b.code, line)
	}
	return mdBlock{}, 0, p.errAt(starts[i], "a code block with no closing ```", "close it with a line of ```")
}

func (p *mdParser) heading(l mdLine, lineAt int) (mdBlock, error) {
	var span mdSpan
	span.add(l.content, l.at)
	inl, err := p.inlines(&span, true)
	if err != nil {
		return mdBlock{}, err
	}
	text := mdPlain(inl)
	if r, _ := utf8.DecodeLastRuneInString(text); strings.ContainsRune(".,;:!。，；：！", r) {
		return mdBlock{}, p.errAt(lineAt, fmt.Sprintf("a heading ending in %q", string(r)), "drop the punctuation")
	}
	if l.level == 2 && !p.seen1 {
		return mdBlock{}, p.errAt(lineAt, "a ## with no # above it", "start the text's headings with #")
	}
	siblings := p.h2
	if l.level == 1 {
		p.seen1, siblings, p.h2 = true, p.h1, map[string]int{}
	}
	if at, ok := siblings[text]; ok {
		return mdBlock{}, p.errAt(lineAt, fmt.Sprintf("a heading that repeats the one on line %d under the same parent", p.lineOf(at)), "rename one")
	}
	siblings[text] = lineAt
	return mdBlock{kind: mdHeading, level: l.level, inline: inl}, nil
}

func (p *mdParser) paragraph(lines []string, starts []int, i int) (mdBlock, int, error) {
	var span mdSpan
	span.add(lines[i], starts[i])
	j := i + 1
	for ; j < len(lines) && lines[j] != ""; j++ {
		l, err := p.classify(lines[j], starts[j])
		if err != nil {
			return mdBlock{}, 0, err
		}
		if l.kind == mdLineBullet || l.kind == mdLineOrdered {
			return mdBlock{}, 0, p.errAt(starts[j], "a list with no blank line before it", "leave a blank line above the list")
		}
		if l.kind != mdLineText {
			break
		}
		span.add("\n", starts[j]-1)
		span.add(lines[j], starts[j])
	}
	inl, err := p.inlines(&span, false)
	if err != nil {
		return mdBlock{}, 0, err
	}
	if len(inl) == 1 && (inl[0].kind == mdEmph || inl[0].kind == mdStrong) {
		if r, _ := utf8.DecodeLastRuneInString(mdPlain(inl)); !strings.ContainsRune(".,;:!?。，；：！？", r) {
			return mdBlock{}, 0, p.errAt(starts[i], "a paragraph that is one emphasis alone, which reads as a heading", "make it a heading or a sentence")
		}
	}
	return mdBlock{kind: mdParagraph, inline: inl}, j, nil
}

func (p *mdParser) list(lines []string, starts []int, i int, cur mdLine) (mdBlock, int, error) {
	b := mdBlock{kind: mdBulletList}
	if cur.kind == mdLineOrdered {
		b.kind = mdOrderedList
	}
	for j := i; ; {
		if err := p.numbered(cur, len(b.items)+1, starts[j]); err != nil {
			return mdBlock{}, 0, err
		}
		inl, next, err := p.listItem(lines, starts, j, cur)
		if err != nil {
			return mdBlock{}, 0, err
		}
		b.items = append(b.items, inl)
		if next == len(lines) {
			return b, next, nil
		}
		if lines[next] == "" {
			return b, next, p.listEnd(lines, starts, next, cur.kind)
		}
		if cur, err = p.nextItem(lines[next], starts[next], cur); err != nil {
			return mdBlock{}, 0, err
		}
		j = next
	}
}

// nextItem reads the line after an item, which must be the list's next item.
func (p *mdParser) nextItem(line string, off int, cur mdLine) (mdLine, error) {
	if line[0] == ' ' {
		return mdLine{}, p.errAt(off, fmt.Sprintf("an item's continuation indented by other than %d spaces", cur.indent), fmt.Sprintf("indent it by exactly %d", cur.indent))
	}
	l, err := p.classify(line, off)
	if err == nil && l.kind != cur.kind {
		err = p.errAt(off, "a list with no blank line after it", fmt.Sprintf("leave a blank line below the list, or indent the line by %d spaces to continue the item", cur.indent))
	}
	return l, err
}

func (p *mdParser) numbered(l mdLine, want, off int) error {
	switch {
	case l.kind != mdLineOrdered || l.number == strconv.Itoa(want):
		return nil
	case want == 1:
		return p.errAt(off, "an ordered list numbered from "+l.number, "number it from 1")
	default:
		return p.errAt(off, fmt.Sprintf("item %s after item %d", l.number, want-1), "number the items 1, 2, 3 in order")
	}
}

// listItem reads one item: its marker line and every continuation line
// indented by exactly the marker's width.
func (p *mdParser) listItem(lines []string, starts []int, j int, l mdLine) ([]mdInline, int, error) {
	if err := p.itemText(l.content, l.at); err != nil {
		return nil, 0, err
	}
	var span mdSpan
	span.add(l.content, l.at)
	pad := strings.Repeat(" ", l.indent)
	next := j + 1
	for ; next < len(lines) && strings.HasPrefix(lines[next], pad); next++ {
		if err := p.lineChecks(lines[next], starts[next]); err != nil {
			return nil, 0, err
		}
		rest := lines[next][l.indent:]
		if rest[0] == ' ' {
			return nil, 0, p.errAt(starts[next], fmt.Sprintf("an item's continuation indented by other than %d spaces", l.indent), fmt.Sprintf("indent it by exactly %d", l.indent))
		}
		if err := p.itemText(rest, starts[next]+l.indent); err != nil {
			return nil, 0, err
		}
		span.add("\n", starts[next]-1)
		span.add(rest, starts[next]+l.indent)
	}
	inl, err := p.inlines(&span, false)
	return inl, next, err
}

func (p *mdParser) itemText(s string, off int) error {
	l, err := p.blockStart(s, off)
	switch {
	case err != nil:
		return err
	case l.kind == mdLineBullet || l.kind == mdLineOrdered:
		return p.errAt(off, "a nested list", "the subset has one level of list")
	case l.kind != mdLineText:
		return p.errAt(off, "a block inside a list item", "items hold inline text only")
	}
	return nil
}

// listEnd refuses a blank line that CommonMark would read as inside the
// list: one followed by another item of the same list, or by a continuation.
func (p *mdParser) listEnd(lines []string, starts []int, blank int, kind mdLineKind) error {
	k := blank
	for k < len(lines) && lines[k] == "" {
		k++
	}
	if k == len(lines) {
		return nil
	}
	inside := lines[k][0] == ' '
	if !inside {
		l, err := p.classify(lines[k], starts[k])
		if err != nil {
			return err
		}
		inside = l.kind == kind
	}
	if inside {
		return p.errAt(starts[blank], "a blank line inside a list", "remove it: the subset has no loose lists")
	}
	return nil
}

// mdSpan is inline source joined from lines, with each byte's offset in the
// whole text so an error names the line and column the author sees.
type mdSpan struct {
	offs []int
	text []byte
}

func (s *mdSpan) add(text string, at int) {
	for k := range len(text) {
		s.offs = append(s.offs, at+k)
	}
	s.text = append(s.text, text...)
}

// mdPlain is a parse's text content, a soft break as a space.
func mdPlain(nodes []mdInline) string {
	var b strings.Builder
	for _, n := range nodes {
		switch n.kind {
		case mdText, mdCode, mdAutolink:
			b.WriteString(n.text)
		case mdSoftBreak:
			b.WriteByte(' ')
		default:
			b.WriteString(mdPlain(n.children))
		}
	}
	return b.String()
}

func isASCIIPunct(c byte) bool {
	return c < 0x80 && strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", c) >= 0
}

func isLogicalAnchor(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// isCharRef reports whether s opens a CommonMark entity or numeric character
// reference (CommonMark 0.31.2 section 2.5).
func isCharRef(s string) bool {
	body, ok := strings.CutPrefix(s, "&")
	semi := strings.IndexByte(body, ';')
	if !ok || semi < 1 {
		return false
	}
	name := body[:semi]
	switch {
	case len(name) > 2 && (name[:2] == "#x" || name[:2] == "#X"):
		return len(name) <= 8 && strings.Trim(name[2:], "0123456789abcdefABCDEF") == ""
	case name[0] == '#':
		return len(name) >= 2 && len(name) <= 8 && strings.Trim(name[1:], "0123456789") == ""
	default:
		return len(name) <= 32 && isASCIILetter(name[0]) &&
			strings.Trim(name, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
	}
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// checkTarget holds a link target or autolink URL to an absolute https URL
// with a host, or, where fragment is true, a #<logical anchor>; it answers
// the refusal's what and fix, or two empty strings.
func checkTarget(t string, fragment bool) (what, fix string) {
	if anchor, ok := strings.CutPrefix(t, "#"); ok && fragment {
		if !isLogicalAnchor(anchor) {
			return "a fragment that is not a page anchor", "write #<anchor> with an anchor of the page, such as #conceptEnvelope"
		}
		return "", ""
	}
	return checkURL(t)
}

func checkURL(t string) (what, fix string) {
	if !strings.HasPrefix(t, "https://") {
		return "a link target that is not an https:// URL", "link to an https:// URL or a #anchor of the page"
	}
	if len(t) > 2048 {
		return "a link target over 2048 bytes", "shorten it"
	}
	if i := strings.IndexFunc(t, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune("<>()\"'\\", r) }); i >= 0 {
		if t[i] == ' ' {
			return "a space in a link target, or a link title", "the subset takes a bare URL: percent-encode a space as %20"
		}
		return fmt.Sprintf("a %q in a link target", t[i:i+1]), "percent-encode it"
	}
	for i := range len(t) {
		if t[i] == '&' && isCharRef(t[i:]) {
			return "an & that begins a character reference in a link target", "percent-encode it as %26"
		}
	}
	if u, err := url.Parse(t); err != nil || u.Host == "" {
		return "a link target that is not a URL with a host", "write https://host/path"
	}
	return "", ""
}

// isUnicodeSpace and isUnicodePunct are CommonMark 0.31.2's Unicode
// whitespace (Zs, tab, LF, FF, CR) and punctuation (P or S) for flanking.
func isUnicodeSpace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\f' || r == '\r' || unicode.Is(unicode.Zs, r)
}

func isUnicodePunct(r rune) bool { return unicode.In(r, unicode.P, unicode.S) }

// mdItem is an inline token of the first pass: a finished node, or a
// delimiter run or bracket that the link and emphasis passes resolve.
type mdItem struct {
	target       string // ']': the (target) after it
	node         mdInline
	at           int // the span index
	targetAt     int
	n            int
	mark         byte // 0 for a node, else '*', '_', '[' or ']'
	open, closes bool
	hasTarget    bool
}

type mdScan struct {
	p       *mdParser
	src     string
	offs    []int
	items   []mdItem
	buf     strings.Builder
	heading bool
}

func (p *mdParser) inlines(span *mdSpan, heading bool) ([]mdInline, error) {
	s := &mdScan{p: p, src: string(span.text), offs: span.offs, heading: heading}
	for i := 0; i < len(s.src); {
		next, err := s.step(i)
		if err != nil {
			return nil, err
		}
		i = next
	}
	s.flush()
	return s.links()
}

func (s *mdScan) err(i int, what, fix string) error { return s.p.errAt(s.offs[i], what, fix) }

func (s *mdScan) flush() {
	if s.buf.Len() > 0 {
		s.items = append(s.items, mdItem{node: mdInline{kind: mdText, text: s.buf.String()}})
		s.buf.Reset()
	}
}

func (s *mdScan) push(it *mdItem) {
	s.flush()
	s.items = append(s.items, *it)
}

func (s *mdScan) step(i int) (int, error) {
	switch s.src[i] {
	case '\\':
		return s.escape(i)
	case '`':
		return s.codeSpan(i)
	case '<':
		return s.angle(i)
	case '[':
		if s.heading {
			return 0, s.err(i, "a link or bracket inside a heading", `headings hold inline text only: escape it as \[`)
		}
		s.push(&mdItem{mark: '[', at: i})
		return i + 1, nil
	case ']':
		return s.closeBracket(i)
	case '*', '_':
		return s.delim(i)
	case '\n':
		s.push(&mdItem{node: mdInline{kind: mdSoftBreak}, at: i})
		return i + 1, nil
	}
	if err := s.refuseAt(i); err != nil {
		return 0, err
	}
	_, w := utf8.DecodeRuneInString(s.src[i:])
	s.buf.WriteString(s.src[i : i+w])
	return i + w, nil
}

// refuseAt refuses what plain text CommonMark or GitHub reads as markup
// starting at i: a character reference, an image, a strikethrough or a
// bare URL.
func (s *mdScan) refuseAt(i int) error {
	rest := s.src[i:]
	switch {
	case rest[0] == '&' && isCharRef(rest):
		return s.err(i, "an & that begins a character reference", `escape it as \&`)
	case strings.HasPrefix(rest, "!["):
		return s.err(i, "an image", `the subset has none: escape the ! as \!`)
	case strings.HasPrefix(rest, "~~"):
		return s.err(i, "~~, which GitHub reads as strikethrough", `escape it as \~`)
	}
	if at := s.bareURL(i); at >= 0 {
		return s.err(at, "a bare URL, which GitHub links but CommonMark does not", "write <https://…>, a link [text](https://…), or a code span")
	}
	return nil
}

// bareURL answers where a run that GFM's autolink-literal extension links
// (GFM 0.29 section 6.9) starts at or before i, or -1.
func (s *mdScan) bareURL(i int) int {
	if strings.IndexByte("hHwW@", s.src[i]) < 0 {
		return -1
	}
	lower := strings.ToLower(s.src[i:min(len(s.src), i+8)])
	switch {
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return i
	case strings.HasPrefix(lower, "www.") && i+4 < len(s.src) && isDomainByte(s.src[i+4]):
		if r, _ := utf8.DecodeLastRuneInString(s.src[:i]); i == 0 || isUnicodeSpace(r) || strings.ContainsRune("*_~(", r) {
			return i
		}
	case s.src[i] == '@':
		return s.email(i)
	}
	return -1
}

func (s *mdScan) email(at int) int {
	start := at
	for start > 0 && (isDomainByte(s.src[start-1]) || s.src[start-1] == '.' || s.src[start-1] == '+') {
		start--
	}
	labels := 0
	for j := at + 1; j < len(s.src) && isDomainByte(s.src[j]); {
		for j < len(s.src) && isDomainByte(s.src[j]) {
			j++
		}
		labels++
		if j+1 < len(s.src) && s.src[j] == '.' {
			j++
		}
	}
	if start == at || labels < 2 {
		return -1
	}
	return start
}

func isDomainByte(c byte) bool {
	return isASCIILetter(c) || c >= '0' && c <= '9' || c == '-' || c == '_'
}

func (s *mdScan) escape(i int) (int, error) {
	switch {
	case i+1 < len(s.src) && s.src[i+1] == '\n':
		return 0, s.err(i, "a backslash at a line's end, which CommonMark reads as a line break", "delete it")
	case i+1 < len(s.src) && isASCIIPunct(s.src[i+1]):
		s.buf.WriteByte(s.src[i+1])
		return i + 2, nil
	}
	s.buf.WriteByte('\\')
	return i + 1, nil
}

func (s *mdScan) codeSpan(i int) (int, error) {
	if i+1 < len(s.src) && s.src[i+1] == '`' {
		return 0, s.err(i, "a code span fenced by more than one backtick", "fence it with one backtick: a code span cannot hold one")
	}
	j := strings.IndexByte(s.src[i+1:], '`')
	if j < 0 {
		return 0, s.err(i, "a backtick with no closing backtick", "escape it as \\`")
	}
	j += i + 1
	content := s.src[i+1 : j]
	switch {
	case j+1 < len(s.src) && s.src[j+1] == '`':
		return 0, s.err(j, "a backtick run inside a code span", "a code span cannot hold a backtick")
	case strings.Contains(content, "\n"):
		return 0, s.err(i, "a code span across a line break", "keep it on one line")
	case content[0] == ' ' || content[len(content)-1] == ' ':
		return 0, s.err(i, "a code span that begins or ends with a space", "drop the space")
	}
	s.push(&mdItem{node: mdInline{kind: mdCode, text: content}, at: i})
	return j + 1, nil
}

func (s *mdScan) angle(i int) (int, error) {
	rest := s.src[i+1:]
	if strings.HasPrefix(rest, "https://") {
		k := strings.IndexAny(rest, "><\n")
		switch {
		case k < 0 || rest[k] != '>':
			return 0, s.err(i, "a < that opens no autolink", `close it as <https://…>, or escape it as \<`)
		case s.heading:
			return 0, s.err(i, "a link inside a heading", "headings hold inline text only")
		}
		if what, fix := checkTarget(rest[:k], false); what != "" {
			return 0, s.err(i+1, what, fix)
		}
		s.push(&mdItem{node: mdInline{kind: mdAutolink, text: rest[:k]}, at: i})
		return i + k + 2, nil
	}
	if rest != "" && (isASCIILetter(rest[0]) || strings.IndexByte("/!?", rest[0]) >= 0) {
		return 0, s.err(i, "a < that CommonMark reads as HTML", `escape it as \<`)
	}
	s.buf.WriteByte('<')
	return i + 1, nil
}

func (s *mdScan) closeBracket(i int) (int, error) {
	if !strings.HasPrefix(s.src[i+1:], "(") {
		s.push(&mdItem{mark: ']', at: i})
		return i + 1, nil
	}
	k := strings.IndexAny(s.src[i+2:], ")\n")
	if k < 0 || s.src[i+2+k] == '\n' {
		return 0, s.err(i, "a link with no closing )", "close the target with )")
	}
	s.push(&mdItem{mark: ']', at: i, hasTarget: true, target: s.src[i+2 : i+2+k], targetAt: i + 2})
	return i + 3 + k, nil
}

// delim reads a run of * or _ with CommonMark 0.31.2's flanking rules
// (section 6.2); an _ run inside a word is literal there, so it is text here.
func (s *mdScan) delim(i int) (int, error) {
	c := s.src[i]
	n := len(s.src[i:]) - len(strings.TrimLeft(s.src[i:], string(c)))
	prev, next := ' ', ' '
	if i > 0 {
		prev, _ = utf8.DecodeLastRuneInString(s.src[:i])
	}
	if i+n < len(s.src) {
		next, _ = utf8.DecodeRuneInString(s.src[i+n:])
	}
	left, right := flanking(prev, next)
	open, closes := left, right
	if c == '_' {
		open, closes = left && (!right || isUnicodePunct(prev)), right && (!left || isUnicodePunct(next))
		if !open && !closes && left && right {
			s.buf.WriteString(s.src[i : i+n])
			return i + n, nil
		}
	}
	if err := s.delimRun(i, c, n, open || closes); err != nil {
		return 0, err
	}
	s.push(&mdItem{mark: c, at: i, n: n, open: open, closes: closes})
	return i + n, nil
}

func flanking(prev, next rune) (left, right bool) {
	left = !isUnicodeSpace(next) && (!isUnicodePunct(next) || isUnicodeSpace(prev) || isUnicodePunct(prev))
	right = !isUnicodeSpace(prev) && (!isUnicodePunct(prev) || isUnicodeSpace(next) || isUnicodePunct(next))
	return left, right
}

func (s *mdScan) delimRun(i int, c byte, n int, delimits bool) error {
	switch {
	case c == '_' && !delimits:
		return s.err(i, "an underscore that is neither emphasis nor inside a word", `escape it as \_`)
	case c == '*' && !delimits:
		return s.err(i, "a * that is not part of **strong**", `escape it as \*`)
	case c == '_' && n != 1:
		return s.err(i, fmt.Sprintf("a run of %d underscores", n), `write **x** for strong, or escape them as \_`)
	case c == '*' && n == 1:
		return s.err(i, "a single *, which the subset does not use for emphasis", `write _x_ for emphasis, or escape it as \*`)
	case c == '*' && n != 2:
		return s.err(i, fmt.Sprintf("a run of %d *", n), `write **x** for strong, or escape them as \*`)
	}
	return nil
}

// links resolves each [text](target) and leaves the rest for emphasis, as
// CommonMark resolves links before the emphasis around them.
func (s *mdScan) links() ([]mdInline, error) {
	out := make([]mdItem, 0, len(s.items))
	for i := 0; i < len(s.items); i++ {
		it := s.items[i]
		switch {
		case it.mark == '[':
			link, end, err := s.link(i)
			if err != nil {
				return nil, err
			}
			out = append(out, mdItem{node: link, at: it.at})
			i = end
		case it.mark == ']' && it.hasTarget:
			return nil, s.err(it.at, "a ] with no [ before it", `escape it as \]`)
		case it.mark == ']':
			out = append(out, mdItem{node: mdInline{kind: mdText, text: "]"}, at: it.at})
		default:
			out = append(out, it)
		}
	}
	return s.emphasis(out)
}

func (s *mdScan) link(open int) (mdInline, int, error) {
	k := open + 1
	for ; k < len(s.items) && s.items[k].mark != ']'; k++ {
		switch {
		case s.items[k].mark == '[':
			return mdInline{}, 0, s.err(s.items[k].at, "a [ inside a link's text", `escape it as \[`)
		case s.items[k].mark == 0 && s.items[k].node.kind == mdAutolink:
			return mdInline{}, 0, s.err(s.items[k].at, "a link inside a link", "write the URL as text")
		}
	}
	at := s.items[open].at
	if k == len(s.items) || !s.items[k].hasTarget {
		return mdInline{}, 0, s.err(at, "a [ that opens no [text](https://…) link", `escape it as \[`)
	}
	children, err := s.emphasis(s.items[open+1 : k])
	if err != nil {
		return mdInline{}, 0, err
	}
	text := strings.Join(strings.Fields(mdPlain(children)), " ")
	switch strings.ToLower(text) {
	case "":
		return mdInline{}, 0, s.err(at, "a link with no text", "give it text")
	case "here", "click here", "link", "more":
		return mdInline{}, 0, s.err(at, fmt.Sprintf("a link whose text is %q", text), "name what it links to")
	}
	closer := s.items[k]
	if what, fix := checkTarget(closer.target, true); what != "" {
		return mdInline{}, 0, s.err(closer.targetAt, what, fix)
	}
	return mdInline{kind: mdLink, target: closer.target, children: children}, k, nil
}

// emphasis pairs delimiter runs with a stack. The subset accepts only what
// pairs well nested, each kind once on the stack, so CommonMark's
// process-emphasis pairs it the same way; anything else is refused.
func (s *mdScan) emphasis(items []mdItem) ([]mdInline, error) {
	type frame struct {
		nodes []mdInline
		open  mdItem
	}
	stack := []frame{{}}
	for _, it := range items {
		top := len(stack) - 1
		if it.mark == 0 {
			stack[top].nodes = append(stack[top].nodes, it.node)
			continue
		}
		o := slices.IndexFunc(stack[1:], func(f frame) bool { return f.open.mark == it.mark })
		switch {
		case it.closes && o >= 0 && o == top-1:
			kind := mdEmph
			if it.mark == '*' {
				kind = mdStrong
			}
			node := mdInline{kind: kind, children: mdMerge(stack[top].nodes)}
			stack = stack[:top]
			stack[top-1].nodes = append(stack[top-1].nodes, node)
		case it.closes && o >= 0:
			return nil, s.err(it.at, "an emphasis marker that closes across another", "close the inner one first")
		case it.open && o >= 0:
			return nil, s.err(it.at, "emphasis inside emphasis of the same kind", "drop the inner markers")
		case it.open:
			stack = append(stack, frame{open: it})
		default:
			return nil, s.unmatched(&it)
		}
	}
	if len(stack) > 1 {
		return nil, s.unmatched(&stack[1].open)
	}
	return mdMerge(stack[0].nodes), nil
}

func (s *mdScan) unmatched(it *mdItem) error {
	if it.mark == '_' {
		return s.err(it.at, "an underscore that CommonMark reads as emphasis", `write \_ or put the name in a code span`)
	}
	return s.err(it.at, "a ** with no partner", `close it or escape it as \*\*`)
}

// mdMerge joins adjacent text nodes, so a parse has one shape per meaning.
func mdMerge(nodes []mdInline) []mdInline {
	out := nodes[:0:0]
	var b strings.Builder
	for i, n := range nodes {
		if n.kind == mdText {
			b.WriteString(n.text)
			if i+1 < len(nodes) && nodes[i+1].kind == mdText {
				continue
			}
			n.text = b.String()
			b.Reset()
		}
		out = append(out, n)
	}
	return out
}
