package store

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsArticleConflictOnlyMatchesBenignRaces(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"claim no longer eligible", articleOperation("claim_check_eligibility", "article claim no longer eligible", nil), true},
		{"changed before claim", articleOperation("claim_check_snapshot", "article changed before processing claim", nil), true},
		{"changed during processing", articleOperation("outcome_check_snapshot", "article changed during processing", nil), true},
		{"wrapped conflict", fmt.Errorf("phase: %w", articleOperation("claim_check_snapshot", "changed", nil)), true},
		{"snapshot read failed", articleOperation("outcome_check_snapshot", "article changed during processing", errors.New("db down")), false},
		{"claim lock failed", articleOperation("claim_lock_article", "article claim target unavailable", errors.New("db down")), false},
		{"stale fence", ErrStaleFence, false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := IsArticleConflict(tc.err); got != tc.want {
			t.Errorf("%s: IsArticleConflict = %v, want %v", tc.name, got, tc.want)
		}
	}
}
