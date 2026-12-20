package airuntime

import (
	"context"
	"errors"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-domain/digestworkflow"
	tg "github.com/Dzarlax-AI/evening-news/go-domain/telegramdelivery"
)

type publicationFixture struct {
	reservation tg.Reservation
	results     []tg.Result
	calls       []string
	finishErr   error
	completed   int
}

func (*publicationFixture) Check(context.Context) error { return nil }
func (f *publicationFixture) Reserve(context.Context, tg.Part) (tg.Reservation, error) {
	return f.reservation, nil
}
func (f *publicationFixture) Finish(context.Context, tg.Part, tg.Result) error { return f.finishErr }
func (f *publicationFixture) Send(_ context.Context, method string, _ any) tg.Result {
	f.calls = append(f.calls, method)
	return f.results[len(f.calls)-1]
}

func TestDigestDeliveryStopsOnUncertainOrRateLimitedPart(t *testing.T) {
	sent, rejected, unknown := tg.Result{State: tg.Sent}, tg.Result{State: tg.Rejected}, tg.Result{State: tg.Unknown}
	for _, tc := range []struct {
		name      string
		f         publicationFixture
		want      error
		completed int
	}{
		{"rich", publicationFixture{results: []tg.Result{sent}}, nil, 1},
		{"fallback", publicationFixture{results: []tg.Result{rejected, sent, sent, sent}}, nil, 3},
		{"ambiguous rich", publicationFixture{results: []tg.Result{unknown}}, tg.ErrUnknown, 0},
		{"ambiguous plain", publicationFixture{results: []tg.Result{rejected, sent, unknown}}, tg.ErrUnknown, 0},
		{"in flight", publicationFixture{reservation: tg.InFlight}, tg.ErrUnknown, 0},
		{"lost commit", publicationFixture{results: []tg.Result{sent}, finishErr: errors.New("commit unknown")}, tg.ErrUnknown, 0},
		{"rate limited", publicationFixture{reservation: tg.RateLimited}, nil, 0},
		{"provider rate limit", publicationFixture{results: []tg.Result{{State: tg.Rejected, StatusCode: 429}}}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &tc.f
			s := Server{config: Config{TelegramRich: true}}
			var prepared digestworkflow.Prepared
			prepared.Rendered.PlainParts = []string{"one", "two", "three"}
			result, err := s.sendPreparedParts(context.Background(), prepared, "dest", "intent", tg.Delivery{Store: f, Sender: f, Authority: f}, func(_ context.Context, id string, count int, rich bool) error {
				if id != "intent" || rich != (count == 1) {
					t.Fatal("wrong completion receipt")
				}
				f.completed += count
				return nil
			})
			if !errors.Is(err, tc.want) || len(f.calls) != len(f.results) || f.completed != tc.completed || (err == nil && result["success"] != (tc.completed > 0)) {
				t.Fatalf("calls=%v complete=%d result=%v err=%v", f.calls, f.completed, result, err)
			}
			for i, method := range f.calls {
				if (i == 0 && method != "sendRichMessage") || (i > 0 && method != "sendMessage") {
					t.Fatal(f.calls)
				}
			}
		})
	}
}
