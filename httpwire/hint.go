package httpwire

import (
	"context"
	"net/http"
	"sync"
)

// hintCell is a request's account hint: unset until the principal is
// resolved, then the principal's, or what a SetsCredential handler names.
type hintCell struct {
	named          *string
	hint           string
	mu             sync.Mutex
	resolved       bool
	setsCredential bool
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

// unname drops a hint the handler named, when its answer is replaced by a
// refusal that sets no credential.
func (c *hintCell) unname() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.named = nil
	c.mu.Unlock()
}

// isNamed reports whether the handler named its answer's hint.
func (c *hintCell) isNamed() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.named != nil
}

func (c *hintCell) current() (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.named != nil {
		return *c.named, true
	}
	return c.hint, c.resolved
}

// SetAccountHint names hint, "" when signed out, as the account a
// SetsCredential row's answer leaves signed in; the answer's Account-Hint
// is hint from then on. It is the only way such a row names one: an
// Account-Hint header a handler sets is replaced. Called anywhere else it
// changes nothing and logs at
// ERROR; so is a hint that is neither "" nor 128 bits of canonical
// base64url. A refusal that replaces the handler's answer drops it, and a
// SetsCredential row's success that names none answers internal_error.
func SetAccountHint(ctx context.Context, hint string) {
	c, _ := ctx.Value(hintKey{}).(*hintCell)
	if c == nil || !c.setsCredential {
		logErrorContext(ctx, "httpwire: SetAccountHint on a row that sets no credential, ignored")
		return
	}
	if hint != "" && !isAccountHint(hint) {
		logErrorContext(ctx, "httpwire: SetAccountHint named a hint that is not 128 bits of base64url, ignored")
		return
	}
	c.mu.Lock()
	c.named = &hint
	c.mu.Unlock()
}
