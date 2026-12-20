package main

import (
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/topicshadow"
)

func TestTopicShadowReportPolicy(t *testing.T) {
	const stamp = "2026-12-19T13:00:00Z"
	at := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		args   []string
		policy string
		cutoff time.Time
	}{
		{nil, topicshadow.SemanticPolicyVersion, time.Time{}},
		{[]string{stamp}, topicshadow.SemanticPolicyVersion, at},
		{[]string{"--policy", "luna-topics-v1", stamp}, "luna-topics-v1", at},
		{[]string{"--policy=luna-topics-v1"}, "luna-topics-v1", time.Time{}},
	} {
		policy, cutoff, err := parseTopicReportArgs(tc.args)
		if err != nil || policy != tc.policy || !cutoff.Equal(tc.cutoff) {
			t.Fatalf("args %v: policy=%q cutoff=%v err=%v", tc.args, policy, cutoff, err)
		}
	}
	for _, args := range [][]string{{"--policy", "unknown"}, {"--policy"}, {"bad-date"}, {stamp, stamp}} {
		if _, _, err := parseTopicReportArgs(args); err == nil {
			t.Errorf("accepted invalid report arguments %v", args)
		}
	}
}
