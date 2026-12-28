package toast

import (
	"context"
	"maps"
	"time"

	"github.com/cplieger/go/toast/internal/store"
)

// View is one toast as a reader sees it, words rendered.
type View struct {
	RaisedAt time.Time
	Facts    map[string]any
	ID       string // 22 base64url characters
	Kind     string
	Title    string
	Body     string
	Action   string
	Route    string
	Fold     string // the fold or digest this member lists under, "" for none
	Subject  string // the rendered subject, at most 128 bytes
	// Condition is the subject when its kind's Sync tracks it, the id the
	// app's header status also gives as StatusCondition; "" otherwise.
	Condition string
	Rev       uint64 // the row's stamp at its last write the reader sees; rises, never consecutively
	Level     Level
	Tone      Tone // the kind's Tone, or its level's for a kind with none; never ToneDefault
	State     State
	// Push is the row's push state. A page lists a PushHeld toast and pops it
	// once its hold is over, which gives it a new Rev.
	Push PushState
	// Quiet is a subject its kind's Sync reopened soon after a close: it
	// lists and counts, and no page pops it.
	Quiet bool
}

// ListQuery selects a page of p's toasts.
type ListQuery struct {
	Cursor   string // toast's own opaque position; httpwire seals the wire cursor
	Lang     string
	Limit    int  // 1 to 100; 0 is 50, and a value past either end is that end
	OpenOnly bool // open toasts that stand on their own: a member a fold or digest shows lists only under it
}

// ListPage is one page and the count the badge and "For you" show.
type ListPage struct {
	Next      string
	Toasts    []View
	OpenTotal int // open toasts p passes that stand on their own, Critical and Important and Info
	Badge     int // of those, the Critical and Important ones
}

const (
	listDefault = 50
	listMax     = 100
)

// Get answers the toast id when it is p's and p passes its read check now;
// ErrNotFound otherwise, the same for every reason, and ErrStarting before
// Ready.
func (s *Service) Get(ctx context.Context, p Principal, id, lang string) (View, error) {
	if !s.Ready() {
		return View{}, ErrStarting
	}
	var v View
	err := s.read(ctx, func(tx *store.Tx) error {
		row, found, err := tx.Toast(id)
		if err != nil {
			return err
		}
		k, ok := s.readable(tx, p, &row)
		if !found || !ok {
			return ErrNotFound
		}
		r, err := s.reading(tx, p.Account, lang)
		if err != nil {
			return err
		}
		v, err = s.view(tx, &r, k, &row)
		return err
	})
	return v, err
}

// readable answers row's kind when the row is p's and p passes its read
// check now.
func (s *Service) readable(tx *store.Tx, p Principal, row *store.Toast) (*Kind, bool) {
	k, ok := s.kinds.byName[row.Kind]
	if !ok || row.Receiver != p.Account || p.Account == "" {
		return nil, false
	}
	return k, s.authorized(tx, p, row)
}

// authorized is row's read check for p now. The cap's fold counts only p's
// own rows and names none, so no app permission guards it.
func (s *Service) authorized(tx *store.Tx, p Principal, row *store.Toast) bool {
	return row.Kind == capKind || s.mayRead(tx, p, row.Kind, row.Subject)
}

// mayRead asks the app inside tx.
func (s *Service) mayRead(tx *store.Tx, p Principal, kind, subject string) bool {
	return s.cfg.Authorize(tx.Context(), tx.DB(), p, kind, subject)
}

// reading answers account's zone, the best table language for lang, and now.
func (s *Service) reading(tx *store.Tx, account, lang string) (reading, error) {
	who, err := s.person(tx, account)
	if err != nil {
		return reading{}, err
	}
	return reading{now: s.clock.Now(), loc: who.loc, lang: s.kinds.langs.best(lang)}, nil
}

func (s *Service) view(tx *store.Tx, r *reading, k *Kind, row *store.Toast) (View, error) {
	w := s.words(r, k, row)
	v := View{
		ID: row.ID, Kind: row.Kind, Level: k.Level, Tone: k.Level.tone(k.Tone), Facts: maps.Clone(row.Facts),
		Title: w.title, Body: w.body, Action: w.action, Route: row.Route, State: row.State,
		RaisedAt: row.RaisedAt, Rev: row.Rev, Fold: row.Fold, Subject: row.Subject, Push: row.Push.State,
		Quiet: row.Quiet,
	}
	if _, tracked, err := tx.Condition(row.Kind, row.Subject); err != nil {
		return View{}, err
	} else if tracked {
		v.Condition = row.Subject
	}
	return v, nil
}

