package httpwire

import (
	"context"
	"net/http"
	"sync"
)

// hintCell is a request's account hint: unset until the principal is
// resolved, then the principal's.
type hintCell struct {
	hint     string
	mu       sync.Mutex
	resolved bool
}

type hintKey struct{}

func hintOf(r *http.Request) *hintCell {
	c, _ := r.Context().Value(hintKey{}).(*hintCell)
	return c
}

func (c *hintCell) resolve(hint string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.hint, c.resolved = hint, true
	c.mu.Unlock()
}

func (c *hintCell) current() (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hint, c.resolved
}

// hintReport is what a SetsCredential row's producer names during its run.
// It is open only on the context the producer is handed and closes when
// the producer returns, so a Guard, a hold or a late call names nothing.
type hintReport struct {
	named *string
	mu    sync.Mutex
	open  bool
}

type reportKey struct{}

func reportIn(ctx context.Context) *hintReport {
	rep, _ := ctx.Value(reportKey{}).(*hintReport)
	return rep
}

func (rep *hintReport) isOpen() bool {
	if rep == nil {
		return false
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	return rep.open
}

func (rep *hintReport) name(hint string) bool {
	if rep == nil {
		return false
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if rep.open {
		rep.named = &hint
	}
	return rep.open
}

func (rep *hintReport) close() {
	if rep == nil {
		return
	}
	rep.mu.Lock()
	rep.open = false
	rep.mu.Unlock()
}

func (rep *hintReport) reported() (string, bool) {
	if rep == nil {
		return "", false
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if rep.named == nil {
		return "", false
	}
	return *rep.named, true
}

// SetsCredential reports whether ctx is the one a SetsCredential row's
// producer was handed, during its run. httpwire does not see cookie
// writes: a cookie writer, such as access's, refuses a credential cookie
// when it reports false.
func SetsCredential(ctx context.Context) bool { return reportIn(ctx).isOpen() }

// SetAccountHint names hint, "" when signed out, as the account a
// SetsCredential row's answer leaves signed in. It counts only when called
// on the context the row's producer was handed, during its run, and only
// on an answer below 400; that answer's Account-Hint is hint, and one with
// no report keeps the admitted principal's. An Account-Hint header a
// producer sets is replaced. Called anywhere else, or with a hint that is
// neither "" nor 128 bits of canonical base64url, it changes nothing and
// logs at ERROR.
func SetAccountHint(ctx context.Context, hint string) {
	if hint != "" && !isAccountHint(hint) {
		logErrorContext(ctx, "httpwire.hint.invalid", "detail", "SetAccountHint got a hint that is not 128 bits of base64url and ignored it: pass the hint your guard gives for the account, or an empty text after a sign-out.")
		return
	}
	if !reportIn(ctx).name(hint) {
		logErrorContext(ctx, "httpwire.hint.misplaced", "detail", "SetAccountHint was called outside the run of the producer of a SetsCredential row and changed nothing: call it in the producer, with the context it got.")
	}
}
