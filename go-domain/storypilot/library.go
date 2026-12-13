package storypilot

import (
	"context"
	"errors"
	"time"
)

// LibraryPending preserves the editorial clock across immutable card revisions.
type LibraryPending = pending

func LibraryInput(title, summary string) (string, string) { return redact(title), redact(summary) }
func LibraryInvalid(err error) bool                       { return errors.Is(err, errInput) || errors.Is(err, errWire) }

func LibraryClassify(ctx context.Context, ask Ask, current Article, near []Article, groups []Topic) (Decision, error) {
	return classify(ctx, ask, current, near, groups)
}

// LibraryApply isolates the affected topic. Library associations across
// independent stories are explicit links, never destructive auto-merges.
func LibraryApply(t Topic, v LibraryPending, a Article, d Decision) (Topic, LibraryPending) {
	s := snapshot{Pending: map[int64]pending{}}
	if t.ID != 0 {
		t.Events = append([]Article(nil), t.Events...)
		s.Topics = []Topic{t}
		s.Pending[t.ID] = v
	}
	d.Merge = 0
	s.apply(input{Article: a, Decision: d})
	result := s.Topics[len(s.Topics)-1]
	return result, s.Pending[result.ID]
}

func LibraryDue(t Topic, v LibraryPending, at time.Time) bool {
	s := snapshot{Pending: map[int64]pending{t.ID: v}}
	return s.due(t, at)
}
func LibraryPublish(ctx context.Context, ask Ask, t Topic, v LibraryPending, at time.Time) (Topic, error) {
	p := pass{state: snapshot{Topics: []Topic{t}, Pending: map[int64]pending{t.ID: v}}}
	err := p.publishWith(ctx, ask, at, func(context.Context) error { return nil })
	return p.state.Topics[0], err
}

func LibraryConfigError(err error) bool { return errors.Is(err, errConfig) }
func LibraryFormatError() error         { return errWire }
