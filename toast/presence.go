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

const (
	maxClients    = 16
	reportsPerMin = 10
)

var clientID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// presence is every person's pages in memory; a restart forgets it, so
// everyone reads as away until their next report.
type presence struct {
	people map[string][]*page // account to its pages, least recently reported first
	mu     sync.Mutex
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
// reports per client per minute; a person keeps at most 16 clients, the
// least recently reported dropped.
func (s *Service) Report(_ context.Context, p Principal, client string, visible, focused bool) error {
	switch {
	case client == "":
		return errcode.FieldErrors{{Path: "client", Code: errcode.FieldRequired}}
	case !clientID.MatchString(client):
		return errcode.FieldErrors{{Path: "client", Code: errcode.FieldMalformed}}
	}
	now := s.clock.Now()
	s.presence.mu.Lock()
	defer s.presence.mu.Unlock()
	if s.presence.people == nil {
		s.presence.people = map[string][]*page{}
	}
	pages := s.presence.people[p.Account]
	i := slices.IndexFunc(pages, func(pg *page) bool { return pg.id == client })
	pg := &page{id: client}
	if i >= 0 {
		pg = pages[i]
		if len(pg.reports) == reportsPerMin && now.Before(pg.reports[0].Add(time.Minute)) {
			return &RateLimitError{RetryAfter: pg.reports[0].Add(time.Minute).Sub(now)}
		}
		pages = slices.Delete(pages, i, i+1)
	} else if len(pages) == maxClients {
		pages = pages[1:]
	}
	if len(pg.reports) == reportsPerMin {
		pg.reports = pg.reports[1:]
	}
	pg.reports = append(pg.reports, now)
	pg.At, pg.Looking = now, visible && focused
	if pg.Looking {
		pg.LastLooking = now
	}
	s.presence.people[p.Account] = append(pages, pg)
	return nil
}

// looking reports whether account is looking at now, and its latest looking
// report.
func (s *Service) looking(account string, now time.Time) (bool, time.Time) {
	s.presence.mu.Lock()
	defer s.presence.mu.Unlock()
	clients := make([]policy.Client, 0, len(s.presence.people[account]))
	for _, pg := range s.presence.people[account] {
		clients = append(clients, pg.Client)
	}
	return policy.Looking(clients, now), policy.LastLooking(clients)
}
