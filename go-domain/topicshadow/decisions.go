package topicshadow

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxInputBytes       = 64 << 10
	maxQuestions        = 20
	maxChoices          = 32
	maxChoiceValueBytes = 128
	maxResponseBytes    = 1 << 20
	maxRequestBytes     = 128 << 10
)

var questionNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

type ChoiceOption struct {
	Value       string `json:"value"`
	Description string `json:"description"`
}

type ChoiceQuestion struct {
	Name         string         `json:"name"`
	Instructions string         `json:"instructions"`
	Choices      []ChoiceOption `json:"choices"`
}

type ChoiceProbability struct {
	Value       string  `json:"value"`
	Probability float64 `json:"probability"`
}

type ChoiceAnswer struct {
	Name          string              `json:"name"`
	Choice        string              `json:"choice"`
	Probabilities []ChoiceProbability `json:"probabilities,omitempty"`
	Confidence    *float64            `json:"confidence,omitempty"`
}

type TokenUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

type DecisionsResult struct {
	Answers []ChoiceAnswer
	Refusal string
	Usage   TokenUsage
	Model   string
}

// DecisionsError contains only safe, normalized error information. Provider
// response bodies and request credentials are never retained in its fields.
type DecisionsError struct {
	Code       string
	StatusCode int
	RetryAfter time.Duration
}

func (e *DecisionsError) Error() string {
	if e == nil {
		return "decisions request failed"
	}
	if e.StatusCode != 0 {
		return fmt.Sprintf("decisions request failed (%s, HTTP %d)", e.Code, e.StatusCode)
	}
	return "decisions request failed (" + e.Code + ")"
}

func validateQuestions(questions []ChoiceQuestion) error {
	if len(questions) == 0 || len(questions) > maxQuestions {
		return &DecisionsError{Code: "invalid_request"}
	}
	seen := map[string]bool{}
	for _, q := range questions {
		if !questionNamePattern.MatchString(q.Name) || seen[q.Name] || strings.TrimSpace(q.Instructions) == "" || len(q.Instructions) > 4096 || len(q.Choices) < 2 || len(q.Choices) > maxChoices {
			return &DecisionsError{Code: "invalid_request"}
		}
		seen[q.Name] = true
		values := map[string]bool{}
		for _, choice := range q.Choices {
			if strings.TrimSpace(choice.Value) == "" || len(choice.Value) > maxChoiceValueBytes || strings.TrimSpace(choice.Description) == "" || len(choice.Description) > 2048 || values[choice.Value] {
				return &DecisionsError{Code: "invalid_request"}
			}
			values[choice.Value] = true
		}
	}
	return nil
}

func statusCode(status int) string {
	switch status {
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusUnauthorized, http.StatusForbidden:
		return "authentication"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request"
	default:
		return "provider_error"
	}
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

func utf8Valid(s string) bool { return utf8.ValidString(s) }
