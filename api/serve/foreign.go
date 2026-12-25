package serve

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// Foreign is an address for programs that speak a protocol of their own and
// can do nothing this library asks of a caller: Sonarr reads a feed over plain
// HTTP, by the container's name, with a secret in the address.
//
// It only reads. Unencrypted it is served to the home network alone.
type Foreign struct {
	// Path and everything below it, outside /api/, such as "/nyaa".
	Path string
	// Handler checks the secret, which is its own and opens nothing else. It
	// sees no cookie. The log names Path only, never what followed.
	Handler http.Handler
	// Unseen also serves a caller of whom only this machine's gateway can be
	// seen, unencrypted: a program in another container that uses the address of
	// the machine looks like that. So does anybody outside when the port is
	// forwarded to the internet, and then only the secret stands before the
	// feed: make it long and random, and let it open nothing that hurts.
	Unseen bool
	// Refuse says a refusal in the protocol's words, never as an empty
	// result: code.About is the sentence for it.
	Refuse func(w http.ResponseWriter, r *http.Request, code api.Code)
}

// KeyNotHere is what Foreign answers to a key of this app: whoever typed it in
// gave more than the address needs.
var KeyNotHere = api.Code{Name: "key_not_here", Status: http.StatusForbidden, About: "No key of this app is taken here. Use the address the app shows for this program, and replace the key."}

// Retired is an address this app had once. Whoever still asks there, such as
// an old client, hears one fixed answer: what to install. Nothing of the
// request is looked at, so any method, host name and port will do.
type Retired struct {
	Path       string // and everything below it
	Status     int    // such as 410
	Type, Body string // as the old client reads it
}

func checkAddresses(foreign []Foreign, retired []Retired) error {
	var errs []error
	paths := make([]string, 0, len(foreign)+len(retired))
	for _, x := range foreign {
		paths = append(paths, x.Path)
		if x.Handler == nil || x.Refuse == nil {
			errs = append(errs, fmt.Errorf("serve: Foreign %q needs a Handler and a Refuse", x.Path))
		}
	}
	for _, x := range retired {
		paths = append(paths, x.Path)
		if x.Status < 400 || x.Status > 599 || x.Type == "" {
			errs = append(errs, fmt.Errorf("serve: Retired %q needs a Status from 400 to 599 and a Type", x.Path))
		}
	}
	return errors.Join(append(errs, checkPaths(paths)...)...)
}

// checkPaths keeps the paths away from the calls and from one another.
func checkPaths(paths []string) (errs []error) {
	for i, p := range paths {
		if !strings.HasPrefix(p, "/") || p == "/" || path.Clean(p) != p || strings.ContainsAny(p, `%\?#`) || below(p, "/api") || below(api.Catalog, p) {
			errs = append(errs, fmt.Errorf("serve: %q is no plain path outside /api", p))
		}
		for _, o := range paths[:i] {
			if below(p, o) || below(o, p) {
				errs = append(errs, fmt.Errorf("serve: %q and %q overlap", o, p))
			}
		}
	}
	return errs
}

func (f *front) retiredAt(p string) *Retired {
	for i := range f.cfg.Retired {
		if x := &f.cfg.Retired[i]; below(p, x.Path) {
			return x
		}
	}
	return nil
}

func below(p, top string) bool { return p == top || strings.HasPrefix(p, top+"/") }

func (f *front) foreignAt(r *http.Request) *Foreign {
	for i := range f.cfg.Foreign {
		if x := &f.cfg.Foreign[i]; below(r.URL.Path, x.Path) {
			return x
		}
	}
	return nil
}

// loggedPath leaves out of the log what may be a secret: what follows a foreign
// address, also a mistyped one, and what a call takes from its address. The
// path of a page is logged as it is.
func (f *front) loggedPath(r *http.Request) string {
	switch p := path.Clean(r.URL.Path); {
	case f.foreignAt(r) != nil:
		return f.foreignAt(r).Path
	case f.retiredAt(p) != nil:
		return f.retiredAt(p).Path
	case p != r.URL.Path && p+"/" != r.URL.Path || f.mistyped(p):
		return "(crooked)"
	case isCall(r):
		_, at, _ := strings.Cut(r.Pattern, " ")
		return cmp.Or(at, "(no call)")
	}
	return r.URL.Path
}

