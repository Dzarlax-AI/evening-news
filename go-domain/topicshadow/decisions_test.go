package topicshadow

import (
	"net/http"
	"testing"
	"time"
)

func testQuestion() []ChoiceQuestion {
	return []ChoiceQuestion{{Name: "topic", Instructions: "Choose the best topic", Choices: []ChoiceOption{{Value: "tech", Description: "Technology"}, {Value: "other", Description: "Other"}}}}
}

func TestQuestionValidationAndHTTPSOnlyEndpoint(t *testing.T) {
	cases := [][]ChoiceQuestion{
		{},
		{{Name: "bad name", Instructions: "pick", Choices: testQuestion()[0].Choices}},
		{{Name: "topic", Instructions: "pick", Choices: []ChoiceOption{{Value: "x", Description: "x"}, {Value: "x", Description: "duplicate"}}}},
		{{Name: "topic", Instructions: "pick", Choices: []ChoiceOption{{Value: "x", Description: "x"}}}},
	}
	for _, questions := range cases {
		_, err := marshalJevRequest("input", questions)
		if err == nil {
			t.Fatalf("expected invalid question error: %+v", questions)
		}
		if e, ok := err.(*DecisionsError); !ok || e.Code != "invalid_request" {
			t.Fatalf("unexpected error: %#v", err)
		}
	}
	if jevEndpoint != "https://api.typesafe.ai/v1/systemone" {
		t.Fatalf("endpoint must be TLS-only: %s", jevEndpoint)
	}
}

func TestParseRetryAfterHTTPDate(t *testing.T) {
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	if got := parseRetryAfter(now.Add(5*time.Second).Format(http.TimeFormat), now); got != 5*time.Second {
		t.Fatalf("retry after=%s", got)
	}
	if got := parseRetryAfter("-2", now); got != 0 {
		t.Fatalf("negative retry after=%s", got)
	}
}
