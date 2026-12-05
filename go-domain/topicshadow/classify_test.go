package topicshadow

import (
	"context"
	"strings"
	"testing"
)

type fakeDecisions struct {
	result  DecisionsResult
	results []DecisionsResult
	err     error
	calls   int
	input   string
	qs      []ChoiceQuestion
	inputs  []string
	allQs   [][]ChoiceQuestion
}

func (f *fakeDecisions) Decide(_ context.Context, input string, questions []ChoiceQuestion) (DecisionsResult, error) {
	f.calls++
	f.input, f.qs = input, questions
	f.inputs = append(f.inputs, input)
	f.allQs = append(f.allQs, questions)
	if len(f.results) > 0 {
		result := f.results[0]
		f.results = f.results[1:]
		return result, f.err
	}
	return f.result, f.err
}

func ans(name, choice string, p float64) ChoiceAnswer {
	return ChoiceAnswer{Name: name, Choice: choice, Probabilities: []ChoiceProbability{{Value: choice, Probability: p}, {Value: "runner-up", Probability: 1 - p}}}
}

func TestMatchRequiresAnchoredExactReferentAndThreshold(t *testing.T) {
	article := ArticleInput{ArticleID: 8, Title: "Belgrade opens new bridge", Summary: "The new bridge opened today."}
	card := TopicCard{ID: "bridge-1", Title: "Belgrade bridge project", Aliases: []string{"new bridge"}}
	result := DecisionsResult{Model: "gpt-6-luna-2026-11-20", Usage: TokenUsage{TotalTokens: 42}, Answers: []ChoiceAnswer{ans("decision", "topic:bridge-1", .91), ans("evidence", "title_01", .9)}}
	fake := &fakeDecisions{result: result}
	got, err := (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{card})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 1 || got.Outcome != MatchOutcomeMatch || got.TopicID != card.ID || got.EvidenceExcerptID != "title_01" || got.Model != result.Model || got.Usage.TotalTokens != 42 {
		t.Fatalf("unexpected match: %+v calls=%d", got, fake.calls)
	}
	if len(got.ProbabilityJudgments) != 2 {
		t.Fatalf("probability judgments missing: %+v", got.ProbabilityJudgments)
	}

	result.Answers[0] = ans("decision", "topic:bridge-1", .84)
	fake = &fakeDecisions{result: result}
	got, err = (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeReview {
		t.Fatalf("below threshold should review: %+v err=%v", got, err)
	}

	article.Title = "It opened after years of delay"
	result.Answers[0] = ans("decision", "topic:bridge-1", .99)
	fake = &fakeDecisions{result: result}
	got, err = (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeReview {
		t.Fatalf("unanchored referent must review: %+v err=%v", got, err)
	}
}

func TestMatchNewCandidateAndRefusal(t *testing.T) {
	article := ArticleInput{ArticleID: 2, Title: "Town plans a recurring night market"}
	result := DecisionsResult{Model: DecisionsModel, Answers: []ChoiceAnswer{ans("decision", MatchOutcomeNewCandidate, .52), ans("evidence", "title_01", .8)}}
	fake := &fakeDecisions{result: result}
	got, err := (Classifier{Client: fake}).Match(context.Background(), article, nil)
	if err != nil || got.Outcome != MatchOutcomeNewCandidate || fake.calls != 1 {
		t.Fatalf("unexpected candidate: %+v err=%v", got, err)
	}
	fake = &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Refusal: "cannot classify", Usage: TokenUsage{TotalTokens: 4}}}
	got, err = (Classifier{Client: fake}).Match(context.Background(), article, nil)
	if err != nil || got.Outcome != MatchOutcomeReview || got.Usage.TotalTokens != 4 {
		t.Fatalf("refusal should review: %+v err=%v", got, err)
	}
}

