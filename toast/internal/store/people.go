package store

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cplieger/go/sealed/v2"
)

func scanPreferences(r *sql.Rows) (p Preferences, err error) {
	var custom *string
	if err := r.Scan(&p.Account, &p.Preset, &custom, &p.TZ, &p.Revision); err != nil || custom == nil {
		return p, err
	}
	return p, asJSON{&p.Custom}.Scan(*custom)
}

// Preferences is what a person has set.
func (t *Tx) Preferences(account string) (Preferences, bool, error) {
	return one(t, scanPreferences, "select account, preset, custom, zone, revision from toast_choices where account = ?", account)
}

// PutPreferences writes what a person has set.
func (t *Tx) PutPreferences(p *Preferences) error {
	var custom any
	if p.Custom != nil {
		s, err := toJSON(p.Custom)
		if err != nil {
			return err
		}
		custom = s
	}
	_, err := t.exec(`insert into toast_choices(account, preset, custom, zone, revision) values(?, ?, ?, ?, ?)
		on conflict(account) do update set preset = excluded.preset, custom = excluded.custom, zone = excluded.zone,
			revision = excluded.revision`, p.Account, p.Preset, custom, p.TZ, p.Revision)
	return err
}

func scanInstallation(r *sql.Rows) (in Installation, err error) {
	var proof []byte
	if err := r.Scan(&in.ID, &in.Account, &in.Epoch, &proof, moment{&in.CreatedAt}, moment{&in.EndedAt}, moment{&in.StoppedAt}); err != nil {
		return in, err
	}
	if len(proof) != len(in.ProofHash) {
		return in, errors.New("toast: a stored proof has another length")
	}
	in.ProofHash = [32]byte(proof)
	return in, nil
}

// Installation reads one device's enrolment.
func (t *Tx) Installation(id string) (Installation, bool, error) {
	return one(t, scanInstallation, "select id, account, epoch, proof, created_at, ended_at, stopped_at from toast_devices where id = ?", id)
}

// PutInstallation writes a device's enrolment.
func (t *Tx) PutInstallation(in *Installation) error {
	_, err := t.exec(`insert into toast_devices(id, account, epoch, proof, created_at, ended_at, stopped_at) values(?, ?, ?, ?, ?, ?, ?)
		on conflict(id) do update set ended_at = excluded.ended_at, stopped_at = excluded.stopped_at`,
		in.ID, in.Account, in.Epoch, in.ProofHash[:], in.CreatedAt.UnixMilli(), orNull(in.EndedAt), orNull(in.StoppedAt))
	return err
}

// DeleteInstallation deletes a device's enrolment with its subscriptions.
func (t *Tx) DeleteInstallation(id string) error {
	_, err := t.exec("delete from toast_devices where id = ?", id)
	return err
}

// EndEmptyInstallation ends installation id once it has no live grant.
func (t *Tx) EndEmptyInstallation(id string) error {
	_, err := t.exec(`update toast_devices set ended_at = ?1 where id = ?2 and ended_at is null
		and not exists(select 1 from toast_browsers where device = ?2 and end_seq = 0)`, t.now().UnixMilli(), id)
	return err
}

// Keys are a browser's push address and its two keys.
type Keys struct {
	Endpoint string
	P256dh   string // base64url of the 65-byte point
	Auth     string // base64url of the 16-byte secret
}

// sealedKeys are Keys as they are stored, with the hash that finds them.
type sealedKeys struct {
	hash                   []byte
	endpoint, p256dh, auth string
}

// The purposes a browser's address and keys are sealed under.
const (
	purposeEndpoint sealed.Purpose = "toast/endpoint"
	purposeP256dh   sealed.Purpose = "toast/p256dh"
	purposeAuth     sealed.Purpose = "toast/auth"
)

func hashOf(endpoint string) []byte {
	sum := sha256.Sum256([]byte(endpoint))
	return sum[:]
}

