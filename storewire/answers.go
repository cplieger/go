package storewire

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
)

// Part is the table of kept answers. It belongs into each file whose saves a
// Keyed call makes, since an answer is kept in the save of its effect and no
// save covers two files. It holds no secret, and it stays in a backup: an
// effect that is restored without its answer could run a second time.
func Part() sqlitestore.Part {
	return sqlitestore.Part{Name: "storewire", Steps: []sqlitestore.Step{{SQL: `
create table storewire_answers(
  call blob not null primary key check(length(call) = 32),
  expires_at integer not null,
  credential blob not null check(length(credential) = 32),
  request blob not null check(length(request) = 32),
  status integer not null,
  code text not null,
  run_id text not null,
  content_type text not null,
  etag text not null,
  location text not null,
  retry_after_ms integer not null,
  body blob not null
) strict;
create index storewire_answers_expires on storewire_answers(expires_at);`}}}
}

// due is how many answers whose time is over one new answer clears away, so
// they go without a schedule.
const due = 16

// errStands makes the save of a second run fail. httpwire then finds the
// answer of the first and sends that.
var errStands = errors.New("storewire: an answer stands under this Idempotency-Key already, so nothing was saved")

// errNotKept makes the save fail whose repeat would run a second time.
var errNotKept = errors.New("storewire: httpwire keeps no such answer, so nothing was saved: a refusal needs a code of the app's own that the call lists")

// Keep keeps the answer of the Keyed call that ctx belongs to, in tx, the save
// of its effect: what the handler will return, answer and refusal, as
// [httpwire.KeepAnswer] takes them. Call it once, last in the save, and return
// its error, so that the effect and its answer are saved together or not at
// all. A repeat of the call then gets this answer and runs nothing.
//
// Outside a Keyed call it does nothing, so a function of the app can be used by
// a job or a command as well. A refusal that changed nothing needs no Keep:
// httpwire keeps it by itself.
func Keep(ctx context.Context, tx *sqlitestore.Tx, answer any, refusal error) error {
	call, ok := httpwire.Idempotency(ctx)
	if !ok {
		return nil
	}
	a, kept, err := httpwire.KeepAnswer(ctx, answer, refusal)
	switch {
	case err != nil:
		return err
	case !kept:
		return errNotKept
	}
	return insert(ctx, tx, call.Key, &a)
}

func insert(ctx context.Context, tx *sqlitestore.Tx, k httpwire.IdempotencyKey, a *httpwire.KeptAnswer) error {
	now, sum := time.Now().UnixMilli(), k.Sum()
	_, err := tx.ExecContext(ctx, `delete from storewire_answers where call in
(select call from storewire_answers where expires_at <= ? order by expires_at limit ?)`, now, due)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `
insert into storewire_answers(call, expires_at, credential, request, status, code, run_id, content_type, etag, location, retry_after_ms, body)
values(?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12)
on conflict(call) do update set expires_at = ?2, credential = ?3, request = ?4, status = ?5, code = ?6, run_id = ?7,
  content_type = ?8, etag = ?9, location = ?10, retry_after_ms = ?11, body = ?12
where storewire_answers.expires_at <= ?13`,
		sum[:], a.Expires.UnixMilli(), a.Credential[:], a.Fingerprint[:], a.Status, string(a.Code), a.RunID,
		a.ContentType, a.ETag, a.Location, a.RetryAfter.Milliseconds(), append([]byte{}, a.Body...), now)
	if err != nil {
		return err
	}
	switch n, err := res.RowsAffected(); {
	case err != nil:
		return err
	case n == 0:
		return errStands
	}
	return nil
}

// Answers is the store of kept answers that [httpwire.WithIdempotency] takes.
// file gives the open file whose saves the call named row makes, so an app with
// one file answers that one every time. It is asked for each request, since an
// app may close its files and open them again, and it answers at once, without
// waiting for one. Its error means that the file is not open, and the call is
// answered store_unavailable and runs nothing.
func Answers(file func(row string) (*sqlitestore.DB, error)) httpwire.IdempotencyStore {
	return answers{file}
}

type answers struct {
	file func(row string) (*sqlitestore.DB, error)
}

// Load answers the call's kept answer until its time is over.
func (s answers) Load(ctx context.Context, k httpwire.IdempotencyKey) (a httpwire.KeptAnswer, found bool, err error) {
	db, err := s.file(k.Row)
	if err != nil {
		return httpwire.KeptAnswer{}, false, err
	}
	err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		a, found, err = load(ctx, tx, k)
		return err
	})
	if err != nil {
		return httpwire.KeptAnswer{}, false, err
	}
	return a, found, nil
}

// Confirm looks after the run what the file holds for it, in the turn of a
// save, so that no save of the run is still on its way. Where nothing stands
// and insert is set it keeps a.
func (s answers) Confirm(ctx context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, add bool) (got httpwire.KeptAnswer, found bool, err error) {
	db, err := s.file(k.Row)
	if err != nil {
		return httpwire.KeptAnswer{}, false, err
	}
	err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		got, found, err = load(ctx, tx, k)
		if err == nil && !found && add {
			err = insert(ctx, tx, k, &a)
			if err == nil {
				got, found, err = load(ctx, tx, k)
			}
		}
		return err
	})
	if err != nil {
		return httpwire.KeptAnswer{}, false, err
	}
	return got, found, nil
}

func load(ctx context.Context, q sqlitestore.Queryer, k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	sum := k.Sum()
	return sqlitestore.One(ctx, q, func(r *sql.Rows) (a httpwire.KeptAnswer, err error) {
		var expires, retryAfter int64
		var credential, request []byte
		var code string
		err = r.Scan(&expires, &credential, &request, &a.Status, &code, &a.RunID, &a.ContentType, &a.ETag, &a.Location, &retryAfter, &a.Body)
		copy(a.Credential[:], credential)
		copy(a.Fingerprint[:], request)
		a.Expires, a.RetryAfter, a.Code = time.UnixMilli(expires), time.Duration(retryAfter)*time.Millisecond, errcode.Code(code)
		return a, err
	}, `select expires_at, credential, request, status, code, run_id, content_type, etag, location, retry_after_ms, body
from storewire_answers where call = ? and expires_at > ?`, sum[:], time.Now().UnixMilli())
}