// mistyped reports a foreign address in p, in other letters or further down.
func (f *front) mistyped(p string) bool {
	p = strings.ToLower(p)
	return slices.ContainsFunc(f.cfg.Foreign, func(x Foreign) bool { return strings.Contains(p, strings.ToLower(x.Path)+"/") })
}

// foreign answers the foreign addresses before the gate, which would refuse
// the container's name and the missing encryption.
func (f *front) foreign(gated http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if x := f.retiredAt(r.URL.Path); x != nil {
			r.Pattern = x.Path
			api.HangUp(w, r)
			w.Header().Set("Content-Type", x.Type)
			w.WriteHeader(x.Status)
			_, _ = io.WriteString(w, x.Body)
			return
		}
		x := f.foreignAt(r)
		if x == nil {
			gated.ServeHTTP(w, r)
			return
		}
		r.Pattern = x.Path
		w.Header().Set("Referrer-Policy", "no-referrer") // the address is the secret
		w.Header().Set("Cache-Control", "private, no-store")
		if code := f.refusesForeign(r, x); code.Name != "" {
			api.HangUp(w, r)
			refuseForeign(w, r, x, code)
			return
		}
		httpserver.CanonicalPaths(f.refuse)(x.Handler).ServeHTTP(w, withoutCookies(r))
	})
}

func (f *front) refusesForeign(r *http.Request, x *Foreign) api.Code {
	switch {
	case r.Method != http.MethodGet && r.Method != http.MethodHead || r.ContentLength != 0:
		return api.WrongMethod
	case len(r.Header.Values("Authorization")) > 0:
		return KeyNotHere
	case f.encrypted(r):
		return api.Code{}
	}
	switch f.near(r) {
	case homeYes:
		return api.Code{}
	case homeUnknown:
		if x.Unseen && !passedOn(r) {
			return api.Code{}
		}
		return api.HomeUnproven
	}
	return api.EncryptionNeeded
}

func refuseForeign(w http.ResponseWriter, r *http.Request, x *Foreign, code api.Code) {
	httpserver.AddLogAttrs(r.Context(), slog.String("refused", code.Name)) // many protocols refuse with status 200
	x.Refuse(w, r, code)
}

// withoutCookies hides a browser's cookies: somebody signed in who tries the
// address must see what the program will see.
func withoutCookies(r *http.Request) *http.Request {
	in := r.Clone(r.Context())
	in.Header.Del("Cookie")
	return in
}

// refuse writes a refusal of the gate, of the path check and of a handler
// that broke, in the words of whoever asked.
func (f *front) refuse(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, message string) {
	known, ok := gateCodes[code]
	if !ok {
		f.cfg.Log.ErrorContext(r.Context(), "serve: the gate refuses with a code nobody described", "code", code, "status", status, "message", message)
		known = api.Internal
	}
	for _, name := range []string{"Set-Cookie", "Location"} {
		w.Header().Del(name) // of an answer that broke
	}
	f.say(w, r, known)
}

// say refuses in the words of whoever asks.
func (f *front) say(w http.ResponseWriter, r *http.Request, code api.Code) {
	if x := f.foreignAt(r); x != nil {
		refuseForeign(w, r, x, f.helped(code))
		return
	}
	f.h.Refuse(w, sameID(r), f.refusal(code))
}

// helped is code with what Config.Help adds.
func (f *front) helped(code api.Code) api.Code {
	if more := f.cfg.Help[code.Name]; more != "" {
		code.About += " " + more
	}
	return code
}

// refusal of code, with the port to use instead where it names one.
func (f *front) refusal(code api.Code) *api.Error {
	e := api.Refuse(f.helped(code), "")
	if code.Values["port"] != "" {
		e.Detail = map[string]any{"port": f.port}
	}
	return e
}