// Seal puts keys into the subscription, for PutSubscription.
func (s *Subscription) Seal(with *sealed.Sealer, keys Keys) error {
	out := sealedKeys{hash: hashOf(keys.Endpoint)}
	for _, one := range []struct {
		purpose sealed.Purpose
		plain   string
		to      *string
	}{
		{purposeEndpoint, keys.Endpoint, &out.endpoint},
		{purposeP256dh, keys.P256dh, &out.p256dh},
		{purposeAuth, keys.Auth, &out.auth},
	} {
		v, err := with.SealAtRest(one.purpose, []byte(one.plain))
		if err != nil {
			return fmt.Errorf("toast: seal a subscription: %w", err)
		}
		*one.to = v
	}
	s.sealed = out
	return nil
}

// Open answers the subscription's keys. It is asked only where they are sent
// to or compared, so a key file that was replaced fails no raise.
func (s *Subscription) Open(with *sealed.Sealer) (Keys, error) {
	keys, _, err := s.sealed.open(with)
	return keys, err
}

func (k *sealedKeys) open(with *sealed.Sealer) (keys Keys, current bool, err error) {
	current = true
	for _, one := range []struct {
		purpose sealed.Purpose
		value   string
		to      *string
	}{
		{purposeEndpoint, k.endpoint, &keys.Endpoint},
		{purposeP256dh, k.p256dh, &keys.P256dh},
		{purposeAuth, k.auth, &keys.Auth},
	} {
		plain, isCurrent, err := with.OpenAtRest(one.purpose, one.value)
		if err != nil {
			return Keys{}, false, fmt.Errorf("toast: open a subscription: %w", err)
		}
		*one.to, current = string(plain), current && isCurrent
	}
	return keys, current, nil
}

const subscriptionColumns = `id, account, device, epoch, key_id, binding, endpoint_hash, endpoint_sealed, p256dh_sealed, auth_sealed,
	push_host, origin, lang, renewed_by, name, private, created_at, renewed_at, expires_at, last_ok_at, last_push_at,
	created_seq, end_seq`

func scanSubscription(r *sql.Rows) (s Subscription, err error) {
	err = r.Scan(&s.ID, &s.Account, &s.Installation, &s.Epoch, &s.KeyID, &s.Binding, &s.sealed.hash, &s.sealed.endpoint,
		&s.sealed.p256dh, &s.sealed.auth, &s.PushHost, &s.Origin, &s.Lang, &s.RenewedBy, &s.Device, &s.Private,
		moment{&s.CreatedAt}, moment{&s.RenewedAt}, moment{&s.ExpiresAt}, moment{&s.LastOKAt}, moment{&s.LastPushAt},
		&s.CreatedSeq, &s.EndSeq)
	return s, err
}

// Subscription reads one subscription.
func (t *Tx) Subscription(id string) (Subscription, bool, error) {
	return one(t, scanSubscription, "select "+subscriptionColumns+" from toast_browsers where id = ?", id)
}

// SubscriptionAt is the subscription at a push address.
func (t *Tx) SubscriptionAt(endpoint string) (Subscription, bool, error) {
	return one(t, scanSubscription, "select "+subscriptionColumns+" from toast_browsers where endpoint_hash = ?", hashOf(endpoint))
}

// SubscriptionsOf are an account's subscriptions, ended grants among them.
func (t *Tx) SubscriptionsOf(account string) ([]Subscription, error) {
	return all(t, scanSubscription, "select "+subscriptionColumns+" from toast_browsers where account = ? order by id", account)
}

// SubscriptionCount is how many subscriptions there are.
func (t *Tx) SubscriptionCount() (int64, error) {
	n, _, err := one(t, number, "select count(*) from toast_browsers")
	return n, err
}

