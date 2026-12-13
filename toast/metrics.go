package toast

import (
	"context"

	"github.com/cplieger/go/measure/v3"
)

// The label values of toast's metric families, each seeded at 0.
var (
	levelLabels  = []string{"critical", "important", "info"}
	dropReasons  = []string{"unknown_kind", "subject", "fact_missing", "filter_value", "route", "receiver_rule", "bound"}
	pushOutcomes = []string{
		outcomeAccepted, outcomeRetried, outcomeFailed, outcomeExpired, outcomePruned, outcomeCapped, outcomeUnauthorized,
	}
)

// The toast_push_total outcomes.
const (
	outcomeAccepted     = "accepted"
	outcomeRetried      = "retried"
	outcomeFailed       = "failed"
	outcomeExpired      = "expired"
	outcomePruned       = "pruned"
	outcomeCapped       = "capped"
	outcomeUnauthorized = "unauthorized"
)

// metrics are toast's instruments; no label carries a person, a subject,
// an endpoint or a push host.
type metrics struct {
	raised        *measure.LabeledCounter
	dropped       *measure.LabeledCounter
	pushed        *measure.LabeledCounter
	deadline      *measure.Gauge
	lastSuccess   *measure.Gauge
	subscriptions *measure.Collector
}

func seeds(values []string) measure.Option {
	sets := make([][]string, len(values))
	for i, v := range values {
		sets[i] = []string{v}
	}
	return measure.WithSeed(sets...)
}

func newMetrics(store Store) *metrics {
	count := measure.NewGaugeDesc("toast_subscriptions", "Stored push subscriptions.", measure.UnitCount, nil)
	return &metrics{
		raised: measure.NewLabeledCounter("toast_raised_total", "Toast rows raised, by level, counted when raised whether or not the transaction commits.",
			measure.UnitCount, []string{"level"}, seeds(levelLabels)),
		dropped: measure.NewLabeledCounter("toast_dropped_total", "Raises dropped, by reason, counted when dropped whether or not the transaction commits.",
			measure.UnitCount, []string{"reason"}, seeds(dropReasons)),
		pushed: measure.NewLabeledCounter("toast_push_total", "Push attempts and settlements, by outcome.",
			measure.UnitCount, []string{"outcome"}, seeds(pushOutcomes)),
		deadline: measure.NewGauge("toast_delivery_deadline_timestamp_seconds",
			"When the delivery loop next passes, at most a minute ahead, in Unix seconds.", measure.UnitSeconds),
		lastSuccess: measure.NewGauge("toast_delivery_last_success_timestamp_seconds",
			"When the delivery loop last finished a pass, in Unix seconds.", measure.UnitSeconds),
		// A failed read returns its error, so measure serves the last good
		// count again, or no sample before the first.
		subscriptions: measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
			var n int64
			err := store.View(ctx, func(tx Tx) error {
				var err error
				n, err = tx.SubscriptionCount()
				return err
			})
			if err != nil {
				return err
			}
			e.Emit(count, float64(n))
			return nil
		}, count),
	}
}

// Metrics returns toast's instruments and one collector for the
// scrape-time gauge toast_subscriptions, for the app's registry.
func (s *Service) Metrics() []measure.Metric {
	m := s.metrics
	return []measure.Metric{m.raised, m.dropped, m.pushed, m.deadline, m.lastSuccess, m.subscriptions}
}