func TestMatchReviewsUnresolvedCyrillicDeathReferent(t *testing.T) {
	article := ArticleInput{ArticleID: 22, Title: "N1: информация о смерти не подтверждена", Summary: "Не уточняется, о чьей смерти идет речь."}
	card := TopicCard{ID: "n1-death", Title: "N1 death report", Aliases: []string{"информация о смерти"}}
	fake := &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Answers: []ChoiceAnswer{ans("decision", "topic:n1-death", .99), ans("evidence", "title_01", .98)}}}
	got, err := (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{card})
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != MatchOutcomeReview {
		t.Fatalf("ambiguous death referent must be reviewed: %+v", got)
	}
}

func TestMatchAllowsConservativeHeadlineOverlap(t *testing.T) {
	article := ArticleInput{ArticleID: 9, Title: "Belgrade bridge project adds transit"}
	card := TopicCard{ID: "bridge-1", Title: "Belgrade bridge project opens", Context: "Focal topic: the municipal bridge construction and its transit connections."}
	fake := &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Answers: []ChoiceAnswer{ans("decision", "topic:bridge-1", .99), ans("evidence", "title_01", .98)}}}
	got, err := (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeMatch {
		t.Fatalf("conservative multi-token overlap should match: %+v err=%v", got, err)
	}
	if got.Margin < .5 || !strings.Contains(fake.input, "Candidate bridge-1 | title: Belgrade bridge project opens") || !strings.Contains(fake.input, card.Context) {
		t.Fatalf("margin or candidate context missing: %+v input=%q", got, fake.input)
	}
}

func TestMatchRequiresWinnerMargin(t *testing.T) {
	article := ArticleInput{ArticleID: 12, Title: "Belgrade bridge project adds transit"}
	card := TopicCard{ID: "bridge-1", Title: "Belgrade bridge project opens"}
	decision := ChoiceAnswer{Name: "decision", Choice: "topic:bridge-1", Probabilities: []ChoiceProbability{{Value: "topic:bridge-1", Probability: .85}, {Value: "new_candidate", Probability: .40}, {Value: "review", Probability: .05}}}
	fake := &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Answers: []ChoiceAnswer{decision, ans("evidence", "title_01", .98)}}}
	got, err := (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeReview || got.Margin >= .5 {
		t.Fatalf("narrow top choice should review: %+v err=%v", got, err)
	}
}

func TestMatchCorrectionRequiresExactAlias(t *testing.T) {
	article := ArticleInput{ArticleID: 11, Title: "Belgrade bridge project was not approved"}
	card := TopicCard{ID: "bridge-1", Title: "Belgrade bridge project opens"}
	fake := &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Answers: []ChoiceAnswer{ans("decision", "topic:bridge-1", .99), ans("evidence", "title_01", .98)}}}
	got, err := (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeReview {
		t.Fatalf("correction without exact anchor should review: %+v err=%v", got, err)
	}
}

func TestMatchSplitUsesOneOrTwoCalls(t *testing.T) {
	article := ArticleInput{ArticleID: 10, Title: "Belgrade opens new bridge"}
	card := TopicCard{ID: "bridge-1", Title: "Belgrade bridge project opens", Aliases: []string{"new bridge"}, Context: "The municipality's city bridge construction."}
	first := DecisionsResult{Model: DecisionsModel, Usage: TokenUsage{InputTokens: 20, OutputTokens: 2, TotalTokens: 22}, Answers: []ChoiceAnswer{ans("evidence", "title_01", .96)}}
	second := DecisionsResult{Model: DecisionsModel, Usage: TokenUsage{InputTokens: 24, OutputTokens: 2, TotalTokens: 26}, Answers: []ChoiceAnswer{ans("decision", "topic:bridge-1", .97)}}
	fake := &fakeDecisions{results: []DecisionsResult{first, second}}
	got, err := (Classifier{Client: fake}).MatchSplit(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeMatch || got.TopicID != card.ID || fake.calls != 2 {
		t.Fatalf("expected grounded split match in two calls: result=%+v calls=%d err=%v", got, fake.calls, err)
	}
	if len(fake.allQs[0]) != 1 || fake.allQs[0][0].Name != "evidence" || len(fake.allQs[1]) != 2 || fake.allQs[1][0].Name != "decision" || fake.allQs[1][1].Name != "focal_story" {
		t.Fatalf("split stages should select evidence before matching and confirming the focal story: %#v", fake.allQs)
	}
	if !strings.Contains(fake.inputs[1], "Evidence chosen in the first stage: title_01: Belgrade opens new bridge") || !strings.Contains(fake.inputs[0], card.Context) {
		t.Fatalf("second stage did not carry selected evidence: %q", fake.inputs[1])
	}
	if got.Usage.TotalTokens != first.Usage.TotalTokens+second.Usage.TotalTokens || len(got.ProbabilityJudgments) != 2 {
		t.Fatalf("split usage or probabilities not aggregated: %+v", got)
	}

	fake = &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Answers: []ChoiceAnswer{ans("evidence", "review", .99)}}}
	got, err = (Classifier{Client: fake}).MatchSplit(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeReview || fake.calls != 1 {
		t.Fatalf("ungrounded evidence should end after one call: result=%+v calls=%d err=%v", got, fake.calls, err)
	}
}

