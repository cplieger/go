package reachapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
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
	// File gives the open file of the settings, or why it is not open, as File of
	// settingsapi.Set does.
	File func() (*sqlitestore.DB, error)
	// Names reads the app's address and its further names, each an https URL, from the file
	// that has them, which need not be the one of the settings: accesswire/signin keeps them
	// beside the accounts. They take effect together with this section: call [Section.Apply]
	// after each save of them. nil is for an app that has none.
	Names func(ctx context.Context) (publicURLs, aliases []string, err error)
	// Logger is slog.Default while nil.
	Logger *slog.Logger
	// Save says who may save the section: an owner alone, in their own session, after a
	// recent full sign-in, as accesswire/signin asks for the settings beside it. The section
	// decides whom the app believes and what every browser trusts, so [New] refuses less.
	Save httpwire.Access
}

// Section is the section with the ports it acts on. Build one with [New], put its
// [Section.Definition] and [Section.Row] into the app's settings and its [Specs] into the
// catalog, and open the ports with [Section.OpenPorts].
type Section struct {
	stored *settings.Section[Reach]
	ports  atomic.Pointer[httpserver.Ports]
	cfg    Config
	mu     sync.Mutex // one Apply at a time, so that no older read lands last
}

// ErrNotInForce is a change by [Section.AddProxy] or [Section.Reset] that is saved, and that
// the ports could not take over. They take it at the next start. Its method Saved() bool says
// true, for a command that does not import this package.
var ErrNotInForce error = notInForceError{}

type notInForceError struct{}

func (notInForceError) Error() string {
	return "reachapi: it is saved, but the ports go on with what was before"
}

func (notInForceError) Saved() bool { return true }

var errNotOpen = errors.New("reachapi: the ports are not open")

// applyEnds is how long the ports have for a change by a command.
const applyEnds = 30 * time.Second

// New builds a Section.
func New(cfg *Config) (*Section, error) {
	if cfg.File == nil {
		return nil, errors.New("reachapi: Config.File is missing")
	}
	if a := &cfg.Save; a.Class != httpwire.Session || !a.PersonOnly || a.RecentAuth != httpwire.RecentFullSignIn || a.Scope == "" {
		return nil, errors.New("reachapi: Config.Save has to ask for a right in a person's session after a recent full sign-in (Scope, Session, PersonOnly, RecentFullSignIn)")
	}
	return &Section{cfg: *cfg, stored: &settings.Section[Reach]{Name: "reach", Local: true, Default: nothing, Check: check}}, nil
}

// Definition is the section for settings.New.
func (s *Section) Definition() settings.Definition { return s.stored }

// Row is the section's calls. Whoever Config.Save admits may save it, whatever the set it
// stands in asks for. With another right than the set's, the set needs its May.
func (s *Section) Row() settingsapi.Row {
	return &settingsapi.Section[Reach, settingsapi.NoSecrets]{
		Section: s.stored, Title: "Proxies, certificate and monitoring", SaveAccess: s.cfg.Save,
		Look: s.look, Rule: s.rule, Codes: codes(), Warns: []errcode.Code{CodeGateway, CodeNetwork},
	}
}

// OpenPorts is [httpserver.OpenPorts] with c.Settings from what is saved. The section acts
// on these ports from here on. When the settings or the names cannot be read, the ports open
// without them and the log says so, since the page that tells what is wrong needs a port:
// call [Section.Apply] once they can be read again.
func (s *Section) OpenPorts(ctx context.Context, c *httpserver.PortsConfig) (*httpserver.Ports, error) {
	now, err := s.read(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		s.log().Error("reach.settings.unreadable", "detail", "The app opens without the names or the trusted proxies that it cannot read. It can be opened by its IP address.", "error", err)
	}
	with := *c
	with.Settings = *now
	ports, err := httpserver.OpenPorts(ctx, &with)
	if err != nil {
		return nil, err
	}
	s.ports.Store(ports)
	return ports, nil
}

