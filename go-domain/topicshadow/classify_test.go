package topicshadow

import (
	"context"
	"strings"
	"testing"
)

func TestJevRejectsOversizedEncodedTopicID(t *testing.T) {
	article := ArticleInput{ArticleID: 82, Title: "Bridge opens", Summary: "The bridge opened today."}
	card := TopicCard{ID: strings.Repeat("x", 124), Title: article.Title}
	_, _, err := ClassifyJev(context.Background(), jevFake{}, article, []JevCandidate{{Card: card}})
	if e, ok := err.(*DecisionsError); !ok || e.Code != "invalid_request" {
		t.Fatal("oversized choice accepted")
	}
}

func TestManyExcerptChoicesValidateBeforeBudgetReservation(t *testing.T) {
	a := ArticleInput{Summary: strings.Repeat("One sentence. ", 64)}
	excerpts := makeExcerpts(a)
	options := matchEvidenceQuestion(excerpts)
	if got := len(options.Choices); got != maxChoices {
		t.Fatalf("evidence options = %d, want %d", got, maxChoices)
	}
	if _, err := marshalJevRequest(formatArticle(a, excerpts), []ChoiceQuestion{options}); err != nil {
		t.Fatal(err)
	}
	options.Choices = append(options.Choices, ChoiceOption{Value: "overflow", Description: "One extra option"})
	// A nil database would panic if validation tried to reserve a request.
	_, err := (budgetedDecisions{}).Decide(context.Background(), "input", []ChoiceQuestion{options})
	if failure, ok := err.(*DecisionsError); !ok || failure.Code != "invalid_request" {
		t.Fatalf("expected invalid request before using the budget: %v", err)
	}
}