func TestNoveltyIndependentJudgmentsAndOfficialStateChange(t *testing.T) {
	article := ArticleInput{ArticleID: 3, Title: "Council approved the bridge project today"}
	answers := []ChoiceAnswer{
		ans("update", NoveltyOutcomeMaterialUpdate, .92),
		ans("disagreement", "no", .89),
		ans("official_change", "yes", .96),
		ans("subject_kind", NoveltySubjectCandidate, .9),
		ans("evidence", "title_01", .93),
	}
	fake := &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Usage: TokenUsage{InputTokens: 20, OutputTokens: 8, TotalTokens: 28}, Answers: answers}}
	got, err := (Classifier{Client: fake}).Novelty(context.Background(), article, TopicCard{ID: "t1", Title: "Bridge project"}, []string{"Proposal remains under review"})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 1 || len(fake.qs) != 5 || got.Outcome != NoveltyOutcomeMaterialUpdate || got.Disagreement != "no" || !got.ConcreteStatusChange || !got.SubjectCandidate || got.Model != DecisionsModel || got.Usage.TotalTokens != 28 || len(got.ProbabilityJudgments) != 5 {
		t.Fatalf("unexpected novelty result: %+v", got)
	}
	if !strings.Contains(fake.qs[2].Instructions, "not merely proposed") {
		t.Fatalf("official change criterion missing: %q", fake.qs[2].Instructions)
	}

	answers[0] = ans("update", NoveltyOutcomeMaterialUpdate, .84)
	fake = &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Answers: answers}}
	got, err = (Classifier{Client: fake}).Novelty(context.Background(), article, TopicCard{}, nil)
	if err != nil || got.Outcome != NoveltyOutcomeReview {
		t.Fatalf("low confidence material update should review: %+v err=%v", got, err)
	}
}

func TestClassifierRejectsInvalidResponseAndOversizedInputs(t *testing.T) {
	article := ArticleInput{ArticleID: 1, Title: "A named topic"}
	fake := &fakeDecisions{result: DecisionsResult{Answers: []ChoiceAnswer{ans("decision", "topic:unknown", .99), ans("evidence", "title_01", .99)}}}
	_, err := (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{{ID: "known", Title: "Known"}})
	if d, ok := err.(*DecisionsError); !ok || d.Code != "invalid_response" {
		t.Fatalf("unknown topic should fail validation: %v", err)
	}
	tooLarge := ArticleInput{Summary: string(make([]byte, 33<<10))}
	_, err = (Classifier{Client: fake}).Match(context.Background(), tooLarge, nil)
	if d, ok := err.(*DecisionsError); !ok || d.Code != "invalid_request" {
		t.Fatalf("oversized article should be rejected: %v", err)
	}
}

