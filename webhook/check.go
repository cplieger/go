package webhook

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/ssrf/v2"
)

// CodeNotAllowed is the field code [Template.Check] gives for an address the
// webhook may not reach: a public one without https, or one at home.
const CodeNotAllowed errcode.Code = "not_allowed"

const (
	maxTyped = 16 << 10
	maxBody  = 64 << 10
)

var numberPattern = regexp.MustCompile(`^(0|-?[1-9]\d{0,19})$`)

// Check judges what a person typed. It answers nil, or an [errcode.FieldErrors]
// whose paths are "values.<id>". It looks up no name, so an address that leads
// home behind a public name is found by [Sender.Check] and [Sender.Send].
func (t *Template) Check(v Values, r Reach) error {
	_, err := t.check(v, r)
	return err
}

// check is Check, and answers the address.
func (t *Template) check(v Values, r Reach) (*url.URL, error) {
	_, u, bad := t.ready(&filler{t: t, v: v, m: sample()})
	if len(bad) > 0 {
		return nil, bad
	}
	if !r.atHome(u) && (u.Scheme == plain || !ssrf.IsPublicHost(u.Hostname())) {
		return nil, t.addressRefused(CodeNotAllowed)
	}
	return u, nil
}

// ready judges every value and answers the request they make. Check, Preview
// and Send all begin here, so none of them takes what another refuses.
func (t *Template) ready(f *filler) (*plan, *url.URL, errcode.FieldErrors) {
	if t.req == nil {
		return nil, nil, errcode.FieldErrors{{Path: valuesPath, Code: errcode.FieldRequired}}
	}
	var bad errcode.FieldErrors
	for id := range f.v {
		if _, ok := t.field(id); !ok {
			return nil, nil, errcode.FieldErrors{{Path: valuesPath, Code: errcode.FieldUnknown}}
		}
	}
	for _, x := range t.fields {
		s := f.typed(x)
		if _, ok := f.v[x.ID]; ok && len(s) > maxTyped {
			bad = append(bad, errcode.Field{
				Path: valuePath(x.ID), Code: errcode.FieldRange,
				Range: &errcode.Range{Max: new(int64(maxTyped)), Of: errcode.RangeBytes},
			})
		} else if code := checkField(x, s); code != "" {
			bad = append(bad, errcode.Field{Path: valuePath(x.ID), Code: code})
		}
	}
	if len(bad) > 0 {
		return nil, nil, bad
	}
	p, bad := t.plan(f)
	if len(bad) > 0 {
		return nil, nil, bad
	}
	u, ok := t.req.target(f)
	if !ok {
		return nil, nil, t.addressRefused(errcode.FieldMalformed)
	}
	if !p.fits(f) {
		return nil, nil, errcode.FieldErrors{{Path: valuePath(partHeaders), Code: errcode.FieldMalformed}}
	}
	if b, ok := p.body(f); !ok || f.tooBig || len(b) > maxBody {
		return nil, nil, errcode.FieldErrors{{Path: valuePath(partData), Code: errcode.FieldMalformed}}
	}
	return p, u, nil
}

// checkField judges one field by itself.
func checkField(x Field, s string) errcode.Code {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return codeIf(x.Needed, errcode.FieldRequired)
	}
	switch x.Kind {
	case KindNumber:
		return codeIf(!numberPattern.MatchString(trimmed), errcode.FieldPattern)
	case KindChoice:
		known := slices.ContainsFunc(x.Choices, func(c Choice) bool { return c.Value == s })
		return codeIf(!known, errcode.FieldEnum)
	case KindSecret:
		return codeIf(s != line(s), errcode.FieldMalformed)
	case KindAddress:
		_, ok := parseAddress(trimmed)
		return codeIf(!ok, errcode.FieldMalformed)
	case KindLine:
		if s != line(s) {
			return errcode.FieldMalformed
		}
	}
	if slices.Contains(partIDs, x.ID) {
		return "" // judged by plan, with its form
	}
	p, ok := parsePattern(s)
	if !ok {
		return errcode.FieldMalformed
	}
	for _, n := range p.names() {
		if _, ok := messageNames[n]; !ok {
			return errcode.FieldUnknown
		}
	}
	return ""
}

func (t *Template) addressRefused(c errcode.Code) errcode.FieldErrors {
	at := valuesPath
	if id, ok := strings.CutPrefix(t.req.address[0][0].name, ownPrefix); ok {
		at = valuePath(id)
	}
	return errcode.FieldErrors{{Path: at, Code: c}}
}

// sample is an invented message with a value for every name. Its words hold what
// ends a comment or a tag, so that a place that cannot take them is found.
func sample() *Message {
	const words = `a -- b <c> & "d"`
	return &Message{
		Title: words, Text: words, App: words, Kind: "kind", ID: "1", Link: "https://app.example.com/?a=1&b=2",
		Details: []Detail{{Name: words, Value: words}}, Time: time.Unix(0, 0),
	}
}

// valuesPath is the path of a refusal that belongs to no one field.
const valuesPath = "values"

func valuePath(id string) string { return valuesPath + "." + id }

// Shown is what a page may show of v: the fields that are not sealed, and of an
// address its server alone.
func (t *Template) Shown(v Values) map[string]string {
	f := &filler{t: t, v: v}
	out := map[string]string{}
	for _, x := range t.fields {
		switch {
		case x.Kind == KindAddress:
			if u, ok := parseAddress(strings.TrimSpace(f.typed(x))); ok {
				out[x.ID] = u.Host
			}
		case !x.Kind.Sealed():
			out[x.ID] = f.typed(x)
		}
	}
	return out
}

// Preview is what a send would carry. Every sealed value is covered.
type Preview struct {
	Method string
	// Host is the server, with its port when it has one.
	Host string
	// Encrypted is false for a server that is reached without https.
	Encrypted bool
	Headers   []Detail
	Body      string
}

// Preview shows what [Sender.Send] would send. It looks up no name and reaches
// no server. It refuses what [Template.Check] refuses, but for how far a webhook
// may go.
func (t *Template) Preview(v Values, m Message) (Preview, error) {
	f := &filler{t: t, v: v, m: &m}
	p, u, bad := t.ready(f)
	if len(bad) > 0 {
		return Preview{}, bad
	}
	f.cover = true
	out := Preview{Method: p.method, Host: u.Host, Encrypted: u.Scheme == secure}
	out.Body, _ = p.body(f)
	for _, h := range p.headers {
		s, ok := f.header(h)
		if t.open {
			s = covered // a person may have typed the key itself
		}
		if ok {
			out.Headers = append(out.Headers, Detail{Name: h.name, Value: s})
		}
	}
	return out, nil
}
