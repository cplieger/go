package backupapi

import (
	"net/http"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
)

// The codes of these calls, beside httpwire's own and those of the store. All
// say that nothing was done.
const (
	// CodeRunning: a backup is being made, or one is about to be brought back.
	CodeRunning errcode.Code = "backup_running"
	// CodeRecent: an API key made one a moment ago.
	CodeRecent errcode.Code = "backup_recent"
	// CodeUnknown: there is no such backup, attempt or earlier state.
	CodeUnknown errcode.Code = "backup_unknown"
	// CodeFolderGone: the folder is not there, or does not answer.
	CodeFolderGone errcode.Code = "backup_folder_gone"
	// CodeFolderClosed: the app cannot write into the folder.
	CodeFolderClosed errcode.Code = "backup_folder_closed"
	// CodeNewer, CodeOlder, CodeDamaged, CodeOtherApp and CodeNoAccess: this version
	// cannot take it, or may not read it, as the list says already.
	CodeNewer    errcode.Code = "backup_newer"
	CodeOlder    errcode.Code = "backup_older"
	CodeDamaged  errcode.Code = "backup_damaged"
	CodeOtherApp errcode.Code = "backup_other_app"
	CodeNoAccess errcode.Code = "backup_no_access"
	// CodeNotAgreed: a person has to agree to something first, which the refusal's
	// reason names.
	CodeNotAgreed errcode.Code = "backup_not_agreed"
	// CodeKeyFileGone: the app has its key in memory alone, and the restart for a restore
	// or a way back would lose it.
	CodeKeyFileGone errcode.Code = "backup_key_file_gone"
)

// codeSpecs are the codes [Calls.Adapter] brings into the table.
func codeSpecs() map[errcode.Code]httpwire.Spec {
	conflict := func(remediation string) httpwire.Spec {
		return httpwire.Spec{Status: http.StatusConflict, NoEffect: true, Remediation: remediation}
	}
	return map[errcode.Code]httpwire.Spec{
		CodeRunning:      conflict("Wait until it is done. The state of the backups says when."),
		CodeRecent:       {Status: http.StatusTooManyRequests, NoEffect: true, RetryAfter: keyWaits, Remediation: "Use the backup that was made a moment ago, or wait for the time that is given."},
		CodeUnknown:      {Status: http.StatusNotFound, NoEffect: true, Remediation: "Read the list and the state of the backups again."},
		CodeFolderGone:   conflict("Mount the folder for the backups again, or choose another one."),
		CodeFolderClosed: conflict("Let the app write into this folder, or choose another one."),
		CodeNewer:        conflict("Update the app to the version that made this backup, or choose another one."),
		CodeOlder:        conflict("Only the version from before the update goes back to this state. Install it, and use the command on the server."),
		CodeDamaged:      conflict("Choose another backup. This one cannot be read."),
		CodeOtherApp:     conflict("Choose a backup that this app has made."),
		CodeNoAccess:     conflict("Only if you are sure that this server made it, give it to the user the app runs as, on the machine whose disk it is on. Else leave it alone: it can belong to another server that uses this folder."),
		CodeKeyFileGone:  conflict("Put the key file back first. A restart now would lose the key that the app still has."),
		CodeNotAgreed:    conflict("Ask the person about what the reason names, and send in agreed what the asks of this backup have for it."),
	}
}

// Owner answers the errors of [backup], for the Owners of a call of the app's own
// that makes a backup or asks for one back.
func Owner() *httpwire.Owner {
	o := &httpwire.Owner{Name: "backup", Sentinels: map[string]error{}, Outside: map[string]string{
		"ErrNotKept": "the attempt says it, since a run finds it out",
		"ErrConfig":  "the program describes its backups wrongly, which is its developer's mistake",
	}}
	for _, e := range []struct {
		name string
		err  error
		code errcode.Code
	}{
		{"ErrRunning", backup.ErrRunning, CodeRunning},
		{"ErrAsked", backup.ErrAsked, CodeRunning},
		{"ErrFolderGone", backup.ErrFolderGone, CodeFolderGone},
		{"ErrNotOurs", backup.ErrNotOurs, CodeUnknown},
		{"ErrNoAccess", backup.ErrNoAccess, CodeNoAccess},
		{"ErrKeyGone", backup.ErrKeyGone, CodeKeyFileGone},
		{"ErrNotKept", backup.ErrNotKept, ""},
		{"ErrConfig", backup.ErrConfig, ""},
		// What the store says of a backup or an earlier state, not of the app's own file.
		{"ErrSilent", sqlitestore.ErrSilent, CodeFolderGone},
		{"ErrNothingBefore", sqlitestore.ErrNothingBefore, CodeUnknown},
		{"ErrNewer", sqlitestore.ErrNewer, CodeNewer},
		{"ErrOlder", sqlitestore.ErrOlder, CodeOlder},
		{"ErrDamaged", sqlitestore.ErrDamaged, CodeDamaged},
		{"ErrOther", sqlitestore.ErrOther, CodeOtherApp},
	} {
		o.Sentinels[e.name] = e.err
		if e.code != "" {
			o.Codes = append(o.Codes, httpwire.OwnerCode{Err: e.err, Code: e.code})
		}
	}
	return o
}