// PutSubscription writes a subscription, whose keys Seal has put into it.
func (t *Tx) PutSubscription(s *Subscription) error {
	_, err := t.exec(`insert into toast_browsers(id, account, device, epoch, key_id, binding, endpoint_hash, endpoint_sealed, p256dh_sealed,
			auth_sealed, push_host, origin, lang, renewed_by, name, private, created_at, renewed_at, expires_at, last_ok_at,
			last_push_at, created_seq, end_seq)
		values(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		on conflict(id) do update set device = excluded.device, epoch = excluded.epoch, key_id = excluded.key_id,
			binding = excluded.binding, endpoint_hash = excluded.endpoint_hash, endpoint_sealed = excluded.endpoint_sealed,
			p256dh_sealed = excluded.p256dh_sealed, auth_sealed = excluded.auth_sealed, push_host = excluded.push_host,
			origin = excluded.origin, lang = excluded.lang, renewed_by = excluded.renewed_by, name = excluded.name,
			private = excluded.private, renewed_at = excluded.renewed_at, expires_at = excluded.expires_at,
			last_ok_at = excluded.last_ok_at, last_push_at = excluded.last_push_at, created_seq = excluded.created_seq,
			end_seq = excluded.end_seq`,
		s.ID, s.Account, s.Installation, s.Epoch, s.KeyID, s.Binding, s.sealed.hash, s.sealed.endpoint, s.sealed.p256dh,
		s.sealed.auth, s.PushHost, s.Origin, s.Lang, s.RenewedBy, s.Device, s.Private, s.CreatedAt.UnixMilli(),
		s.RenewedAt.UnixMilli(), orNull(s.ExpiresAt), orNull(s.LastOKAt), orNull(s.LastPushAt), s.CreatedSeq, s.EndSeq)
	return err
}

// DeleteSubscription deletes a subscription with its deliveries.
func (t *Tx) DeleteSubscription(id string) error {
	_, err := t.exec("delete from toast_browsers where id = ?", id)
	return err
}

// DeleteSubscriptions deletes every subscription, ends the devices they were
// on, and answers how many there were.
func (t *Tx) DeleteSubscriptions() (int, error) {
	n, err := t.exec("delete from toast_browsers")
	if err != nil {
		return 0, err
	}
	return n, t.endEmptyInstallations()
}

// DeleteUnopenable deletes every subscription whose keys no longer open, as
// after the key file was replaced, ends the devices left without one, and
// answers how many there were.
func (t *Tx) DeleteUnopenable(with *sealed.Sealer) (int, error) {
	rows, err := all(t, scanSubscription, "select "+subscriptionColumns+" from toast_browsers")
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range rows {
		if _, err := rows[i].Open(with); !errors.Is(err, sealed.ErrInvalid) {
			if err != nil {
				return 0, err
			}
			continue
		}
		if err := t.DeleteSubscription(rows[i].ID); err != nil {
			return 0, err
		}
		n++
	}
	if n == 0 {
		return 0, nil
	}
	return n, t.endEmptyInstallations()
}

func (t *Tx) endEmptyInstallations() error {
	_, err := t.exec(`update toast_devices set ended_at = ? where ended_at is null
		and not exists(select 1 from toast_browsers b where b.device = toast_devices.id)`, t.now().UnixMilli())
	return err
}

// Forget marks a deleted account, whose data goes once nothing is owed to it.
func (t *Tx) Forget(account string) error {
	t.work = true
	_, err := t.exec("insert into toast_gone(account) values(?) on conflict do nothing", account)
	return err
}

// Forgettable are the marked accounts that no locked delivery within its TTL is
// owed to.
func (t *Tx) Forgettable(now time.Time) ([]string, error) {
	return all(t, text, `select g.account from toast_gone g where not exists(
		select 1 from toast_sends s join toast_messages m on m.id = s.message
		where s.state = 1 and s.locked = 1 and m.account = g.account and (m.expires_at is null or m.expires_at > ?))
		order by g.account`, now.UnixMilli())
}

// piece is how many rows one save deletes.
const piece = 1000

// DeleteAccount deletes a piece of everything an account has, and answers
// whether that was the last one. Its mark goes with the last.
func (t *Tx) DeleteAccount(account string) (done bool, err error) {
	n, err := t.exec("delete from toast_messages where id in (select id from toast_messages where account = ? limit ?)", account, piece)
	if err != nil || n == piece {
		return false, err
	}
	for _, statement := range []string{
		"delete from toast_batches where account = ?",
		"delete from toast_devices where account = ?",
		"delete from toast_choices where account = ?",
		"delete from toast_gone where account = ?",
	} {
		if _, err := t.exec(statement, account); err != nil {
			return false, err
		}
	}
	return true, nil
}

// DeletePeople deletes everything but the log's place and the key.
func (t *Tx) DeletePeople() error {
	for _, statement := range []string{
		"delete from toast_messages",
		"delete from toast_batches",
		"delete from toast_conditions",
		"delete from toast_devices",
		"delete from toast_choices",
		"delete from toast_gone",
	} {
		if _, err := t.exec(statement); err != nil {
			return err
		}
	}
	return nil
}

