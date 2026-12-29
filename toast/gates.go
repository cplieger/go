package toast

import (
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/webpush"
)

// gates is one callgate gate per push host, built at its first send, and
// each host's refusal state.
type gates struct {
	byHost  map[string]*callgate.Binding
	refusal map[string]time.Time // push host to when it started refusing
	mu      sync.Mutex
}

// throttled is a push host's throttle answer with a Retry-After, which
// holds its gate.
type throttled struct {
	retryAfter time.Duration
	status     int
}

func (e *throttled) Error() string { return "toast: push host throttled: " + strconv.Itoa(e.status) }

// errAnswered is every other answer, which teaches the gate nothing.
var errAnswered = errors.New("toast: push host answered")

// errPushHost is a push host ParseDestinations refuses as a destination;
// the delivery retries within its budget, then expires.
var errPushHost = errors.New("toast: the push host is no https destination")

// classify holds a gate only for a throttle answer with its Retry-After;
// every other answer and error is a plain one, so no transport failure or
// refusal cools the host.
func classify(err error) callgate.Answer {
	if t, ok := errors.AsType[*throttled](err); ok {
		return callgate.Answer{Kind: callgate.Limited, RetryAfter: t.retryAfter, Status: t.status}
	}
	return callgate.Answer{Kind: callgate.OK}
}

// gate answers host's binding, built on first use over the zero credential:
// the VAPID key signs every send, and no push answer refuses it.
func (s *Service) gate(ctx context.Context, host string) (*callgate.Binding, error) {
	s.gates.mu.Lock()
	defer s.gates.mu.Unlock()
	if b, ok := s.gates.byHost[host]; ok {
		return b, nil
	}
	dests, refused := callgate.ParseDestinations([]string{"https://" + host + "/"})
	if refused != nil {
		return nil, errPushHost
	}
	g, err := callgate.New(callgate.Config{
		Service:      gateName(host),
		Destinations: dests,
		Classify:     classify,
		Disables:     &memDisables{},
		Logger:       s.cfg.Logger,
	})
	if err != nil {
		return nil, err
	}
	if s.gates.byHost == nil {
		s.gates.byHost, s.gates.refusal = map[string]*callgate.Binding{}, map[string]time.Time{}
	}
	b := g.Bind(ctx, masked.Secret{})
	s.gates.byHost[host] = b
	return b, nil
}

// gateName is host in callgate's code grammar.
func gateName(host string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, host)
}

// refusing logs the start of host's refusal state once, with code.
func (s *Service) refusing(ctx context.Context, host, code string) {
	s.gates.mu.Lock()
	_, already := s.gates.refusal[host]
	if !already {
		s.gates.refusal[host] = s.clock.Now()
	}
	s.gates.mu.Unlock()
	if !already {
		s.log().Log(ctx, slog.LevelWarn, "toast.host.refusing", "push_host", host, "code", code)
	}
}

// accepting ends host's refusal state, logging how long it lasted.
func (s *Service) accepting(ctx context.Context, host string) {
	s.gates.mu.Lock()
	since, was := s.gates.refusal[host]
	delete(s.gates.refusal, host)
	s.gates.mu.Unlock()
	if was {
		s.log().Log(ctx, slog.LevelInfo, "toast.host.accepting", "push_host", host,
			"duration_seconds", s.clock.Now().Sub(since).Seconds())
	}
}

// refusalCode is a refusal's code: the status class, or proxy.
func refusalCode(r *webpush.Result, perr *webpush.Error) string {
	if perr != nil {
		return string(perr.Reason)
	}
	return strconv.Itoa(r.Status/100) + "xx"
}

// memDisables is the gates' disable store, kept in memory: classify never
// answers Refused, so nothing is written to it and nothing needs to survive
// a restart.
type memDisables struct {
	records map[string][]callgate.Record
	mu      sync.Mutex
}

func (m *memDisables) Disables(_ context.Context, gate string) ([]callgate.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.records[gate]), nil
}

func (m *memDisables) PutDisable(_ context.Context, gate string, r callgate.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.records == nil {
		m.records = map[string][]callgate.Record{}
	}
	m.records[gate] = append(m.records[gate], r)
	return nil
}

func (m *memDisables) DeleteDisable(_ context.Context, gate, fingerprint string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[gate] = slices.DeleteFunc(m.records[gate], func(r callgate.Record) bool { return r.Fingerprint == fingerprint })
	return nil
}

func (*memDisables) Hash(_ context.Context, c masked.Secret) (string, error) {
	k := c.Key()
	return hex.EncodeToString(k[:]), nil
}

func (m *memDisables) Verify(ctx context.Context, fingerprint string, c masked.Secret) (bool, error) {
	h, err := m.Hash(ctx, c)
	return h == fingerprint, err
}

var _ callgate.DisableStore = (*memDisables)(nil)
