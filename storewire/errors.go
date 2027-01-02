package storewire

import (
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
)

// Owner answers each error of [sqlitestore], for the Owners of a call whose
// handler saves or reads.
//
// Every code but outcome_unknown says that nothing was done. So a handler
// returns an error of the store as it is only from its first save. After one
// that has landed it answers with a code of its own. Under a key such a refusal
// is not kept, so a repeat runs once the store is well.
//
// A broken rule of a table ([sqlitestore.Conflict]) has no code here, since
// only the app knows what it means.
func Owner() *httpwire.Owner {
	o := &httpwire.Owner{Name: "sqlitestore", Sentinels: map[string]error{}, Outside: map[string]string{}}
	for _, e := range known {
		o.Sentinels[e.name] = e.err
		if e.code == "" {
			o.Outside[e.name] = e.why
			continue
		}
		o.Codes = append(o.Codes, httpwire.OwnerCode{Err: e.err, Code: e.code})
	}
	return o
}

// known is every error of the store, in the order httpwire looks at them.
// ErrUnknown is first, since it carries the error that led to it. The errors
// of opening reach a call when the app says with them why a file is not open.
var known = []struct {
	name string
	err  error
	code errcode.Code
	why  string
}{
	{name: "ErrUnknown", err: sqlitestore.ErrUnknown, code: httpwire.CodeOutcomeUnknown},
	{name: "ErrFull", err: sqlitestore.ErrFull, code: httpwire.CodeStoreFull},
	{name: "ErrNoRoom", err: sqlitestore.ErrNoRoom, code: httpwire.CodeStoreFull},
	{name: "ErrDisk", err: sqlitestore.ErrDisk, code: httpwire.CodeStoreSavesFailing},
	{name: "ErrDamaged", err: sqlitestore.ErrDamaged, code: httpwire.CodeStoreDamaged},
	{name: "ErrClosed", err: sqlitestore.ErrClosed, code: httpwire.CodeStoreUnavailable},
	{name: "ErrGone", err: sqlitestore.ErrGone, code: httpwire.CodeStoreUnavailable},
	{name: "ErrBusy", err: sqlitestore.ErrBusy, code: httpwire.CodeStoreUnavailable},
	{name: "ErrLocked", err: sqlitestore.ErrLocked, code: httpwire.CodeStoreUnavailable},
	{name: "ErrNetworkFolder", err: sqlitestore.ErrNetworkFolder, code: httpwire.CodeStoreUnavailable},
	{name: "ErrNotMounted", err: sqlitestore.ErrNotMounted, why: "only the first start of an app gets it, before there is an API"},
	{name: "ErrLost", err: sqlitestore.ErrLost, why: "only the start of an app gets it, and a backup that somebody makes before they have chosen how to go on, whose attempt says so"},
	{name: "ErrMissing", err: sqlitestore.ErrMissing, code: httpwire.CodeStoreUnavailable},
	{name: "ErrLogAlone", err: sqlitestore.ErrLogAlone, code: httpwire.CodeStoreUnavailable},
	{name: "ErrCopied", err: sqlitestore.ErrCopied, code: httpwire.CodeStoreUnavailable},
	{name: "ErrLogMissing", err: sqlitestore.ErrLogMissing, code: httpwire.CodeStoreUnavailable},
	{name: "ErrNewer", err: sqlitestore.ErrNewer, code: httpwire.CodeStoreUnavailable},
	{name: "ErrOlder", err: sqlitestore.ErrOlder, code: httpwire.CodeStoreUnavailable},
	{name: "ErrRule", err: sqlitestore.ErrRule, code: httpwire.CodeStoreUnavailable},
	{name: "ErrConfig", err: sqlitestore.ErrConfig, why: "the program names its files or parts wrongly, which is its developer's mistake"},
	{name: "ErrEdited", err: sqlitestore.ErrEdited, why: "a step was changed after a file went through it, which is the developer's mistake"},
	{name: "ErrWrongKey", err: sqlitestore.ErrWrongKey, why: "only a save of a secret meets it, and settingsapi answers it as one without a key"},
	{name: "ErrBehind", err: sqlitestore.ErrBehind, why: "only a command that reads the closed store meets it"},
	{name: "ErrExists", err: sqlitestore.ErrExists, why: "only a first start makes the files, and it answers no call"},
	{name: "ErrNested", err: sqlitestore.ErrNested, why: "a save inside a save is the handler's mistake"},
	{name: "ErrOther", err: sqlitestore.ErrOther, why: "only restoring a backup meets it, and the call that restores says it in its own words"},
	{name: "ErrForeign", err: sqlitestore.ErrForeign, why: "only restoring a backup meets it, and the call that restores says it in its own words"},
	{name: "ErrSilent", err: sqlitestore.ErrSilent, why: "only a backup's folder is silent, and the calls over backups say it in their own words"},
	{name: "ErrToday", err: sqlitestore.ErrToday, why: "only restoring a backup meets it, and the call that restores asks the person"},
	{name: "ErrNothingBefore", err: sqlitestore.ErrNothingBefore, why: "the app asks for the earlier states before it offers one"},
}
