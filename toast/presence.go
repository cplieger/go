package toast

import (
	"context"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/toast/internal/policy"
)

// A person's report limit is a page's times the clients they keep, so
// rotating client ids, which drops the oldest page with its report times,
// cannot pass what 16 honest pages could send.
const (
	maxClients          = 16
	reportsPerMin       = 10
	personReportsPerMin = reportsPerMin * maxClients
)

var clientID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// presence is every person's pages in memory; a restart forgets it, so
// everyone reads as away until their next report.
type presence struct {
	people   map[string][]*page     // account to its pages, least recently reported first
	reports  map[string][]time.Time // account to its latest reports, at most personReportsPerMin, oldest first
	returned map[string]bool        // accounts a report made looking since the last pass took them
	mu       sync.Mutex
}

// page is one client's presence and the times of its latest reports, for
// the rate limit.
type page struct {
	policy.Client
	id      string
	reports []time.Time // at most reportsPerMin, oldest first
}

// Report records one page's presence. It answers an errcode.FieldErrors on
// client for an id off [A-Za-z0-9_-]{1,64}, and *RateLimitError past 10
// reports per client or 160 per person per minute; a person keeps at most
// 16 clients, the least recently reported dropped. A report that makes the person looking
// wakes the delivery loop, which ends their away holds.
func (s *Service) Report(_ context.Context, p Principal, client string, visible, focused bool) error {
	switch {
	case client == "":
		return errcode.FieldErrors{{Path: "client", Code: errcode.FieldRequired}}
	case !clientID.MatchString(client):
		return errcode.FieldErrors{{Path: "client", Code: errcode.FieldMalformed}}
	}
	returned, err := s.presence.report(p.Account, client, visible && focused, s.clock.Now())
	if returned {
		s.signal()
	}
	return err
}

// report records one report and answers whether it made account looking.
func (pr *presence) report(account, client string, looking bool, now time.Time) (bool, error) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if pr.people == nil {
		pr.people, pr.reports, pr.returned = map[string][]*page{}, map[string][]time.Time{}, map[string]bool{}
	}
	if err := limited(pr.reports[account], personReportsPerMin, now); err != nil {
		return false, err
	}
	before := pr.lookingLocked(account, now)
	pages := pr.people[account]
	i := slices.IndexFunc(pages, func(pg *page) bool { return pg.id == client })
	pg := &page{id: client}
	if i >= 0 {
		pg = pages[i]
		if err := limited(pg.reports, reportsPerMin, now); err != nil {
			return false, err
		}
		pages = slices.Delete(pages, i, i+1)
	} else if len(pages) == maxClients {
		pages = pages[1:]
	}
	pg.reports = admitted(pg.reports, reportsPerMin, now)
	pr.reports[account] = admitted(pr.reports[account], personReportsPerMin, now)
	pg.At, pg.Looking = now, looking
	if looking {
		pg.LastLooking = now
	}
	pr.people[account] = append(pages, pg)
	if looking && !before {
		pr.returned[account] = true
		return true, nil
	}
	return false, nil
}

// limited answers *RateLimitError when reports, the latest at most n
// report times, already holds n within the minute before now.
func limited(reports []time.Time, n int, now time.Time) error {
	if len(reports) == n && now.Before(reports[0].Add(time.Minute)) {
		return &RateLimitError{RetryAfter: reports[0].Add(time.Minute).Sub(now)}
	}
	return nil
}

// admitted appends now to reports, keeping the latest n.
func admitted(reports []time.Time, n int, now time.Time) []time.Time {
	if len(reports) == n {
		reports = reports[1:]
	}
	return append(reports, now)
}

// looking reports whether account is looking at now, and its latest looking
// report.
func (s *Service) looking(account string, now time.Time) (bool, time.Time) {
	s.presence.mu.Lock()
	defer s.presence.mu.Unlock()
	return s.presence.lookingLocked(account, now), policy.LastLooking(s.presence.clients(account))
}

func (pr *presence) lookingLocked(account string, now time.Time) bool {
	return policy.Looking(pr.clients(account), now)
}

func (pr *presence) clients(account string) []policy.Client {
	clients := make([]policy.Client, 0, len(pr.people[account]))
	for _, pg := range pr.people[account] {
		clients = append(clients, pg.Client)
	}
	return clients
}

// takeReturned answers, and forgets, the accounts a report made looking.
func (pr *presence) takeReturned() []string {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	out := sortedKeys(pr.returned)
	clear(pr.returned)
	return out
}

// giveBack keeps accounts for the next pass, after a pass that failed.
func (pr *presence) giveBack(accounts []string) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	for _, a := range accounts {
		pr.returned[a] = true
	}
}
