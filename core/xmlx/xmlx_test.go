package xmlx

import (
	"errors"
	"strings"
	"testing"
)

func TestUnmarshal(t *testing.T) {
	const feed = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><item a="1"><title>A &amp; B</title></item><item><title><![CDATA[C]]></title></item></channel></rss>`
	for _, tt := range []struct {
		name, text string
		most       int
		is         error
		ok         bool
	}{
		{"fine", feed, 8, nil, true},
		{"one too many", feed, 7, ErrTooMany, false},
		{"many small ones", "<rss>" + strings.Repeat("<a/>", 1000) + "</rss>", 1000, ErrTooMany, false},
		{"entities that grow", `<!DOCTYPE x [<!ENTITY a "aaaa">]><rss>&a;</rss>`, 99, ErrDirective, false},
		{"an unknown entity", `<rss>&a;</rss>`, 99, nil, false},
		{"cut off", feed[:90], 99, nil, false},
		{"nothing", "", 9, nil, false},
		{"a name without end", "<rss><" + strings.Repeat("a", 5000) + "></b></rss>", 9, nil, false},
		{"another encoding", `<?xml version="1.0" encoding="ISO-8859-1"?><rss/>`, 9, nil, false},
	} {
		var v struct {
			Items []struct {
				Title string `xml:"title"`
			} `xml:"channel>item"`
		}
		err := Unmarshal([]byte(tt.text), &v, tt.most)
		if (err == nil) != tt.ok || tt.is != nil && !errors.Is(err, tt.is) {
			t.Errorf("%s: %v, want fine %v, %v", tt.name, err, tt.ok, tt.is)
		}
		if err != nil && len(err.Error()) > 200 {
			t.Errorf("%s: an error of %d bytes", tt.name, len(err.Error()))
		}
		if tt.ok && (len(v.Items) != 2 || v.Items[0].Title != "A & B" || v.Items[1].Title != "C") {
			t.Errorf("%s: read %+v", tt.name, v)
		}
	}
}
