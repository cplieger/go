package wiregen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func mdT(s string) mdInline      { return mdInline{kind: mdText, text: s} }
func mdBr() mdInline             { return mdInline{kind: mdSoftBreak} }
func mdC(s string) mdInline      { return mdInline{kind: mdCode, text: s} }
func mdE(c ...mdInline) mdInline { return mdInline{kind: mdEmph, children: c} }
func mdS(c ...mdInline) mdInline { return mdInline{kind: mdStrong, children: c} }
func mdA(u string) mdInline      { return mdInline{kind: mdAutolink, text: u} }
func mdP(c ...mdInline) mdBlock  { return mdBlock{kind: mdParagraph, inline: c} }
func mdH(level int, c ...mdInline) mdBlock {
	return mdBlock{kind: mdHeading, level: level, inline: c}
}

func mdL(target string, c ...mdInline) mdInline {
	return mdInline{kind: mdLink, target: target, children: c}
}
func mdI(c ...mdInline) []mdInline     { return c }
func mdUL(items ...[]mdInline) mdBlock { return mdBlock{kind: mdBulletList, items: items} }
func mdOL(items ...[]mdInline) mdBlock { return mdBlock{kind: mdOrderedList, items: items} }
func mdFence(info string, l ...string) mdBlock {
	return mdBlock{kind: mdCodeBlock, info: info, code: l}
}

const mdField = "row jobs.list Description"

func mdTen() (string, []mdBlock) {
	var b strings.Builder
	items := make([][]mdInline, 0, 10)
	for n := 1; n <= 10; n++ {
		fmt.Fprintf(&b, "%d. item %d\n", n, n)
		items = append(items, mdI(mdT(fmt.Sprintf("item %d", n))))
	}
	b.WriteString("    more")
	items[9] = mdI(mdT("item 10"), mdBr(), mdT("more"))
	return b.String(), []mdBlock{mdOL(items...)}
}

type mdCase struct {
	name string
	in   string
	want []mdBlock
	kind mdKind
}