// Apply puts in force what is saved now. It belongs behind every save of this section and of
// the app's names, before the answer goes out: into Landed of settingsapi.Set and of
// accesswire/signin. With an error the ports go on as they are.
func (s *Section) Apply(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ports := s.ports.Load()
	if ports == nil {
		return errNotOpen
	}
	now, err := s.read(ctx)
	if err != nil {
		return err
	}
	return ports.Apply(ctx, now)
}

// AddProxy trusts one more address or network, for a command on the server before anybody
// can open the app through its proxy. It refuses what the page refuses, as an
// errcode.FieldErrors, and answers what the page would warn of, [CodeGateway] or
// [CodeNetwork], so that the command can say it. One that is there already changes nothing. Where
// nobody can read what is stored, it begins with an empty section: the new proxy is all it has.
func (s *Section) AddProxy(ctx context.Context, proxy string) (warns []errcode.Code, err error) {
	return s.change(ctx, func(v *Reach) {
		if !slices.Contains(v.TrustedProxies, Proxy(proxy)) {
			v.TrustedProxies = append(v.TrustedProxies, Proxy(proxy))
		}
	})
}

// Reset empties the section, for an app that nobody can open any more because of it.
func (s *Section) Reset(ctx context.Context) error {
	_, err := s.change(ctx, func(v *Reach) { *v = nothing() }, atProxies, atMonitoring, atCertificate, atKey)
	return err
}

// change saves what do makes of the section, for a command on the server, which names no
// new certificate. seen are fields that do sets also where nobody can read what is stored.
func (s *Section) change(ctx context.Context, do func(*Reach), seen ...string) (warns []errcode.Code, err error) {
	ports := s.ports.Load()
	if ports == nil {
		return nil, errNotOpen
	}
	db, err := s.cfg.File()
	if err != nil {
		return nil, err
	}
	err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		was, bad := s.stored.Stored(ctx, tx)
		if bad != nil {
			return bad
		}
		to := func(v *Reach) error { do(v); return nil }
		st, bad := s.stored.Change(ctx, tx, "server", to, seen...)
		if errors.Is(bad, settings.ErrInvalid) { // nobody can read any of it
			st, bad = s.stored.Repair(ctx, tx, "server", to)
		}
		if bad != nil {
			return bad
		}
		var against refusals
		c := ports.Check(ctx, portSettings(&st.Value))
		judge(&against, &c, was.Value.TrustedProxies, &st.Value)
		// What was wrong before is no reason to refuse the way back.
		against = slices.DeleteFunc(against, func(x refusal) bool {
			return !slices.Contains(st.Changed, x.at) || slices.ContainsFunc(was.Value.TrustedProxies, func(p Proxy) bool {
				i := slices.Index(st.Value.TrustedProxies, p)
				return i >= 0 && x.path == entry(atProxies, i)
			})
		})
		if len(against) > 0 {
			return against.fields()
		}
		warns = slices.Sorted(maps.Keys(warnings(&c, was.Value.TrustedProxies, st.Value.TrustedProxies)))
		return nil
	})
	if err != nil {
		return nil, err
	}
	// It is saved, whatever becomes of the command.
	ctx, end := context.WithTimeout(context.WithoutCancel(ctx), applyEnds)
	defer end()
	if err := s.Apply(ctx); err != nil {
		return warns, fmt.Errorf("%w: %w", ErrNotInForce, err)
	}
	return warns, nil
}

// read is what is saved now. Beside an error it is what can be read all the same.
func (s *Section) read(ctx context.Context) (*httpserver.PortSettings, error) {
	v := nothing()
	db, err := s.cfg.File()
	if err == nil {
		err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
			// All that is stored, also what a later version no longer takes: the app has to
			// open, or nobody could set it right.
			st, bad := s.stored.Stored(ctx, tx)
			if bad == nil {
				v = st.Value
			}
			return bad
		})
	}
	all := portSettings(&v)
	if s.cfg.Names == nil {
		return all, err
	}
	public, aliases, bad := s.cfg.Names(ctx)
	if bad != nil {
		return all, errors.Join(err, fmt.Errorf("reachapi: the app's names: %w", bad))
	}
	all.PublicURLs, all.Aliases = public, aliases
	return all, err
}

