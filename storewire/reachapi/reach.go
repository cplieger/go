package reachapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

// Reach is the section "reach".
type Reach struct {
	// TrustedProxies are the reverse proxies in front of the app, addresses or networks.
	TrustedProxies Proxies `json:"trusted_proxies"`
	// MonitoringNames are the names a monitoring program calls the app's port for it by. A
	// number needs none.
	MonitoringNames Names `json:"monitoring_names"`
	// CertificatePath and KeyPath are the files of a certificate that another program
	// renews, both empty for none.
	CertificatePath Path `json:"certificate_path"`
	KeyPath         Path `json:"key_path"`
}

type (
	// Proxy is an address or a network, "172.20.0.5" or "172.20.0.0/16".
	Proxy string
	// Proxies is a list of them.
	Proxies []Proxy
	// Name is the name of a host.
	Name string
	// Names is a list of them.
	Names []Name
	// Path is the full path of a file.
	Path string
)

const maxEntries = 64

// Bytes is the length of an IPv6 network with a zone at most.
func (Proxy) Bytes() (lo, hi int) { return 1, 64 }

// Count is how many there may be.
func (Proxies) Count() (lo, hi int) { return 0, maxEntries }

// Bytes is the length of a host's name.
func (Name) Bytes() (lo, hi int) { return 1, 253 }

// Count is how many there may be.
func (Names) Count() (lo, hi int) { return 0, maxEntries }

// Bytes is the longest path Linux takes.
func (Path) Bytes() (lo, hi int) { return 0, 4095 }

func nothing() Reach { return Reach{TrustedProxies: Proxies{}, MonitoringNames: Names{}} }

// Config configures a [Section].
type Config struct {
	// Names reads the app's address and its further names from the file of the settings, each
	// an https URL, such as what accesswire/signin holds. They take effect together with this
	// section: call [Section.Apply] after each save of them. nil is for an app that has none.
	Names func(ctx context.Context, q sqlitestore.Queryer) (publicURLs, aliases []string, err error)
	// Logger is slog.Default while nil.
	Logger *slog.Logger
}

// Section is the section with the ports it acts on. Build one with [New], put its
// [Section.Definition] and [Section.Row] into the app's settings and its [Specs] into the
// catalog, and open the ports with [Section.OpenPorts].
type Section struct {
	stored *settings.Section[Reach]
	open   atomic.Pointer[opened]
	cfg    Config
	mu     sync.Mutex // one Apply at a time, so that no older read lands last
}

type opened struct {
	db    *sqlitestore.DB
	ports *httpserver.Ports
}

var errNotOpen = errors.New("reachapi: the ports are not open")

// New builds a Section.
func New(cfg Config) *Section {
	return &Section{cfg: cfg, stored: &settings.Section[Reach]{Name: "reach", Local: true, Default: nothing, Check: check}}
}

// Definition is the section for settings.New.
func (s *Section) Definition() settings.Definition { return s.stored }

// Row is the section's calls. Whoever may save the set it stands in may save it, which has
// to be an owner alone: it decides whom the app believes, and what every browser trusts.
func (s *Section) Row() settingsapi.Row {
	return &settingsapi.Section[Reach, settingsapi.NoSecrets]{
		Section: s.stored, Title: "Proxies, certificate and monitoring", Rule: s.rule, Codes: codes(), Warns: []errcode.Code{CodeGateway},
	}
}

// OpenPorts is [httpserver.OpenPorts] with c.Settings from the file of the settings, which
// the section reads and saves from here on.
func (s *Section) OpenPorts(ctx context.Context, db *sqlitestore.DB, c *httpserver.PortsConfig) (*httpserver.Ports, error) {
	now, err := s.read(ctx, db)
	if err != nil {
		return nil, err
	}
	with := *c
	with.Settings = *now
	ports, err := httpserver.OpenPorts(ctx, &with)
	if err != nil {
		return nil, err
	}
	s.open.Store(&opened{db: db, ports: ports})
	return ports, nil
}

// Apply puts in force what the file of the settings says now. It belongs behind every save
// of this section and of the app's names, before the answer goes out: into Landed of
// settingsapi.Set or of accesswire/signin.
func (s *Section) Apply(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.open.Load()
	if o == nil {
		return errNotOpen
	}
	now, err := s.read(ctx, o.db)
	if err != nil {
		return err
	}
	return o.ports.Apply(ctx, now)
}

// AddProxy trusts one more address or network, for a command on the server before anybody
// can open the app through its proxy. It refuses what the page refuses, as an
// errcode.FieldErrors. One that is there already changes nothing.
func (s *Section) AddProxy(ctx context.Context, proxy string) error {
	return s.change(ctx, func(v *Reach) {
		if !slices.Contains(v.TrustedProxies, Proxy(proxy)) {
			v.TrustedProxies = append(v.TrustedProxies, Proxy(proxy))
		}
	})
}

// Reset empties the section, for an app that nobody can open any more because of it.
func (s *Section) Reset(ctx context.Context) error {
	return s.change(ctx, func(v *Reach) { *v = nothing() }, atProxies, atMonitoring, atCertificate, atKey)
}