func TestManyExcerptChoicesValidateBeforeBudgetReservation(t *testing.T) {
	a := ArticleInput{Title: "Belgrade bridge opened", Summary: strings.Repeat("One sentence. ", 64)}
	excerpts := makeExcerpts(a)
	options := matchEvidenceQuestion(excerpts)
	if got := len(options.Choices); got != maxChoices {
		t.Fatalf("evidence options = %d, want %d", got, maxChoices)
	}
	if _, err := marshalDecisionsRequest(formatArticle(a, excerpts), []ChoiceQuestion{options}); err != nil {
		t.Fatal(err)
	}
	options.Choices = append(options.Choices, ChoiceOption{Value: "overflow", Description: "One extra option"})
	// A nil database would panic if validation tried to reserve a request.
	_, err := (budgetedDecisions{}).Decide(context.Background(), "input", []ChoiceQuestion{options})
	if failure, ok := err.(*DecisionsError); !ok || failure.Code != "invalid_request" {
		t.Fatalf("expected invalid request before using the budget: %v", err)
	}
}

func TestMatchAnchorUsesOneLanguageAndTheSelectedExcerpt(t *testing.T) {
	article := ArticleInput{ArticleID: 19, Title: "Белградский мост открылся для транспорта", Summary: "Пострадавших нет. No traffic restrictions apply."}
	card := TopicCard{ID: "bridge-1", Title: "Белградский мост открылся для пешеходов",
		Aliases: []string{"Beogradski most otvoren za pešake i bicikliste nakon duge obnove"}}
	fake := &fakeDecisions{result: DecisionsResult{Model: DecisionsModel, Answers: []ChoiceAnswer{
		ans("decision", "topic:bridge-1", .99), ans("evidence", "title_01", .98),
	}}}
	got, err := (Classifier{Client: fake}).Match(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeMatch {
		t.Fatalf("grounded update was rejected: %+v err=%v", got, err)
	}
	if normalizedPhrase("најавила железницу") != normalizedPhrase("najavila železnicu") {
		t.Fatal("Serbian Cyrillic and Latin evidence normalized differently")
	}
}

func TestCombinedMatchReviewsWeakEvidence(t *testing.T) {
	article := ArticleInput{ArticleID: 81, Title: "Belgrade bridge opens"}
	card := TopicCard{ID: "bridge", Title: article.Title}
	client := &fakeDecisions{result: DecisionsResult{Answers: []ChoiceAnswer{
		ans("decision", "topic:bridge", .99), ans("evidence", "title_01", .1),
	}}}
	got, err := (Classifier{Client: client}).Match(context.Background(), article, []TopicCard{card})
	if err != nil || got.Outcome != MatchOutcomeReview {
		t.Fatalf("weak evidence should go to review: outcome=%s err=%v", got.Outcome, err)
	}
}

func TestExactAliasRequiresWholeWords(t *testing.T) {
	card := TopicCard{Title: "Iran", Aliases: []string{"Старый мост"}}
	if containsExactAlias("Tirana was not approved as the venue", card) ||
		!containsExactAlias("Iran: venue rejected", card) ||
		!containsExactAlias("Вариант: Старый мост.", card) {
		t.Fatal("alias matching should use complete words and phrases")
	}
}

func TestMatchRejectsOversizedEncodedTopicIDBeforeCalling(t *testing.T) {
	article := ArticleInput{ArticleID: 82, Title: "Belgrade bridge opens"}
	card := TopicCard{ID: strings.Repeat("x", 124), Title: article.Title}
	client := &fakeDecisions{result: DecisionsResult{Answers: []ChoiceAnswer{ans("evidence", "title_01", .99)}}}
	_, err := (Classifier{Client: client}).MatchSplit(context.Background(), article, []TopicCard{card})
	var decisionErr *DecisionsError
	if !asDecisionsError(err, &decisionErr) || decisionErr.Code != "invalid_request" || client.calls != 0 {
		t.Fatalf("expected invalid request before any call: calls=%d err=%v", client.calls, err)
	}
}

func TestMatchConfirmsParaphrasesWithoutRelaxingCorrectionGuard(t *testing.T) {
	card := TopicCard{
		ID: "airport-outage", Title: "FAA communications failure halts US flights",
		Context: "A nationwide ground stop followed a faulty router at an air traffic control facility.",
	}
	for _, tt := range []struct {
		name, title, choice string
		score, evidence     float64
		want                string
	}{
		{"same incident", "Broken router grounds aircraft nationwide", "topic:airport-outage", .97, .90, MatchOutcomeMatch},
		{"background mention", "Airport expansion approved after a year of debates", "review", .96, .92, MatchOutcomeReview},
		{"weak confirmation", "Broken router grounds aircraft nationwide", "topic:airport-outage", .70, .90, MatchOutcomeReview},
		{"weak excerpt", "Broken router grounds aircraft nationwide", "topic:airport-outage", .97, .60, MatchOutcomeReview},
		{"unanchored correction", "The alleged outage was not confirmed", "topic:airport-outage", .99, .99, MatchOutcomeReview},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeDecisions{result: DecisionsResult{Answers: []ChoiceAnswer{
				ans("decision", "topic:airport-outage", .98), ans("evidence", "title_01", tt.evidence),
				ans("focal_story", tt.choice, tt.score),
			}}}
			got, err := (Classifier{Client: client}).Match(context.Background(), ArticleInput{ArticleID: 99, Title: tt.title}, []TopicCard{card})
			if err != nil || got.Outcome != tt.want || client.calls != 1 {
				t.Fatalf("match=%s, calls=%d, err=%v", got.Outcome, client.calls, err)
			}
		})
	}
}

