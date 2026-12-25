package serve

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/httpserver/v3"
)

// secretHeader is where a proxy sends Config.ProxySecret.
const secretHeader = "X-Proxy-Secret"

// proven stands among the trusted addresses for the proxy that sent the
// secret. Nothing on any network has it (RFC 6666).
const proven = "100::1"

// CallersUnseen is the code of the problem that Config.Blind hears of, and
// CallersUnseenAbout says what it means and what helps. Both are for the app's
// list of what is wrong right now.
const (
	CallersUnseen      = "callers_unseen"
	CallersUnseenAbout = "This app cannot see where people come from, so whatever goes by the address does not work, such as staying signed in longer at home. Behind a proxy: give the proxy and the app the same secret, or name the proxy's address in the app's settings. Without one: let the container see its callers' real addresses (host network, or Docker's userland proxy switched off)."
)

// trust is the proxies cfg names, and what says, once, that callers cannot be
// seen.
func trust(ctx context.Context, cfg *Config) (trusted *httpserver.TrustedProxies, blind func()) {
	all := slices.Clone(cfg.Proxies)
	if cfg.ProxySecret != "" {
		all = append(all, proven)
	}
	blind = sync.OnceFunc(func() {
		cfg.Log.WarnContext(ctx, "serve: "+CallersUnseenAbout)
		if cfg.Blind != nil {
			cfg.Blind()
		}
	})
	trusted, refused := httpserver.NewTrustedProxies(ctx, all, cfg.Log)
	if len(refused) > 0 {
		cfg.Log.WarnContext(ctx, "serve: no proxy is trusted, because entries of Config.Proxies are no single address, or the gateway of this machine, behind which everybody stands; use Config.ProxySecret there", "positions", refused)
		blind()
	}
	return trusted, blind
}

// introduced believes a request with Config.ProxySecret like one from an
// address in Config.Proxies. Nothing behind it sees the secret.
func (f *front) introduced(next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(f.cfg.ProxySecret))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.RemoteAddr, "["+proven+"]:") {
			r.RemoteAddr = "" // whoever it is, they proved nothing
		}
		said := r.Header.Values(secretHeader)
		r.Header.Del(secretHeader)
		if f.cfg.ProxySecret != "" && len(said) > 0 {
			got := sha256.Sum256([]byte(strings.Join(said, ",")))
			if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				f.say(w, r, api.ProxyWrong)
				return
			}
			r.RemoteAddr = "[" + proven + "]:0"
		}
		if f.blindTo(r) {
			f.blind()
		}
		next.ServeHTTP(w, r)
	})
}

// blindTo reports that somebody's browser asks and nobody can see from where.
// A stranger from outside who only pretends a proxy does not count.
func (f *front) blindTo(r *http.Request) bool {
	if !slices.ContainsFunc(f.cfg.Cookies, func(name string) bool { return len(r.CookiesNamed(name)) > 0 }) || f.client(r).IsValid() {
		return false
	}
	who := httpserver.ResolveClient(r, f.trusted.Live()...)
	return who.PeerTrusted || inside(who.Peer.Unmap())
}

// inside reports an address of this machine or of a network without a way in
// from outside.
func inside(a netip.Addr) bool { return a.IsPrivate() || a.IsLoopback() }