// change saves what do makes of the section, for a command on the server.
// seen are fields that do sets also where nobody can read what is stored.
func (s *Section) change(ctx context.Context, do func(*Reach), seen ...string) error {
	o := s.open.Load()
	if o == nil {
		return errNotOpen
	}
	err := o.db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		st, err := s.stored.Change(ctx, tx, "server", func(v *Reach) error { do(v); return nil }, seen...)
		if err != nil {
			return err
		}
		all, err := s.with(ctx, tx, &st.Value)
		if err != nil {
			return err
		}
		var bad refusals
		if gateways := judge(&bad, o.ports.Check(ctx, all), &st.Value); gateways > 0 && len(st.Changed) > 0 {
			s.log().Warn("reach.proxy.gateway", "detail", "trust the gateway of this machine only when the proxy runs on it, since whoever comes through it can claim any address")
		}
		// What was wrong before is no reason to refuse the way back.
		bad = slices.DeleteFunc(bad, func(x refusal) bool { return !slices.Contains(st.Changed, x.at) })
		if len(bad) > 0 {
			return bad.fields()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.Apply(ctx)
}

func (s *Section) read(ctx context.Context, db *sqlitestore.DB) (all *httpserver.PortSettings, err error) {
	err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		// All that is stored, also what a later version no longer takes: the app has to open,
		// or nobody could set it right.
		st, bad := s.stored.Stored(ctx, tx)
		if bad == nil {
			all, bad = s.with(ctx, tx, &st.Value)
		}
		return bad
	})
	return all, err
}

// with is v beside the app's names in q.
func (s *Section) with(ctx context.Context, q sqlitestore.Queryer, v *Reach) (*httpserver.PortSettings, error) {
	all := &httpserver.PortSettings{
		Files:          httpserver.CertFiles{Certificate: string(v.CertificatePath), Key: string(v.KeyPath)},
		TrustedProxies: texts(v.TrustedProxies), OpsHosts: texts(v.MonitoringNames),
	}
	if s.cfg.Names == nil {
		return all, nil
	}
	var err error
	if all.PublicURLs, all.Aliases, err = s.cfg.Names(ctx, q); err != nil {
		return nil, fmt.Errorf("reachapi: the app's names: %w", err)
	}
	return all, nil
}

func texts[S ~string](list []S) []string {
	out := make([]string, len(list))
	for i, x := range list {
		out[i] = string(x)
	}
	return out
}

func (s *Section) log() *slog.Logger {
	if s.cfg.Logger != nil {
		return s.cfg.Logger
	}
	return slog.Default()
}

const (
	atProxies     = "trusted_proxies"
	atMonitoring  = "monitoring_names"
	atCertificate = "certificate_path"
	atKey         = "key_path"
)

// check is the section's own check.
func check(f settings.Findings, v Reach) {
	twice(f, atProxies, v.TrustedProxies)
	twice(f, atMonitoring, v.MonitoringNames)
}

func twice[S ~string](f settings.Findings, list string, all []S) {
	for i, x := range all {
		if slices.Contains(all[:i], x) {
			f.Refuse(entry(list, i), errcode.FieldDuplicate, entry(list, i))
		}
	}
}

func entry(list string, i int) string { return list + "[" + strconv.Itoa(i) + "]" }

// rule judges a save by the ports it acts on and by the request that brings it.
func (s *Section) rule(ctx context.Context, q sqlitestore.Queryer, f *settingsapi.Findings, was *Reach, now Reach) error {
	o := s.open.Load()
	if o == nil {
		return errNotOpen
	}
	all, err := s.with(ctx, q, &now)
	if err != nil {
		return err
	}
	if gateways := judge(f, o.ports.Check(ctx, all), &now); was == nil || !slices.Equal(was.TrustedProxies, now.TrustedProxies) {
		f.WarnCount(CodeGateway, gateways)
	}
	return nil
}

// refuser is a [settingsapi.Findings], or the list of a command on the server.
type refuser interface {
	Refuse(path string, code errcode.Code, restsOn ...string)
}

// judge tells f what c has against v, and answers how many trusted proxies are gateways of
// the machine.
func judge(f refuser, c httpserver.PortsCheck, v *Reach) (gateways int) {
	for _, i := range c.Proxies.Positions {
		f.Refuse(entry(atProxies, i), errcode.FieldPattern, entry(atProxies, i))
	}
	for _, i := range c.OpsHosts.Setting {
		f.Refuse(entry(atMonitoring, i), errcode.FieldPattern, entry(atMonitoring, i))
	}
	if c.Proxies.RoutesUnreadable && len(v.TrustedProxies) > 0 {
		f.Refuse(atProxies, CodeAddressesUnread, atProxies)
	}
	if c.LosesProxy {
		f.Refuse(atProxies, CodeShutsPage, atProxies)
	}
	if c.LosesCertificate {
		f.Refuse(atCertificate, CodeCertificateByName, atCertificate, atKey)
	}
	if e := c.Files; e != nil {
		at := atCertificate
		if e.File == httpserver.CertFileKey {
			at = atKey
		}
		f.Refuse(at, CertificateCode(e.Reason), atCertificate, atKey)
	}
	return len(c.Proxies.Relays)
}

// refusals are what is wrong with a command on the server.
type refusals []refusal

type refusal struct {
	at   string // the field it stands at or in
	path string
	code errcode.Code
}

func (l *refusals) Refuse(path string, code errcode.Code, _ ...string) {
	at, _, _ := strings.Cut(path, "[")
	*l = append(*l, refusal{at: at, path: path, code: code})
}

func (l refusals) fields() errcode.FieldErrors {
	out := make(errcode.FieldErrors, len(l))
	for i, x := range l {
		out[i] = errcode.Field{Path: x.path, Code: x.code}
	}
	return out
}