// waiting reports a member that delivers only through its window fold or
// digest, which has not formed: it lists nowhere yet.
func (s *Service) waiting(k *Kind, row *store.Toast) bool { return s.waitingKind(k) && row.Fold == "" }

// List answers p's toasts that pass p's read check, newest first. A member
// lists only under its fold or digest, with View.Fold set, and a member that
// waits for its window fold or digest lists nowhere yet. It answers
// ErrStarting before Ready.
func (s *Service) List(ctx context.Context, p Principal, q ListQuery) (ListPage, error) {
	if !s.Ready() {
		return ListPage{}, ErrStarting
	}
	limit := min(max(q.Limit, 1), listMax)
	if q.Limit == 0 {
		limit = listDefault
	}
	var page ListPage
	err := s.read(ctx, func(tx *store.Tx) error {
		r, err := s.reading(tx, p.Account, q.Lang)
		if err != nil {
			return err
		}
		if page.OpenTotal, page.Badge, err = s.openCounts(tx, p); err != nil {
			return err
		}
		page.Toasts, page.Next, err = s.listPage(tx, &r, p, q, limit)
		return err
	})
	if err != nil {
		return ListPage{}, err
	}
	return page, nil
}

// listPage reads p's rows from q.Cursor until limit of them list or none
// is left; each read asks for no more than the page still needs, so the
// position it answers follows the last row the page took.
func (s *Service) listPage(tx *store.Tx, r *reading, p Principal, q ListQuery, limit int) ([]View, string, error) {
	views := []View{}
	from := q.Cursor
	for {
		rows, next, err := tx.ToastsOf(p.Account, store.Range{From: from, Limit: limit - len(views), OpenOnly: q.OpenOnly})
		if err != nil {
			return nil, "", err
		}
		if views, err = s.appendViews(tx, r, p, q.OpenOnly, rows, views); err != nil {
			return nil, "", err
		}
		if from = next; from == "" || len(views) == limit {
			return views, next, nil
		}
	}
}

// appendViews appends the rows that list for p to views: each p may read,
// not waiting for its fold, and with openOnly not listed under a fold.
func (s *Service) appendViews(tx *store.Tx, r *reading, p Principal, openOnly bool, rows []store.Toast, views []View) ([]View, error) {
	for i := range rows {
		row := &rows[i]
		k, ok := s.readable(tx, p, row)
		if !ok || s.waiting(k, row) || openOnly && row.Fold != "" {
			continue
		}
		v, err := s.view(tx, r, k, row)
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, nil
}

// openCounts counts p's open toasts that stand on their own and pass p's
// read check, and of those the Critical and Important ones.
func (s *Service) openCounts(tx *store.Tx, p Principal) (total, badge int, err error) {
	rows, err := tx.OpenOf(p.Account)
	if err != nil {
		return 0, 0, err
	}
	for i := range rows {
		row := &rows[i]
		k, ok := s.readable(tx, p, row)
		if !ok || row.Fold != "" || s.waiting(k, row) {
			continue
		}
		total++
		if k.Level != Info {
			badge++
		}
	}
	return total, badge, nil
}

// Dismiss closes the toast on every surface as dismissed. It is
// idempotent; an id that is not p's, or that p may not read now, answers
// ErrNotFound.
func (s *Service) Dismiss(ctx context.Context, p Principal, id string) error {
	return s.settle(ctx, p, id, Dismissed)
}

// MarkSeen closes the toast on every surface as seen, as Dismiss does.
func (s *Service) MarkSeen(ctx context.Context, p Principal, id string) error {
	return s.settle(ctx, p, id, Seen)
}

func (s *Service) settle(ctx context.Context, p Principal, id string, state State) error {
	return s.save(ctx, func(tx *store.Tx) error {
		row, found, err := tx.Toast(id)
		if err != nil {
			return err
		}
		if _, ok := s.readable(tx, p, &row); !found || !ok {
			return ErrNotFound
		}
		if row.State != Open {
			return nil
		}
		return s.endRow(tx, &row, state, 0)
	})
}