// How long what is over stays.
const (
	keepClosed  = 30 * 24 * time.Hour
	keepCleared = 30 * 24 * time.Hour
	keepEnded   = 30 * 24 * time.Hour
)

// Age deletes a piece of what is over for long enough, and answers whether
// there may be more: toasts and devices 30 days after their end, conditions 30
// days after they cleared, and windows no toast is in.
func (t *Tx) Age() (more bool, err error) {
	now := t.now()
	for _, one := range []struct {
		statement string
		before    time.Time
	}{
		{"delete from toast_messages where id in (select id from toast_messages where state <> 1 and closed_at <= ? limit ?)", now.Add(-keepClosed)},
		{"delete from toast_devices where id in (select id from toast_devices where ended_at is not null and ended_at <= ? limit ?)", now.Add(-keepEnded)},
		{`delete from toast_conditions where (kind, subject) in (select kind, subject from toast_conditions
			where present = 0 and cleared_at <= ? limit ?)`, now.Add(-keepCleared)},
		{`delete from toast_batches where id in (select b.id from toast_batches b
			where b.start_at <= ? and not exists(select 1 from toast_messages m where m.batch = b.id) limit ?)`, now.Add(-keepClosed)},
	} {
		n, err := t.exec(one.statement, one.before.UnixMilli(), piece)
		if err != nil {
			return false, err
		}
		more = more || n == piece
	}
	return more, nil
}

// ServerKey is the stored key pair.
func (t *Tx) ServerKey() (ServerKey, bool, error) {
	return one(t, func(r *sql.Rows) (k ServerKey, err error) {
		err = r.Scan(&k.KeyID, &k.Epoch, &k.Public, &k.Private, moment{&k.CreatedAt})
		return k, err
	}, "select key_id, epoch, public, private_sealed, created_at from toast_key")
}

// PutServerKey writes the key pair in place of the stored one.
func (t *Tx) PutServerKey(k *ServerKey) error {
	_, err := t.exec(`insert into toast_key(one, key_id, epoch, public, private_sealed, created_at) values(1, ?, ?, ?, ?, ?)
		on conflict(one) do update set key_id = excluded.key_id, epoch = excluded.epoch, public = excluded.public,
			private_sealed = excluded.private_sealed, created_at = excluded.created_at`,
		k.KeyID, k.Epoch, k.Public, k.Private, k.CreatedAt.UnixMilli())
	return err
}

// Cursor is the place in the security log; found is false after a first start
// and a restore.
func (t *Tx) Cursor() (Cursor, bool, error) {
	return one(t, func(r *sql.Rows) (c Cursor, err error) {
		err = r.Scan(&c.Seq, &c.Epoch)
		return c, err
	},
		"select seq, epoch from toast_log")
}

// PutCursor writes the place in the security log. Deliveries may have waited
// for it.
func (t *Tx) PutCursor(c Cursor) error {
	t.work = true
	_, err := t.exec(`insert into toast_log(one, seq, epoch) values(1, ?, ?)
		on conflict(one) do update set seq = excluded.seq, epoch = excluded.epoch`, c.Seq, c.Epoch)
	return err
}

// Reseal counts the subscriptions whose keys the sealer's previous key sealed,
// and with write seals them again. It names those that no key opens.
func (t *Tx) Reseal(with *sealed.Sealer, write bool) (stale int, lost []string, err error) {
	rows, err := all(t, scanSubscription, "select "+subscriptionColumns+" from toast_browsers")
	if err != nil {
		return 0, nil, err
	}
	for i := range rows {
		keys, current, err := rows[i].sealed.open(with)
		switch {
		case errors.Is(err, sealed.ErrInvalid):
			lost = append(lost, "toast subscription "+rows[i].ID)
			continue
		case err != nil:
			return 0, nil, err
		case current:
			continue
		}
		stale++
		if !write {
			continue
		}
		if err := rows[i].Seal(with, keys); err != nil {
			return 0, nil, err
		}
		if err := t.PutSubscription(&rows[i]); err != nil {
			return 0, nil, err
		}
	}
	return stale, lost, nil
}
