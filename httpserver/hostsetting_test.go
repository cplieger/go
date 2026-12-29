package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

const (
	settingSentence = "Add this request's host name to ALLOWED_HOSTS, or use a host name it lists."
	bothSentence    = "Add this request's host name to ALLOWED_HOSTS or the public URL in Settings, or use a host name they list."
	publicURLPlace  = "the public URL in Settings"
)

func hostSetting(t *testing.T, entries []string, opts ...httpserver.HostAllowlistOption) *httpserver.HostPolicy {
	t.Helper()
	p, refused := httpserver.ParseHostSetting("ALLOWED_HOSTS", entries, append(opts, httpserver.WithHostAllowlistLogger(discardLogger()))...)
	if len(refused.Setting)+len(refused.Source) > 0 || !p.Active() {
		t.Fatalf("ParseHostSetting(%q) = active %v, refused %+v; want an active policy refusing nothing", entries, p.Active(), refused)
	}
	return p
}

func TestParseHostSettingDropsAnEntryNoHostCanMatch(t *testing.T) {
	const cred = "http://user:s3cr3t@scraper.example/metrics"
	for name, tc := range map[string]struct {
		setting         string
		entries         []string
		opts            []httpserver.HostAllowlistOption
		good            string
		setting0, from2 []int
	}{
		"one entry":                          {setting: "ALLOWED_HOSTS", entries: []string{"app.example", cred}, good: "app.example", setting0: []int{1}},
		"blank entries keep their positions": {setting: "ALLOWED_HOSTS", entries: []string{"app.example", "", " \t", "bad/entry", cred}, good: "app.example", setting0: []int{3, 4}},
		"an entry from the second place": {
			setting: "ALLOWED_HOSTS", entries: []string{"app.example"}, good: "saved.example", from2: []int{1},
			opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource(publicURLPlace, []string{"saved.example", cred})},
		},
		"both places": {
			setting: "ALLOWED_HOSTS", entries: []string{cred, "app.example"}, good: "app.example", setting0: []int{0}, from2: []int{1},
			opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource(publicURLPlace, []string{"", cred})},
		},
		"blank setting":      {setting: " ", entries: []string{"app.example", cred}, good: "app.example", setting0: []int{1}},
		"blank source place": {setting: "ALLOWED_HOSTS", entries: []string{"app.example"}, good: "app.example", opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource("", nil)}},
	} {
		t.Run(name, func(t *testing.T) {
			before := time.Now().UTC().Truncate(time.Second)
			p, refused := httpserver.ParseHostSetting(tc.setting, tc.entries, tc.opts...)
			if !p.Active() {
				t.Fatal("ParseHostSetting returned an inactive policy; a dropped entry must leave the check on")
			}
			if !slices.Equal(refused.Setting, tc.setting0) || !slices.Equal(refused.Source, tc.from2) {
				t.Errorf("refusals = %v and %v, want %v and %v", refused.Setting, refused.Source, tc.setting0, tc.from2)
			}
			if refused.Since.Location() != time.UTC || refused.Since.Nanosecond() != 0 || refused.Since.Before(before) || refused.Since.After(time.Now()) {
				t.Errorf("Since = %v, want this instant in UTC, whole seconds", refused.Since)
			}
			for host, want := range map[string]bool{tc.good: true, cred: false, "scraper.example": false, "bad/entry": false} {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.Host = host
				if p.Allows(req) != want {
					t.Errorf("Allows(Host %q) = %v, want %v", host, !want, want)
				}
			}
		})
	}
}

func TestHostSettingRefusalNamesTheSetting(t *testing.T) {
	refuse := func(t *testing.T, p *httpserver.HostPolicy) httpserver.ErrorResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "rebind.example"
		rec := httptest.NewRecorder()
		p.Middleware(nil)(okHandler()).ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		return strictEnvelope(t, rec)
	}
	if env := refuse(t, hostSetting(t, []string{"app.example"})); env.Code != "host_not_allowed" || env.Remediation != settingSentence {
		t.Errorf("envelope = %+v, want host_not_allowed with %q", env, settingSentence)
	}
	both := hostSetting(t, []string{"app.example"}, httpserver.WithHostSource(publicURLPlace, []string{"saved.example"}))
	if env := refuse(t, both); env.Remediation != bothSentence {
		t.Errorf("remediation = %q, want %q", env.Remediation, bothSentence)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "saved.example"
	if !both.Allows(req) {
		t.Error("a host listed only in the second place was refused")
	}
}

func TestListenOpsRefusalNamesHostsSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		setting, want string
	}{
		"HostsSetting words it":  {setting: "ALLOWED_HOSTS", want: settingSentence},
		"blank keeps CodeSpecs'": {want: httpserver.CodeSpecs()["host_not_allowed"].Remediation},
		"whitespace is blank":    {setting: " \t", want: httpserver.CodeSpecs()["host_not_allowed"].Remediation},
	} {
		t.Run(name, func(t *testing.T) {
			c := opsConfig("127.0.0.1:0")
			c.Hosts, c.HostsSetting = []string{"ops.example"}, tc.setting
			o := listenOps(t, c)
			runOps(t, o)
			rec := opsDo(t, http.MethodGet, o.Addr().String(), "/metrics", "rebind.example")
			if env := strictEnvelope(t, rec); env.Code != "host_not_allowed" || env.Remediation != tc.want {
				t.Errorf("envelope = %+v, want host_not_allowed with %q", env, tc.want)
			}
		})
	}
}

func TestListenOpsLivePolicyWordsItsRefusal(t *testing.T) {
	c := opsConfig("127.0.0.1:0")
	p := hostSetting(t, []string{"ops.example"})
	c.HostPolicy = func() *httpserver.HostPolicy { return p }
	o := listenOps(t, c)
	runOps(t, o)
	rec := opsDo(t, http.MethodGet, o.Addr().String(), "/metrics", "rebind.example")
	if env := strictEnvelope(t, rec); env.Remediation != settingSentence {
		t.Errorf("remediation = %q, want the policy's %q", env.Remediation, settingSentence)
	}
}

func TestSplitAndListCallersGetOnePolicy(t *testing.T) {
	split := httpserver.SplitHostSetting(" app.example ,\u200bops.example\ufeff,, 192.0.2.7 ")
	if len(split) != 4 || split[0] != "app.example" || split[1] != "ops.example" || split[2] != "" {
		t.Fatalf("SplitHostSetting = %q, want 4 entries, edges trimmed, the blank kept", split)
	}
	list := []string{"app.example", " ops.example\u200b", "", "\t192.0.2.7"}
	fromSplit, fromList := hostSetting(t, split), hostSetting(t, list)
	if fromSplit.Size() != 3 || fromList.Size() != 3 {
		t.Errorf("Size = %d (split) and %d (list), want 3", fromSplit.Size(), fromList.Size())
	}
	for _, host := range []string{"app.example", "OPS.example:8443", "192.0.2.7", "other.example", "\u200bops.example"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		if fromSplit.Allows(req) != fromList.Allows(req) {
			t.Errorf("Host %q: split policy admits %v, list policy %v", host, fromSplit.Allows(req), fromList.Allows(req))
		}
	}
	_, fromSplitRefused := httpserver.ParseHostSetting("ALLOWED_HOSTS", httpserver.SplitHostSetting("a.example,,b/c"))
	_, fromListRefused := httpserver.ParseHostSetting("ALLOWED_HOSTS", []string{"a.example", "", "b/c"})
	if !slices.Equal(fromSplitRefused.Setting, []int{2}) || !slices.Equal(fromListRefused.Setting, []int{2}) {
		t.Errorf("refusals = %v and %v, want position 2 in both", fromSplitRefused.Setting, fromListRefused.Setting)
	}
}

func TestHostRefusalSpecs(t *testing.T) {
	base := httpserver.CodeSpecs()["host_not_allowed"]
	for name, tc := range map[string]struct {
		setting string
		opts    []httpserver.HostAllowlistOption
		want    string
	}{
		"setting":             {setting: "ALLOWED_HOSTS", want: settingSentence},
		"setting and a place": {setting: "ALLOWED_HOSTS", opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource(publicURLPlace, nil)}, want: bothSentence},
		"blank":               {setting: "", want: base.Remediation},
		"blank place":         {setting: "ALLOWED_HOSTS", opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource("", nil)}, want: settingSentence},
		"invisible place":     {setting: "ALLOWED_HOSTS", opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource(" \u200b\t", nil)}, want: settingSentence},
	} {
		t.Run(name, func(t *testing.T) {
			got := httpserver.HostRefusalSpecs(tc.setting, tc.opts...)
			want := errcode.Spec{Status: base.Status, Remediation: tc.want, NoEffect: base.NoEffect}
			if len(got) != 1 || got["host_not_allowed"] != want {
				t.Errorf("HostRefusalSpecs(%q) = %+v, want only host_not_allowed: %+v", tc.setting, got, want)
			}
		})
	}
}