func mdAccepted() []mdCase {
	ten, tenWant := mdTen()
	return []mdCase{
		{name: "paragraph", kind: mdRowDescription, in: "Lists the jobs.", want: []mdBlock{mdP(mdT("Lists the jobs."))}},
		{name: "soft break", kind: mdRowDescription, in: "Lists the jobs\nin start order.", want: []mdBlock{mdP(mdT("Lists the jobs"), mdBr(), mdT("in start order."))}},
		{name: "paragraphs", kind: mdRowDescription, in: "One.\n\n\nTwo.\n", want: []mdBlock{mdP(mdT("One.")), mdP(mdT("Two."))}},
		{name: "crlf", kind: mdRowDescription, in: "One\r\nline.\r\n\r\nTwo.\r\n", want: []mdBlock{mdP(mdT("One"), mdBr(), mdT("line.")), mdP(mdT("Two."))}},
		{name: "headings", kind: mdAreaDescription, in: "# Examples\n\nText.\n\n## Paging\n\nMore.", want: []mdBlock{mdH(1, mdT("Examples")), mdP(mdT("Text.")), mdH(2, mdT("Paging")), mdP(mdT("More."))}},
		{name: "heading after paragraph", kind: mdConceptBody, in: "Text.\n# Next\n## Then", want: []mdBlock{mdP(mdT("Text.")), mdH(1, mdT("Next")), mdH(2, mdT("Then"))}},
		{name: "repeated heading under another parent", kind: mdInfoDescription, in: "# One\n\n## Examples\n\n# Two\n\n## Examples", want: []mdBlock{mdH(1, mdT("One")), mdH(2, mdT("Examples")), mdH(1, mdT("Two")), mdH(2, mdT("Examples"))}},
		{name: "heading inline", kind: mdConceptBody, in: "# The `limit` and _why_ of C# #5?", want: []mdBlock{mdH(1, mdT("The "), mdC("limit"), mdT(" and "), mdE(mdT("why")), mdT(" of C# #5?"))}},
		{name: "bullets", kind: mdRowDescription, in: "Before.\n\n- one\n- two\n  continued\n\nAfter.", want: []mdBlock{mdP(mdT("Before.")), mdUL(mdI(mdT("one")), mdI(mdT("two"), mdBr(), mdT("continued"))), mdP(mdT("After."))}},
		{name: "ordered", kind: mdRowDescription, in: "1. one\n2. _two_\n3. three", want: []mdBlock{mdOL(mdI(mdT("one")), mdI(mdE(mdT("two"))), mdI(mdT("three")))}},
		{name: "ordered to ten", kind: mdRowDescription, in: ten, want: tenWant},
		{name: "bullets then ordered", kind: mdRowDescription, in: "- a\n\n1. b", want: []mdBlock{mdUL(mdI(mdT("a"))), mdOL(mdI(mdT("b")))}},
		{name: "fence", kind: mdRowDescription, in: "```go\nx := 1\n\tif x {\n\n}\n```", want: []mdBlock{mdFence("go", "x := 1", "\tif x {", "", "}")}},
		{name: "fence verbatim then text", kind: mdRowDescription, in: "Text.\n```\n<b>&amp;</b> `x` _y_ https://x.example\n    ```\n```\nAfter.", want: []mdBlock{mdP(mdT("Text.")), mdFence("", "<b>&amp;</b> `x` _y_ https://x.example", "    ```"), mdP(mdT("After."))}},
		{name: "empty fence", kind: mdRowDescription, in: "```\n```", want: []mdBlock{mdFence("")}},
		{name: "code span", kind: mdRowDescription, in: "Send `If-Match` with `*` or `a  b`.", want: []mdBlock{mdP(mdT("Send "), mdC("If-Match"), mdT(" with "), mdC("*"), mdT(" or "), mdC("a  b"), mdT("."))}},
		{name: "emphasis and strong", kind: mdRowDescription, in: "_Only_ the **owner** may.", want: []mdBlock{mdP(mdE(mdT("Only")), mdT(" the "), mdS(mdT("owner")), mdT(" may."))}},
		{name: "nested", kind: mdRowDescription, in: "**a _b_ c** and _d **e** f_", want: []mdBlock{mdP(mdS(mdT("a "), mdE(mdT("b")), mdT(" c")), mdT(" and "), mdE(mdT("d "), mdS(mdT("e")), mdT(" f")))}},
		{name: "strong inside words", kind: mdRowDescription, in: "**a**b**c**", want: []mdBlock{mdP(mdS(mdT("a")), mdT("b"), mdS(mdT("c")))}},
		{name: "emphasis around punctuation", kind: mdRowDescription, in: "_(x)_ and **(y)**", want: []mdBlock{mdP(mdE(mdT("(x)")), mdT(" and "), mdS(mdT("(y)")))}},
		{name: "intraword underscore", kind: mdRowDescription, in: "The job_runs area and snake__case.", want: []mdBlock{mdP(mdT("The job_runs area and snake__case."))}},
		{name: "fragment link", kind: mdRowDescription, in: "Answers [the envelope](#conceptEnvelope).", want: []mdBlock{mdP(mdT("Answers "), mdL("#conceptEnvelope", mdT("the envelope")), mdT("."))}},
		{name: "https links", kind: mdRowDescription, in: "See [the RFC](https://www.rfc-editor.org/rfc/rfc9727?x=1&y=2#section-3) and [**bold** text](https://x.example/caf%C3%A9/\u00e9).", want: []mdBlock{mdP(mdT("See "), mdL("https://www.rfc-editor.org/rfc/rfc9727?x=1&y=2#section-3", mdT("the RFC")), mdT(" and "), mdL("https://x.example/caf%C3%A9/\u00e9", mdS(mdT("bold")), mdT(" text")), mdT("."))}},
		{name: "link across lines", kind: mdRowDescription, in: "[two\nlines](https://x.example)", want: []mdBlock{mdP(mdL("https://x.example", mdT("two"), mdBr(), mdT("lines")))}},
		{name: "autolink", kind: mdRowDescription, in: "See <https://example.com/a_b?c=d&e>.", want: []mdBlock{mdP(mdT("See "), mdA("https://example.com/a_b?c=d&e"), mdT("."))}},
		{name: "escapes", kind: mdRowDescription, in: `\*not\* \_x\_ \[y\] \<b\> \&amp; \# \~~ \!\[ a\\b C:\path`, want: []mdBlock{mdP(mdT(`*not* _x_ [y] <b> &amp; # ~~ ![ a\b C:\path`))}},
		{name: "literal punctuation", kind: mdRowDescription, in: "AT&T, x < y, a > b, a ] b (c), 3 ~ 4, !important, <3 and 1.5", want: []mdBlock{mdP(mdT("AT&T, x < y, a > b, a ] b (c), 3 ~ 4, !important, <3 and 1.5"))}},
		{name: "number at start", kind: mdRowDescription, in: "1.5 million rows\n2024 was a year.", want: []mdBlock{mdP(mdT("1.5 million rows"), mdBr(), mdT("2024 was a year."))}},
		{name: "no bare URL", kind: mdRowDescription, in: "Ask @fleet or a@b, the www site, www. and https\\://x.example.", want: []mdBlock{mdP(mdT("Ask @fleet or a@b, the www site, www. and https://x.example."))}},
		{name: "emphasis sentence", kind: mdRowDescription, in: "**Note.**\n\n_Why?_", want: []mdBlock{mdP(mdS(mdT("Note."))), mdP(mdE(mdT("Why?")))}},
		{name: "unicode", kind: mdRowDescription, in: "Caf\u00e9, na\u00efve, \u65e5\u672c\u8a9e and \ufffd.", want: []mdBlock{mdP(mdT("Caf\u00e9, na\u00efve, \u65e5\u672c\u8a9e and \ufffd."))}},
		{name: "empty", kind: mdRowDescription, in: "", want: nil},
	}
}

