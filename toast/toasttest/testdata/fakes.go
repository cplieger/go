package testdata

import (
	"context"
	"sync"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
)

// Sealer answers a sealer over a fixed key, so a Topic is byte-stable
// across runs.
func Sealer() *sealed.Sealer { return sealed.New(SealerKey) }

// SealerKey is Sealer's key; OtherSealer stands for a replaced key file.
var SealerKey = [32]byte{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16,
	17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32,
}

// OtherSealer answers a sealer over another fixed key, under which nothing
// Sealer sealed opens.
func OtherSealer() *sealed.Sealer {
	k := SealerKey
	k[0] = 0xff
	return sealed.New(k)
}

// Scope is a fake API key's scope, carried in Principal.Ref.
type Scope struct{ Read bool }

// Session answers a session principal of account.
func Session(account string) toast.Principal {
	return toast.Principal{Account: account, Session: "session-" + account, Device: "Firefox on Linux"}
}

// Key answers an API key principal of account, with or without the read
// scope.
func Key(account string, read bool) toast.Principal {
	return toast.Principal{Account: account, Key: true, Ref: Scope{Read: read}}
}

// Rights is a fake Config.Authorize: every principal may read every kind
// until Demote takes an account's rights, and a key reads only with its
// read scope.
type Rights struct {
	demoted map[string]bool
	mu      sync.Mutex
}

// NewRights answers Rights with no account demoted.
func NewRights() *Rights { return &Rights{demoted: map[string]bool{}} }

// Demote makes account fail every read check from now on.
func (r *Rights) Demote(account string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.demoted[account] = true
}

// Authorize answers whether p may read a toast now.
func (r *Rights) Authorize(_ context.Context, _ *sqlitestore.Tx, p toast.Principal, _, _ string) bool {
	if s, ok := p.Ref.(Scope); ok && !s.Read {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.demoted[p.Account]
}
