package store

import (
	"context"

	"github.com/cplieger/go/sqlitestore"
)

// The kinds of data a save says it changed.
const (
	// KindMessages: an account's toasts, with the accounts as keys. Pages
	// read again.
	KindMessages = "toast.messages"
	// KindSends: the delivery loop may have work.
	KindSends = "toast.sends"
)

// Part is toast's tables in an app's file.
func Part() sqlitestore.Part {
	return sqlitestore.Part{
		Name:  "toast",
		Steps: []sqlitestore.Step{{SQL: tables}},
		// A restore must ring nobody for yesterday and revive no browser that was
		// shut out. Only what a person has set is theirs to keep.
		NoBackup: []string{
			"toast_messages", "toast_sends", "toast_conditions", "toast_batches", "toast_seen_values",
			"toast_devices", "toast_browsers", "toast_key", "toast_log", "toast_stamp", "toast_gone",
		},
		Secret: []string{
			"toast_browsers.endpoint_sealed", "toast_browsers.p256dh_sealed", "toast_browsers.auth_sealed",
			"toast_key.private_sealed",
		},
		Restored: keepStamp,
		WentBack: wentBack,
	}
}

// keepStamp takes over the last Rev of the file of today, which a clock that
// was put back would not reach: a browser takes a lower one for old news.
func keepStamp(ctx context.Context, today, tx *sqlitestore.Tx) error {
	if today == nil {
		return nil
	}
	n, found, err := sqlitestore.One(ctx, today, number, "select n from toast_stamp")
	if err != nil || !found {
		return err
	}
	_, err = tx.ExecContext(ctx, `insert into toast_stamp(one, n) values(1, ?)
		on conflict(one) do update set n = max(n, excluded.n)`, n)
	return err
}

// wentBack ends every grant of the older file: some may have been ended since,
// and the log has to be read again before anything is sent.
func wentBack(ctx context.Context, today, tx *sqlitestore.Tx) error {
	if err := keepStamp(ctx, today, tx); err != nil {
		return err
	}
	for _, statement := range []string{
		"delete from toast_devices",
		"delete from toast_key",
		"delete from toast_log",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// tables is the first step. Times are milliseconds in UTC. A reference is
// looked at when the save ends where the engine writes its row first. The
// states and causes are the numbers in rows.go.
const tables = `
create table toast_messages(
  id text not null primary key,
  account text not null,
  kind text not null,
  subject text not null,
  route text not null,
  facts text not null,
  raised_at int not null,
  updated_at int not null,
  closed_at int,
  expires_at int,
  state int not null check(state between 1 and 5),
  cause int not null check(cause between 0 and 5),
  push int not null check(push between 1 and 6),
  push_at int,
  fold text references toast_messages(id) on delete set null deferrable initially deferred,
  batch text references toast_batches(id) on delete set null deferrable initially deferred,
  devices int not null check(devices between 0 and 2),
  grants text not null,
  seq int not null,
  rev int not null,
  locked int not null,
  quiet int not null,
  check((state = 1) = (closed_at is null))
) strict;
create unique index toast_open on toast_messages(account, subject) where state = 1;
create index toast_newest on toast_messages(account, raised_at desc, id desc);
create index toast_subject on toast_messages(subject, account, raised_at desc, rev desc);
create index toast_open_subject on toast_messages(subject, account) where state = 1;
create index toast_undecided on toast_messages(rev) where state = 1 and push = 1;
create index toast_waiting on toast_messages(push_at) where state = 1 and push in (3, 6);
create index toast_capped on toast_messages(push_at) where state = 1 and push = 5;
create index toast_ends on toast_messages(expires_at) where state = 1 and expires_at is not null;
create index toast_old on toast_messages(closed_at) where state <> 1;
create index toast_closed_of on toast_messages(account, closed_at) where state <> 1;
create index toast_in_batch on toast_messages(batch) where batch is not null;
create index toast_in_fold on toast_messages(fold) where fold is not null;

create table toast_sends(
  message text not null references toast_messages(id) on delete cascade deferrable initially deferred,
  browser text not null references toast_browsers(id) on delete cascade,
  state int not null check(state between 1 and 4),
  attempts int not null,
  next_at int not null,
  first_at int,
  settled_at int,
  has_at int,
  turn int not null,
  locked int not null,
  primary key(message, browser)
) strict, without rowid;
create index toast_due on toast_sends(next_at) where state = 1;
create index toast_owed on toast_sends(message) where state = 1 and locked = 1;
create index toast_sends_of_browser on toast_sends(browser);

create table toast_conditions(
  kind text not null,
  subject text not null,
  present int not null,
  since_at int not null,
  cleared_at int,
  material text not null,
  primary key(kind, subject)
) strict, without rowid;
create index toast_condition_gone on toast_conditions(cleared_at) where present = 0;

create table toast_batches(
  id text not null primary key,
  account text not null,
  kind text not null,
  by_value text not null,
  label text not null,
  start_at int not null,
  end_at int,
  last_at int,
  delivered_at int,
  counts text not null,
  named text not null,
  members int not null,
  open int not null,
  different int not null,
  settled int not null,
  message text references toast_messages(id) on delete set null deferrable initially deferred
) strict;
create index toast_batch_newest on toast_batches(account, kind, by_value, start_at desc);
create index toast_batch_due on toast_batches(end_at) where settled = 0 and end_at is not null;
create index toast_batch_kind on toast_batches(kind, delivered_at);
create index toast_batch_of on toast_batches(message) where message is not null;

create table toast_seen_values(
  batch text not null references toast_batches(id) on delete cascade deferrable initially deferred,
  hash blob not null,
  primary key(batch, hash)
) strict, without rowid;

create table toast_choices(
  account text not null primary key,
  preset text not null,
  custom text,
  zone text not null,
  revision text not null
) strict, without rowid;

create table toast_devices(
  id text not null primary key,
  account text not null,
  epoch text not null,
  proof blob not null,
  created_at int not null,
  ended_at int,
  stopped_at int
) strict, without rowid;
create index toast_devices_of on toast_devices(account);
create index toast_devices_ended on toast_devices(ended_at) where ended_at is not null;

create table toast_browsers(
  id text not null primary key,
  account text not null,
  device text not null references toast_devices(id) on delete cascade,
  epoch text not null,
  key_id text not null,
  binding text not null,
  endpoint_hash blob not null unique,
  endpoint_sealed text,
  p256dh_sealed text,
  auth_sealed text,
  push_host text not null,
  origin text not null,
  lang text not null,
  renewed_by text not null,
  name text not null,
  private int not null,
  created_at int not null,
  renewed_at int not null,
  expires_at int,
  last_ok_at int,
  last_push_at int,
  created_seq int not null,
  end_seq int not null
) strict;
create index toast_browsers_of on toast_browsers(account);
create index toast_browsers_on on toast_browsers(device);

create table toast_key(
  one int not null primary key check(one = 1),
  key_id text not null,
  epoch text not null,
  public blob not null,
  private_sealed text,
  created_at int not null
) strict;
create table toast_log(one int not null primary key check(one = 1), seq int not null, epoch text not null) strict;
create table toast_stamp(one int not null primary key check(one = 1), n int not null) strict;
create table toast_gone(account text not null primary key) strict, without rowid;
`