func TestMarkdownSubset(t *testing.T) {
	t.Parallel()
	for _, tc := range mdAccepted() {
		t.Run("accepts/"+tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseMarkdown(mdField, tc.kind, tc.in)
			if err != nil {
				t.Fatalf("parseMarkdown(%q): %v", tc.in, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseMarkdown(%q)\n got %#v\nwant %#v", tc.in, got, tc.want)
			}
		})
	}
	for _, tc := range mdRefused() {
		t.Run("refuses/"+tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseMarkdown(mdField, tc.kind, tc.in)
			want := "wiregen: " + mdField + ", " + tc.want
			if err == nil || err.Error() != want {
				t.Fatalf("parseMarkdown(%q)\n got %v\nwant %s", tc.in, err, want)
			}
		})
	}
}

type mdRefusal struct {
	name string
	kind mdKind
	in   string
	want string
}

func mdRefused() []mdRefusal {
	const (
		row  = mdRowDescription
		area = mdAreaDescription
	)
	long := "[x](https://x.example/" + strings.Repeat("a", 2048) + ")"
	return []mdRefusal{
		{"tab outside a fence", row, "a\tb", "line 1 column 2: a tab outside a code block; use spaces"},
		{"unclosed fence", row, "Text.\n\n```go\nx", "line 3 column 1: a code block with no closing ```; close it with a line of ```"},
		{"fence of four", row, "````\nx\n````", "line 1 column 1: a fence of more than three backticks; open and close the block with exactly ```"},
		{"fence info", row, "```Go\nx\n```", "line 1 column 1: a fence info string other than 1 to 16 of a-z, 0-9 and -; write ```go, or ``` alone"},
		{"tilde fence", row, "~~~\nx\n~~~", "line 1 column 1: a ~~~ fence; fence the block with ```"},
		{"fence line like a fence", row, "```\n  ````\n```", "line 2 column 1: a code block line that starts with ```; indent it by four spaces or change it"},
		{"heading in a row", row, "# Title", "line 1 column 1: a heading, which a row description cannot hold; drop the #, or move the text to the area's description"},
		{"level 3 heading", area, "### Deep", "line 1 column 1: a level 3 heading; the subset has # and ## only"},
		{"empty heading", area, "#", "line 1 column 1: an empty heading; give it text or delete the line"},
		{"two spaces after #", area, "#  Title", "line 1 column 1: more than one space after the #; leave one"},
		{"closed heading", area, "# Title #", "line 1 column 1: a heading closed with #; drop the closing #s"},
		{"hash not a heading", row, "#tag", "line 1 column 1: a # at a line's start that is not a heading; escape it as \\#"},
		{"link in a heading", area, "# See [x](https://x.example)", "line 1 column 7: a link or bracket inside a heading; headings hold inline text only: escape it as \\["},
		{"autolink in a heading", area, "# See <https://x.example>", "line 1 column 7: a link inside a heading; headings hold inline text only"},
		{"setext", row, "Title\n===", "line 2 column 1: a line of only = or -, which CommonMark reads as a heading underline or a rule; delete it, or escape its first character with \\"},
		{"setext dash", row, "Title\n-", "line 2 column 1: a line of only = or -, which CommonMark reads as a heading underline or a rule; delete it, or escape its first character with \\"},
		{"thematic break", row, "a\n\n* * *", "line 3 column 1: a thematic break; delete it"},
		{"thematic underscores", row, "___", "line 1 column 1: a thematic break; delete it"},
		{"block quote", row, "> quoted", "line 1 column 1: a block quote; escape the > as \\>"},
		{"indented code", row, "Text.\n\n    code", "line 3 column 1: an indented line, which CommonMark reads as code from four spaces; remove the indentation, or use a fenced code block"},
		{"table row", row, "| a | b |", "line 1 column 1: a table row; write the rows as a list"},
		{"list after text", row, "Text.\n- item", "line 2 column 1: a list with no blank line before it; leave a blank line above the list"},
		{"list after heading", area, "# H\n- item", "line 2 column 1: a list with no blank line before it; leave a blank line above the list"},
		{"text after list", row, "- item\nText.", "line 2 column 1: a list with no blank line after it; leave a blank line below the list, or indent the line by 2 spaces to continue the item"},
		{"other list after list", row, "- a\n1. b", "line 2 column 1: a list with no blank line after it; leave a blank line below the list, or indent the line by 2 spaces to continue the item"},
		{"nested list", row, "- a\n  - b", "line 2 column 3: a nested list; the subset has one level of list"},
		{"nested list on the marker line", row, "- 1. a", "line 1 column 3: a nested list; the subset has one level of list"},
		{"block in an item", row, "- ```", "line 1 column 3: a block inside a list item; items hold inline text only"},
		{"quote in an item", row, "- > q", "line 1 column 3: a block quote; escape the > as \\>"},
		{"over-indented continuation", row, "- a\n   b", "line 2 column 1: an item's continuation indented by other than 2 spaces; indent it by exactly 2"},
		{"under-indented continuation", row, "1. a\n  b", "line 2 column 1: an item's continuation indented by other than 3 spaces; indent it by exactly 3"},
		{"two spaces after the marker", row, "-  a", "line 1 column 1: more than one space after the list marker; leave one"},
		{"numbered from 2", row, "2. b", "line 1 column 1: an ordered list numbered from 2; number it from 1"},
		{"numbered from 01", row, "01. a", "line 1 column 1: an ordered list numbered from 01; number it from 1"},
		{"numbering gap", row, "1. a\n3. c", "line 2 column 1: item 3 after item 1; number the items 1, 2, 3 in order"},
		{"blank line in a list", row, "- a\n\n- b", "line 2 column 1: a blank line inside a list; remove it: the subset has no loose lists"},
		{"blank line then continuation", row, "1. a\n\n   b", "line 2 column 1: a blank line inside a list; remove it: the subset has no loose lists"},
		{"empty item", row, "1.", "line 1 column 1: an empty list item; give the item text or delete the line"},
		{"star bullet", row, "* a", "line 1 column 1: a * or + bullet; write the item as - text"},
		{"plus bullet", row, "+ a", "line 1 column 1: a * or + bullet; write the item as - text"},
		{"paren marker", row, "1) a", "line 1 column 1: a 1) list marker; write it as 1."},
		{"raw HTML", row, "a <b>bold</b>", "line 1 column 3: a < that CommonMark reads as HTML; escape it as \\<"},
		{"http autolink", row, "<http://x.example>", "line 1 column 1: a < that CommonMark reads as HTML; escape it as \\<"},
		{"email autolink", row, "<admin@x.example>", "line 1 column 1: a < that CommonMark reads as HTML; escape it as \\<"},
		{"unclosed autolink", row, "<https://x.example", "line 1 column 1: a < that opens no autolink; close it as <https://…>, or escape it as \\<"},
		{"named reference", row, "&amp; and", "line 1 column 1: an & that begins a character reference; escape it as \\&"},
		{"numeric reference", row, "a &#38; b &#x26;", "line 1 column 3: an & that begins a character reference; escape it as \\&"},
		{"image", row, "![x](https://x.example/a.png)", "line 1 column 1: an image; the subset has none: escape the ! as \\!"},
		{"reference link", row, "[x][y]", "line 1 column 1: a [ that opens no [text](https://…) link; escape it as \\["},
		{"shortcut link", row, "see [x] here", "line 1 column 5: a [ that opens no [text](https://…) link; escape it as \\["},
		{"link definition", row, "[x]: /jobs", "line 1 column 1: a [ that opens no [text](https://…) link; escape it as \\["},
		{"bracket in link text", row, "[a [b](https://x.example)](https://y.example)", "line 1 column 4: a [ inside a link's text; escape it as \\["},
		{"autolink in link text", row, "[<https://a.example>](https://b.example)", "line 1 column 2: a link inside a link; write the URL as text"},
		{"close bracket with a target", row, "x](https://x.example)", "line 1 column 2: a ] with no [ before it; escape it as \\]"},
		{"unclosed target", row, "[x](https://x.example", "line 1 column 3: a link with no closing ); close the target with )"},
		{"single star", row, "*x*", "line 1 column 1: a single *, which the subset does not use for emphasis; write _x_ for emphasis, or escape it as \\*"},
		{"lone star", row, "2 * 3", "line 1 column 3: a * that is not part of **strong**; escape it as \\*"},
		{"three stars", row, "***x***", "line 1 column 1: a run of 3 *; write **x** for strong, or escape them as \\*"},
		{"double underscore", row, "__x__", "line 1 column 1: a run of 2 underscores; write **x** for strong, or escape them as \\_"},
		{"stray underscore", row, "a _ b", "line 1 column 3: an underscore that is neither emphasis nor inside a word; escape it as \\_"},
		{"unmatched underscore", row, "One\ntwo\nThe _id field", "line 3 column 5: an underscore that CommonMark reads as emphasis; write \\_ or put the name in a code span"},
		{"unmatched closer", row, "the id_ field", "line 1 column 7: an underscore that CommonMark reads as emphasis; write \\_ or put the name in a code span"},
		{"unmatched strong", row, "**bold", "line 1 column 1: a ** with no partner; close it or escape it as \\*\\*"},
		{"crossing", row, "_a **b_ c**", "line 1 column 7: an emphasis marker that closes across another; close the inner one first"},
		{"same kind nested", row, "**a **b** c**", "line 1 column 5: emphasis inside emphasis of the same kind; drop the inner markers"},
		{"strikethrough", row, "~~struck~~", "line 1 column 1: ~~, which GitHub reads as strikethrough; escape it as \\~"},
		{"relative link", row, "[x](/jobs)", "line 1 column 5: a link target that is not an https:// URL; link to an https:// URL or a #anchor of the page"},
		{"http link", row, "[x](http://x.example)", "line 1 column 5: a link target that is not an https:// URL; link to an https:// URL or a #anchor of the page"},
		{"mailto link", row, "[x](mailto:a@x.example)", "line 1 column 5: a link target that is not an https:// URL; link to an https:// URL or a #anchor of the page"},
		{"fragment not an anchor", row, "[x](#not-an-anchor)", "line 1 column 5: a fragment that is not a page anchor; write #<anchor> with an anchor of the page, such as #conceptEnvelope"},
		{"link title", row, "[x](https://x.example \"t\")", "line 1 column 5: a space in a link target, or a link title; the subset takes a bare URL: percent-encode a space as %20"},
		{"paren in target", row, "[x](https://x.example/a(b))", "line 1 column 5: a \"(\" in a link target; percent-encode it"},
		{"long target", row, long, "line 1 column 5: a link target over 2048 bytes; shorten it"},
		{"reference in target", row, "[x](https://x.example/?a&amp;b)", "line 1 column 5: an & that begins a character reference in a link target; percent-encode it as %26"},
		{"target without host", row, "[x](https:///path)", "line 1 column 5: a link target that is not a URL with a host; write https://host/path"},
		{"autolink with a space", row, "<https://x.example/a b>", "line 1 column 2: a space in a link target, or a link title; the subset takes a bare URL: percent-encode a space as %20"},
		{"trailing space", row, "a  \nb", "line 1 column 2: white space at the end of a line; delete it"},
		{"trailing space in a fence", row, "```\nx \n```", "line 2 column 2: white space at the end of a line; delete it"},
		{"trailing tab in a fence", row, "```\nx\t\n```", "line 2 column 2: white space at the end of a line; delete it"},
		{"bare https URL", row, "See https://x.example.", "line 1 column 5: a bare URL, which GitHub links but CommonMark does not; write <https://…>, a link [text](https://…), or a code span"},
		{"bare www", row, "www.example.com", "line 1 column 1: a bare URL, which GitHub links but CommonMark does not; write <https://…>, a link [text](https://…), or a code span"},
		{"bare e-mail", row, "Mail admin@example.com.", "line 1 column 6: a bare URL, which GitHub links but CommonMark does not; write <https://…>, a link [text](https://…), or a code span"},
		{"bare URL in link text", row, "[https://x.example](https://x.example)", "line 1 column 2: a bare URL, which GitHub links but CommonMark does not; write <https://…>, a link [text](https://…), or a code span"},
		{"skipped heading level", area, "Intro.\n\n## Detail", "line 3 column 1: a ## with no # above it; start the text's headings with #"},
		{"sibling headings", area, "# Examples\n\nA.\n\n# Examples", "line 5 column 1: a heading that repeats the one on line 1 under the same parent; rename one"},
		{"sibling subheadings", area, "# A\n\n## Examples\n\n## Examples", "line 5 column 1: a heading that repeats the one on line 3 under the same parent; rename one"},
		{"heading punctuation", area, "# Title:", "line 1 column 1: a heading ending in \":\"; drop the punctuation"},
		{"heading full-width punctuation", area, "# Title\uff01", "line 1 column 1: a heading ending in \"\uff01\"; drop the punctuation"},
		{"emphasis alone", row, "**Note**", "line 1 column 1: a paragraph that is one emphasis alone, which reads as a heading; make it a heading or a sentence"},
		{"code span space", row, "` x`", "line 1 column 1: a code span that begins or ends with a space; drop the space"},
		{"code span spaces", row, "a ` x `", "line 1 column 3: a code span that begins or ends with a space; drop the space"},
		{"code span across lines", row, "`a\nb`", "line 1 column 1: a code span across a line break; keep it on one line"},
		{"double backtick", row, "``a``", "line 1 column 1: a code span fenced by more than one backtick; fence it with one backtick: a code span cannot hold one"},
		{"backtick in a code span", row, "`a`` b", "line 1 column 3: a backtick run inside a code span; a code span cannot hold a backtick"},
		{"unclosed backtick", row, "a ` b", "line 1 column 3: a backtick with no closing backtick; escape it as \\`"},
		{"empty link", row, "[](https://x.example)", "line 1 column 1: a link with no text; give it text"},
		{"blank link", row, "[ ](https://x.example)", "line 1 column 1: a link with no text; give it text"},
		{"link here", row, "See [here](https://x.example).", "line 1 column 5: a link whose text is \"here\"; name what it links to"},
		{"link click here", row, "[Click Here](https://x.example)", "line 1 column 1: a link whose text is \"Click Here\"; name what it links to"},
		{"hard break", row, "a\\\nb", "line 1 column 2: a backslash at a line's end, which CommonMark reads as a line break; delete it"},
		{"U+061C", row, "a\u061cb", "line 1 column 2: U+061C, a control, bidi or line-separator character; delete it"},
		{"U+200E", row, "a\n\u200eb", "line 2 column 1: U+200E, a control, bidi or line-separator character; delete it"},
		{"U+200F", row, "ab\u200f", "line 1 column 3: U+200F, a control, bidi or line-separator character; delete it"},
		{"U+2028", row, "a\u2028b", "line 1 column 2: U+2028, a control, bidi or line-separator character; delete it"},
		{"C1 control", row, "a\u0085b", "line 1 column 2: U+0085, a control, bidi or line-separator character; delete it"},
		{"U+FEFF", row, "\ufeffa", "line 1 column 1: U+FEFF, a byte order mark; delete it"},
		{"lone CR", row, "a\rb", "line 1 column 2: a carriage return outside a CRLF line ending; delete it"},
		{"invalid UTF-8", row, "a\xffb", "line 1 column 2: a byte that is not UTF-8; save the text as UTF-8"},
	}
}

func TestMarkdownLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		kind  mdKind
		limit int
	}{
		{mdField, mdRowDescription, 16 << 10},
		{"area jobs Description", mdAreaDescription, 16 << 10},
		{"OpenAPIInfo Description", mdInfoDescription, 64 << 10},
		{"concept envelope", mdConceptBody, 64 << 10},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			if _, err := parseMarkdown(tc.field, tc.kind, strings.Repeat("a", tc.limit)); err != nil {
				t.Fatalf("at the limit: %v", err)
			}
			if _, err := parseMarkdown(tc.field, tc.kind, strings.Repeat("a\r\n", tc.limit/2)); err != nil {
				t.Fatalf("at the limit after the CRLF rewrite: %v", err)
			}
			_, err := parseMarkdown(tc.field, tc.kind, strings.Repeat("a", tc.limit+1))
			want := fmt.Sprintf("wiregen: %s: the text is %d bytes, over its limit of %d; shorten it", tc.field, tc.limit+1, tc.limit)
			if err == nil || err.Error() != want {
				t.Fatalf("one byte past the limit\n got %v\nwant %s", err, want)
			}
		})
	}
}

// commonmarkCorpus is testdata/reference/commonmark.json: each accepted
// case's HTML as commonmark.js renders it, written by the command it records.
type commonmarkCorpus struct {
	Source  string `json:"source"`
	Command string `json:"command"`
	Cases   []struct {
		Markdown string `json:"markdown"`
		HTML     string `json:"html"`
	} `json:"cases"`
}

