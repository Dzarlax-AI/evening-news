package store

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsClaimConflictOnlyMatchesClaimTimeRaces(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"claim no longer eligible", articleOperation("claim_check_eligibility", "article claim no longer eligible", nil), true},
		{"changed before claim", articleOperation("claim_check_snapshot", "article changed before processing claim", nil), true},
		{"wrapped claim conflict", fmt.Errorf("phase: %w", articleOperation("claim_check_snapshot", "changed", nil)), true},
		{"changed during processing", articleOperation("outcome_check_snapshot", "article changed during processing", nil), false},
		{"claim lock failed", articleOperation("claim_lock_article", "article claim target unavailable", errors.New("db down")), false},
		{"stale fence", ErrStaleFence, false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := IsClaimConflict(tc.err); got != tc.want {
			t.Errorf("%s: IsClaimConflict = %v, want %v", tc.name, got, tc.want)
		}
	}
}