// portSettings is v for the ports, without the app's names, which are saved elsewhere.
func portSettings(v *Reach) *httpserver.PortSettings {
	return &httpserver.PortSettings{Files: certFiles(v), TrustedProxies: texts(v.TrustedProxies), OpsHosts: texts(v.MonitoringNames)}
}

func certFiles(v *Reach) httpserver.CertFiles {
	return httpserver.CertFiles{Certificate: string(v.CertificatePath), Key: string(v.KeyPath)}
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

// look reads the files of a certificate before the save has its turn, since a share can hang.
func (s *Section) look(ctx context.Context, now Reach) (any, error) {
	ports := s.ports.Load()
	if ports == nil {
		return nil, errNotOpen
	}
	return ports.CheckFiles(ctx, certFiles(&now)), nil
}

// rule judges a save by the ports it acts on and by the request that brings it. A check while
// somebody types says nothing of files it would have to read: it asks for no recent sign-in.
func (s *Section) rule(ctx context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, was *Reach, now Reach) error {
	ports := s.ports.Load()
	if ports == nil {
		return errNotOpen
	}
	c := ports.Check(ctx, portSettings(&now))
	var old Proxies
	if was != nil {
		old = was.TrustedProxies
	}
	judge(f, &c, old, &now)
	files, looked := settingsapi.Looked(ctx).(httpserver.CertFilesCheck)
	if !looked && (now.CertificatePath == "" || now.KeyPath == "") {
		files = ports.CheckFiles(ctx, certFiles(&now)) // which reads none then
	}
	judgeFiles(f, &files)
	for code, n := range warnings(&c, old, now.TrustedProxies) {
		f.WarnCount(code, n)
	}
	return nil
}

// refuser is a [settingsapi.Findings], or the list of a command on the server.
type refuser interface {
	Refuse(path string, code errcode.Code, restsOn ...string)
}

// judge tells f what c has against v, whose proxies were was before. What c says of the app's
// names does not count, since v has none.
func judge(f refuser, c *httpserver.PortsCheck, was Proxies, v *Reach) {
	for _, i := range c.Proxies.Positions {
		f.Refuse(entry(atProxies, i), errcode.FieldPattern, entry(atProxies, i))
	}
	for _, i := range c.OpsHosts.Setting {
		f.Refuse(entry(atMonitoring, i), errcode.FieldPattern, entry(atMonitoring, i))
	}
	// Without the machine's addresses nobody can tell what a new entry is. Those that were
	// there before are no reason to refuse another change.
	if c.Proxies.RoutesUnreadable && slices.ContainsFunc(v.TrustedProxies, func(p Proxy) bool { return !slices.Contains(was, p) }) {
		f.Refuse(atProxies, CodeAddressesUnread, atProxies)
	}
	if c.LosesProxy {
		f.Refuse(atProxies, CodeShutsPage, atProxies)
	}
}

func judgeFiles(f refuser, c *httpserver.CertFilesCheck) {
	if c.LosesName {
		f.Refuse(atCertificate, CodeCertificateByName, atCertificate, atKey)
	}
	if c.Wrong != nil {
		at := atCertificate
		if c.Wrong.File == httpserver.CertFileKey {
			at = atKey
		}
		f.Refuse(at, CertificateCode(c.Wrong.Reason), atCertificate, atKey)
	}
}

// warnings are the proxies of now that are not in was and that let more in than one proxy, by
// what to say of them.
func warnings(c *httpserver.PortsCheck, was, now Proxies) map[errcode.Code]int {
	out := map[errcode.Code]int{}
	for i, p := range now {
		if slices.Contains(was, p) || slices.Contains(c.Proxies.Positions, i) {
			continue
		}
		if slices.Contains(c.Proxies.Relays, i) {
			out[CodeGateway]++
		} else if network, err := netip.ParsePrefix(strings.TrimSpace(string(p))); err == nil && !network.IsSingleIP() {
			out[CodeNetwork]++
		}
	}
	return out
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