func TestMarkdownCommonMark(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "reference", "commonmark.json"))
	if err != nil {
		t.Fatal(err)
	}
	var corpus commonmarkCorpus
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	html := make(map[string]string, len(corpus.Cases))
	for _, c := range corpus.Cases {
		html[c.Markdown] = c.HTML
	}
	for _, tc := range mdAccepted() {
		want, ok := html[tc.in]
		if !ok {
			t.Errorf("case %q is not in the corpus; regenerate it with %s", tc.name, corpus.Command)
			continue
		}
		blocks, err := parseMarkdown(mdField, tc.kind, tc.in)
		if err != nil {
			t.Errorf("case %q: %v", tc.name, err)
			continue
		}
		if got := commonmarkHTML(blocks); got != want {
			t.Errorf("case %q: the subset's meaning differs from CommonMark's\n got %q\nwant %q", tc.name, got, want)
		}
	}
}

// commonmarkHTML prints a parse the way commonmark.js's HtmlRenderer does,
// so the corpus compares meaning, not this package's own encoders.
func commonmarkHTML(blocks []mdBlock) string {
	var b strings.Builder
	for _, bl := range blocks {
		switch bl.kind {
		case mdParagraph:
			b.WriteString("<p>" + commonmarkInline(bl.inline) + "</p>\n")
		case mdHeading:
			fmt.Fprintf(&b, "<h%d>%s</h%d>\n", bl.level, commonmarkInline(bl.inline), bl.level)
		case mdBulletList, mdOrderedList:
			tag := "ul"
			if bl.kind == mdOrderedList {
				tag = "ol"
			}
			b.WriteString("<" + tag + ">\n")
			for _, it := range bl.items {
				b.WriteString("<li>" + commonmarkInline(it) + "</li>\n")
			}
			b.WriteString("</" + tag + ">\n")
		case mdCodeBlock:
			b.WriteString("<pre><code")
			if bl.info != "" {
				b.WriteString(` class="language-` + bl.info + `"`)
			}
			b.WriteString(">")
			for _, l := range bl.code {
				b.WriteString(commonmarkEscape(l) + "\n")
			}
			b.WriteString("</code></pre>\n")
		}
	}
	return b.String()
}

