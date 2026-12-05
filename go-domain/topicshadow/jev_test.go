package topicshadow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type jevRoundTrip func(*http.Request) (*http.Response, error)

func (f jevRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestJevWireAndValidation(t *testing.T) {
	response := `{"model":"jev-1.13.0","answers":{"x":{"type":"choice","choice":"yes","probabilities":{"yes":0.9,"no":0.1},"confidence":0.9}},"usage":{"input_tokens":2,"output_tokens":1}}`
	transport := jevRoundTrip(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		var v map[string]json.RawMessage
		if json.Unmarshal(b, &v) != nil || len(v["state"]) == 0 || len(v["questions"]) == 0 {
			t.Error("invalid request shape")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	c := NewJevClient("key", &http.Client{Transport: transport})
	q := []ChoiceQuestion{{Name: "x", Instructions: "test", Choices: []ChoiceOption{{Value: "yes", Description: "yes"}, {Value: "no", Description: "no"}}}}
	var trace JevTrace
	got, err := c.Decide(WithJevTrace(context.Background(), func(x JevTrace) { trace = x }), "input", q)
	if err != nil || len(got.Answers) != 1 || len(got.Answers[0].Probabilities) != 2 || trace.StatusCode != 200 || trace.RequestSHA256 == "" {
		t.Fatalf("result: %+v, %v", got, err)
	}
	response = strings.Replace(response, `"yes":0.9`, `"yes":0.9,"yes":0.9`, 1)
	if _, err = c.Decide(context.Background(), "input", q); err == nil {
		t.Fatal("accepted duplicate key")
	}
	response = strings.Repeat("x", maxResponseBytes+1)
	if _, err = c.Decide(context.Background(), "input", q); err == nil {
		t.Fatal("accepted oversized response")
	}
}

type jevFake struct{ rumor bool }

func (f jevFake) Decide(_ context.Context, _ string, qs []ChoiceQuestion) (DecisionsResult, error) {
	out := DecisionsResult{Model: JevModel}
	for _, q := range qs {
		value := q.Choices[0].Value
		switch q.Name {
		case "decision":
			value = MatchOutcomeNewCandidate
		case "relation":
			value = NoveltyOutcomeMaterialUpdate
		case "official_change":
			value = "yes"
		case "evidence":
			value = q.Choices[0].Value
		}
		probs := make([]ChoiceProbability, 0, len(q.Choices))
		for _, c := range q.Choices {
			p := 0.0
			if c.Value == value {
				p = 1
			}
			probs = append(probs, ChoiceProbability{Value: c.Value, Probability: p})
		}
		out.Answers = append(out.Answers, ChoiceAnswer{Name: q.Name, Choice: value, Probabilities: probs})
	}
	return out, nil
}
func TestJevNewSeedRequiresConfirmedEvidence(t *testing.T) {
	for _, tc := range []struct {
		summary string
		want    string
	}{{"The council approved the new law.", MatchOutcomeNewCandidate}, {"Rumor says the council approved the new law.", MatchOutcomeReview}} {
		m, n, err := ClassifyJev(context.Background(), jevFake{}, ArticleInput{Summary: tc.summary}, nil)
		if err != nil || m.Outcome != tc.want {
			t.Fatalf("%q: %+v %+v %v", tc.summary, m, n, err)
		}
		if tc.want == MatchOutcomeNewCandidate && (!n.ConcreteStatusChange || n.Outcome != NoveltyOutcomeMaterialUpdate || n.EvidenceSpan == "") {
			t.Fatalf("missing novelty: %+v", n)
		}
	}
}

type jevScripted struct {
	input string
	qs    []ChoiceQuestion
	fn    func(input string, qs []ChoiceQuestion) DecisionsResult
}

func (s *jevScripted) Decide(_ context.Context, input string, qs []ChoiceQuestion) (DecisionsResult, error) {
	s.input, s.qs = input, qs
	return s.fn(input, qs), nil
}

func jevAnswer(name, choice string, probs map[string]float64) ChoiceAnswer {
	out := ChoiceAnswer{Name: name, Choice: choice}
	for k, v := range probs {
		out.Probabilities = append(out.Probabilities, ChoiceProbability{Value: k, Probability: v})
	}
	return out
}

func TestJevPromptIncludesTitlesAndUsesPrimarySummaryForEvidence(t *testing.T) {
	script := &jevScripted{fn: func(_ string, qs []ChoiceQuestion) DecisionsResult {
		var answers []ChoiceAnswer
		for _, q := range qs {
			choice := q.Choices[0].Value
			switch q.Name {
			case "decision":
				choice = MatchOutcomeNewCandidate
			case "relation":
				choice = NoveltyOutcomeMaterialUpdate
			case "official_change":
				choice = "yes"
			}
			probs := map[string]float64{}
			for _, c := range q.Choices {
				if c.Value == choice {
					probs[c.Value] = 1
				} else {
					probs[c.Value] = 0
				}
			}
			answers = append(answers, jevAnswer(q.Name, choice, probs))
		}
		return DecisionsResult{Model: JevModel, Answers: answers}
	}}
	article := ArticleInput{
		ArticleID:      19224,
		Title:          "Президент подписал указ о назначении выборов",
		SerbianTitle:   "Predsednik potpisao odluku o raspisivanju izbora",
		Summary:        "Указ вступил в силу 26.11.2026 г. Выборы назначены на 15 мая.",
		SerbianSummary: "Odluka stupa na snagu odmah. Izbori su zakazani za 15. maj.",
	}
	m, n, err := ClassifyJev(context.Background(), script, article, nil)
	if err != nil || m.Outcome != MatchOutcomeNewCandidate || n.Outcome != NoveltyOutcomeMaterialUpdate {
		t.Fatalf("unexpected classify result: m=%+v n=%+v err=%v", m, n, err)
	}
	if !strings.Contains(script.input, "Title (context only): "+article.Title) ||
		!strings.Contains(script.input, "Serbian title (context only): "+article.SerbianTitle) {
		t.Fatalf("expected RU and SR titles as context in input: %s", script.input)
	}
	if strings.Contains(script.input, "Odluka stupa na snagu") {
		t.Fatalf("SerbianSummary should not enter Jev evidence choices: %s", script.input)
	}
	var evidenceQ ChoiceQuestion
	for _, q := range script.qs {
		if q.Name == "evidence" {
			evidenceQ = q
		}
	}
	if len(evidenceQ.Choices) != 3 { // 2 Russian sentences + "review"
		t.Fatalf("expected 2 intact summary excerpts + review, got %d: %+v", len(evidenceQ.Choices), evidenceQ.Choices)
	}
	if !strings.Contains(evidenceQ.Choices[0].Description, "26.11.2026 г.") {
		t.Fatalf("date/abbreviation was split: %q", evidenceQ.Choices[0].Description)
	}
}

func TestJevExcerptsPreservePricesDatesAndAbbreviations(t *testing.T) {
	summary := "Акции Anthropic закрылись по $97.17 в первый день торгов на бирже. " +
		"Объём сделок составил 1.5 млрд долл. в 2026 г. по данным news.rs и А. Вучича. " +
		"Компания ALTA d.o.o. сообщила 26. novembra о начале выплат! Подробности позже."
	excerpts := makeJevSummaryExcerpts(summary)
	if len(excerpts) != 4 {
		t.Fatalf("got %d excerpts, want 4: %+v", len(excerpts), excerpts)
	}
	if !strings.Contains(excerpts[0].text, "$97.17") {
		t.Fatalf("price split: %q", excerpts[0].text)
	}
	if !strings.Contains(excerpts[1].text, "1.5 млрд долл. в 2026 г.") || !strings.Contains(excerpts[1].text, "news.rs") || !strings.Contains(excerpts[1].text, "А. Вучича") {
		t.Fatalf("decimals/abbreviations/initials split: %q", excerpts[1].text)
	}
	if !strings.Contains(excerpts[2].text, "d.o.o.") || !strings.Contains(excerpts[2].text, "26. novembra") {
		t.Fatalf("Serbian abbrev/ordinal date split: %q", excerpts[2].text)
	}
}

func TestJevUncertainUsesWordBoundariesAndAllowsMonthMay(t *testing.T) {
	shouldAllow := []string{
		"Вкладчики получили возможность подать заявление на выплаты.",
		"Отменить решение суда невозможно.",
		"Elections are scheduled for May 15 in Serbia.",
		"Payouts began in May 2026 after an unplanned outage.",
		"Суд назначил слушания по делу банка.",
	}
	for _, s := range shouldAllow {
		if jevUncertain(s) {
			t.Errorf("false positive jevUncertain(%q)", s)
		}
	}
	shouldFlag := []string{
		"Возможно, выборы перенесут на осень.",
		"По слухам, банк продадут другому инвестору.",
		"Rumor says OTP Bank could take over ALTA Banka.",
		"The regulator may revoke the permit next week.",
		"Navodno se planira novo glasanje.",
	}
	for _, s := range shouldFlag {
		if !jevUncertain(s) {
			t.Errorf("missed jevUncertain(%q)", s)
		}
	}
}

func TestJevOfficialAndRelationScoresStoredSeparately(t *testing.T) {
	card := JevCandidate{Card: TopicCard{ID: "elections-1", Title: "Выборы в Сербии"}}
	article := ArticleInput{ArticleID: 19224, Title: "Назначена дата выборов", Summary: "Президент подписал указ о назначении выборов."}
	// Mirror 19224: strong match (0.97) and official_change (0.99), weak relation (0.60, margin 0.20).
	script := &jevScripted{fn: func(_ string, qs []ChoiceQuestion) DecisionsResult {
		return DecisionsResult{Model: JevModel, Answers: []ChoiceAnswer{
			jevAnswer("decision", "topic:elections-1", map[string]float64{"topic:elections-1": 0.97, "new_candidate": 0.02, "review": 0.01}),
			jevAnswer("relation", NoveltyOutcomeMaterialUpdate, map[string]float64{"material_update": 0.60, "repeat": 0.40, "context": 0.0, "review": 0.0}),
			jevAnswer("official_change", "yes", map[string]float64{"yes": 0.99, "no": 0.01}),
			jevAnswer("evidence", "summary_01", map[string]float64{"summary_01": 0.98, "review": 0.02}),
		}}
	}}
	m, n, err := ClassifyJev(context.Background(), script, article, []JevCandidate{card})
	if err != nil {
		t.Fatal(err)
	}
	if m.Outcome != MatchOutcomeMatch || n.Outcome != NoveltyOutcomeReview {
		t.Fatalf("weak relation must stay review: m=%+v n=%+v", m, n)
	}
	if n.Confidence != 0.60 || n.OfficialConfidence != 0.99 || !n.ConcreteStatusChange {
		t.Fatalf("official and relation scores must remain distinct: %+v", n)
	}

	// Non-concrete new_candidate with confident material_update stays candidate-eligible (MaterialCount=1 in runner).
	script.fn = func(_ string, _ []ChoiceQuestion) DecisionsResult {
		return DecisionsResult{Model: JevModel, Answers: []ChoiceAnswer{
			jevAnswer("decision", MatchOutcomeNewCandidate, map[string]float64{"new_candidate": 0.95, "review": 0.05}),
			jevAnswer("relation", NoveltyOutcomeMaterialUpdate, map[string]float64{"material_update": 0.92, "repeat": 0.03, "context": 0.03, "review": 0.02}),
			jevAnswer("official_change", "no", map[string]float64{"yes": 0.05, "no": 0.95}),
			jevAnswer("evidence", "summary_01", map[string]float64{"summary_01": 0.95, "review": 0.05}),
		}}
	}
	m, n, err = ClassifyJev(context.Background(), script, article, nil)
	if err != nil || m.Outcome != MatchOutcomeNewCandidate || n.Outcome != NoveltyOutcomeMaterialUpdate || n.ConcreteStatusChange {
		t.Fatalf("non-concrete new_candidate material_update failed: m=%+v n=%+v err=%v", m, n, err)
	}
	if n.Confidence != 0.92 || n.OfficialConfidence != 0.95 {
		t.Fatalf("scores overwritten: %+v", n)
	}
}

func TestJevWeakRepeatGuardProtectsAnthropicWithoutBreakingCommentary(t *testing.T) {
	card := JevCandidate{Card: TopicCard{ID: "anthropic-ipo", Title: "IPO Anthropic"}}
	closeArticle := ArticleInput{ArticleID: 18852, Title: "Anthropic закрыла первый день торгов на $97.17", Summary: "Акции Anthropic завершили первый день торгов по цене $97.17."}
	commentArticle := ArticleInput{ArticleID: 18904, Title: "Комментарий о влиянии акционеров Anthropic", Summary: "Аналитики обсуждают влияние крупных акционеров после IPO Anthropic."}

	weakRepeat := &jevScripted{fn: func(_ string, _ []ChoiceQuestion) DecisionsResult {
		return DecisionsResult{Model: JevModel, Answers: []ChoiceAnswer{
			jevAnswer("decision", "topic:anthropic-ipo", map[string]float64{"topic:anthropic-ipo": 0.98, "new_candidate": 0.01, "review": 0.01}),
			jevAnswer("relation", NoveltyOutcomeRepeat, map[string]float64{"repeat": 0.55, "material_update": 0.35, "context": 0.10, "review": 0.0}),
			jevAnswer("official_change", "yes", map[string]float64{"yes": 0.90, "no": 0.10}),
			jevAnswer("evidence", "summary_01", map[string]float64{"summary_01": 0.98, "review": 0.02}),
		}}
	}}
	// Default guard routes weak repeat with competing material_update (0.35) to review.
	m, n, err := ClassifyJev(context.Background(), weakRepeat, closeArticle, []JevCandidate{card})
	if err != nil || m.Outcome != MatchOutcomeMatch || n.Outcome != NoveltyOutcomeReview {
		t.Fatalf("weak repeat with competing material_update should review: m=%+v n=%+v err=%v", m, n, err)
	}
	// Ablation option isolates the guard's effect.
	_, nDisabled, err := ClassifyJevWithOptions(context.Background(), weakRepeat, closeArticle, []JevCandidate{card}, JevClassifierOptions{DisableWeakRepeatGuard: true})
	if err != nil || nDisabled.Outcome != NoveltyOutcomeRepeat {
		t.Fatalf("ablation with disabled guard should keep repeat: %+v err=%v", nDisabled, err)
	}

	// 18904: context=0.50, repeat=0.50, material_update=0.00 must NOT go to review.
	equalNonAdvancing := &jevScripted{fn: func(_ string, _ []ChoiceQuestion) DecisionsResult {
		return DecisionsResult{Model: JevModel, Answers: []ChoiceAnswer{
			jevAnswer("decision", "topic:anthropic-ipo", map[string]float64{"topic:anthropic-ipo": 0.97, "new_candidate": 0.02, "review": 0.01}),
			jevAnswer("relation", NoveltyOutcomeContext, map[string]float64{"context": 0.50, "repeat": 0.50, "material_update": 0.0, "review": 0.0}),
			jevAnswer("official_change", "no", map[string]float64{"yes": 0.02, "no": 0.98}),
			jevAnswer("evidence", "summary_01", map[string]float64{"summary_01": 0.95, "review": 0.05}),
		}}
	}}
	m, n, err = ClassifyJev(context.Background(), equalNonAdvancing, commentArticle, []JevCandidate{card})
	if err != nil || m.Outcome != MatchOutcomeMatch || n.Outcome != NoveltyOutcomeContext {
		t.Fatalf("equal context/repeat with zero material_update must remain context: m=%+v n=%+v err=%v", m, n, err)
	}
}

func TestSelectSemanticFactsPreservesRelevantHistoricalFact(t *testing.T) {
	article := ArticleInput{
		Title:   "Выплаты вкладчикам ALTA Banka после отзыва лицензии",
		Summary: "Агентство уточнило порядок выплат после отзыва лицензии НБС.",
	}
	facts := []string{
		"Факт 5: обновлен график работы отделений.",
		"Факт 4: назначен временный администратор.",
		"Факт 3: опубликован список банков-агентов.",
		"Факт 2: открыт приём заявлений.",
		"Факт 1: запущен горячий телефон.",
		"НБС отозвал банковскую лицензию ALTA Banka и начал процедуру ликвидации.",
	}
	got := selectSemanticFacts(article, facts, 4)
	if len(got) != 4 {
		t.Fatalf("got %d facts, want 4", len(got))
	}
	if got[3] != facts[5] {
		t.Fatalf("expected relevant historical fact in slot 4, got %q", got[3])
	}
}

func TestJevFirstOfficialNoveltyThreshold(t *testing.T) {
	article := ArticleInput{ArticleID: 17376, Title: "Официальный отзыв лицензии", Summary: "Регулятор отозвал лицензию банка."}
	card := JevCandidate{Card: TopicCard{ID: "bank", Title: "Решение о лицензии"}, Status: LifecycleCandidate}
	for _, tc := range []struct {
		name, decision, official, outcome string
		relation                          float64
		cards                             []JevCandidate
	}{
		{"first official", "new_candidate", "yes", NoveltyOutcomeMaterialUpdate, .83, nil},
		{"below floor", "new_candidate", "yes", NoveltyOutcomeReview, .74, nil},
		{"without official confirmation", "new_candidate", "no", NoveltyOutcomeReview, .83, nil},
		{"existing unconfirmed card", "topic:bank", "yes", NoveltyOutcomeReview, .83, []JevCandidate{card}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &jevScripted{fn: func(input string, _ []ChoiceQuestion) DecisionsResult {
				if len(tc.cards) > 0 && !strings.Contains(input, "unconfirmed candidate; no confirmed facts yet") {
					t.Error("candidate without confirmed facts was not labeled")
				}
				op := map[string]float64{"yes": .99, "no": .01}
				if tc.official == "no" {
					op = map[string]float64{"yes": .01, "no": .99}
				}
				return DecisionsResult{Model: JevModel, Answers: []ChoiceAnswer{
					jevAnswer("decision", tc.decision, map[string]float64{tc.decision: .96, "review": .04}),
					jevAnswer("relation", "material_update", map[string]float64{"material_update": tc.relation, "review": 1 - tc.relation}),
					jevAnswer("official_change", tc.official, op),
					jevAnswer("evidence", "summary_01", map[string]float64{"summary_01": .98, "review": .02}),
				}}
			}}
			_, n, err := ClassifyJev(context.Background(), client, article, tc.cards)
			if err != nil || n.Outcome != tc.outcome || n.Confidence != tc.relation {
				t.Fatalf("novelty=%+v, error=%v, want %s", n, err, tc.outcome)
			}
		})
	}
}