func TestNoveltyRequiresEvidenceForMaterialUpdatesOnly(t *testing.T) {
	card := TopicCard{ID: "agenda", Title: "Council plans to hear a proposal",
		Context: "A vote has been scheduled. The outcome is still pending."}
	for _, tt := range []struct {
		name, title, choice, evidence string
		evidenceScore                 float64
		want                          string
	}{
		{"context without new evidence", "Footage shows the debate", NoveltyOutcomeContext, "review", .91, NoveltyOutcomeContext},
		{"repeat without new evidence", "Council plans to hear a proposal", NoveltyOutcomeRepeat, "review", .9, NoveltyOutcomeRepeat},
		{"decision with uncertain official label", "Council votes to drop the proposal from its agenda", NoveltyOutcomeMaterialUpdate, "title_01", .94, NoveltyOutcomeMaterialUpdate},
		{"material claim lacks evidence", "Council votes to drop the proposal from its agenda", NoveltyOutcomeMaterialUpdate, "review", .88, NoveltyOutcomeReview},
		{"material claim has weak evidence", "Council votes to drop the proposal from its agenda", NoveltyOutcomeMaterialUpdate, "title_01", .49, NoveltyOutcomeReview},
		{"unclear correction", "Whose death is unconfirmed", NoveltyOutcomeMaterialUpdate, "title_01", .94, NoveltyOutcomeReview},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeDecisions{result: DecisionsResult{Answers: []ChoiceAnswer{
				ans("update", tt.choice, .96),
				ans("disagreement", "no", .91),
				ans("official_change", "yes", .62),
				ans("subject_kind", NoveltySubjectOrdinary, .9),
				ans("evidence", tt.evidence, tt.evidenceScore),
			}}}
			got, err := (Classifier{Client: client}).Novelty(context.Background(), ArticleInput{ArticleID: 100, Title: tt.title},
				card, []string{"The council intends to hear a proposal."})
			if err != nil || got.Outcome != tt.want || got.ConcreteStatusChange {
				t.Fatalf("outcome=%s official_change=%t err=%v", got.Outcome, got.ConcreteStatusChange, err)
			}
			if !strings.Contains(client.input, card.Context) {
				t.Fatal("missing opening article context")
			}
			if got.Outcome == NoveltyOutcomeMaterialUpdate && got.EvidenceExcerptID == "" {
				t.Fatal("material update was accepted without its evidence")
			}
		})
	}
}