func commonmarkInline(nodes []mdInline) string {
	var b strings.Builder
	for _, n := range nodes {
		switch n.kind {
		case mdText:
			b.WriteString(commonmarkEscape(n.text))
		case mdSoftBreak:
			b.WriteString("\n")
		case mdCode:
			b.WriteString("<code>" + commonmarkEscape(n.text) + "</code>")
		case mdEmph:
			b.WriteString("<em>" + commonmarkInline(n.children) + "</em>")
		case mdStrong:
			b.WriteString("<strong>" + commonmarkInline(n.children) + "</strong>")
		case mdLink:
			b.WriteString(`<a href="` + commonmarkEscape(commonmarkURI(n.target)) + `">` + commonmarkInline(n.children) + "</a>")
		case mdAutolink:
			b.WriteString(`<a href="` + commonmarkEscape(commonmarkURI(n.text)) + `">` + commonmarkEscape(n.text) + "</a>")
		}
	}
	return b.String()
}

var commonmarkEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func commonmarkEscape(s string) string { return commonmarkEscaper.Replace(s) }

// commonmarkURI is mdurl's encode, which commonmark.js applies to every
// destination: it keeps its unreserved set and valid %XX escapes and
// percent-encodes every other byte.
func commonmarkURI(s string) string {
	const keep = ";/?:@&=+$,-_.!~*'()#"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.IndexByte(keep, c) >= 0:
			b.WriteByte(c)
		case c == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]):
			b.WriteString(s[i : i+3])
			i += 2
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}
