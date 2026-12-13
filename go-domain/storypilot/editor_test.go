package storypilot

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Exercise the provider boundary without requests or saved data.
func editorMock(t *testing.T, answer any) Ask {
	t.Helper()
	calls := 0
	t.Cleanup(func() {
		if calls != 1 {
			t.Fatalf("expected one request, got %d", calls)
		}
	})
	return func(ctx context.Context, instruction string, input any, schema map[string]any, output any, tokens int) error {
		calls++
		if instruction == "" || schema["type"] != "object" || schema["additionalProperties"] != false || tokens > 4500 {
			t.Fatal("invalid request")
		}
		b, err := json.Marshal(input)
		if err != nil || strings.Contains(string(b), "future-only") {
			t.Fatal("invalid or future input")
		}
		raw, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		return json.Unmarshal(raw, output)
	}
}

func TestStoryPilotMergeNeedsTwoGroupsAndEvidence(t *testing.T) {
	now := time.Unix(1000, 0)
	a := Article{ID: 2, At: now.Add(-time.Hour), Fact: "Назначены выборы президента.", Kind: "development"}
	b := Article{ID: 5, At: now.Add(-time.Minute), Fact: "Объявлено о выдвижении кандидата.", Kind: "development"}
	current := Article{ID: 6, At: now, Summary: "Кандидат снялся с президентских выборов."}
	future := Article{ID: 7, At: now.Add(time.Hour), Fact: "future-only", Kind: "development"}
	groups := []Topic{{ID: 1, Events: []Article{a}}, {ID: 3, Events: []Article{b, future}}}
	base := Decision{Parent: 2, Merge: 3, Reason: "Снятие кандидатуры на этих выборах", Evidence: []int64{2, 5}, Fact: current.Summary, Kind: "development", Confidence: "confirmed"}
	run := func(t *testing.T, d Decision) Decision {
		got, err := classify(t.Context(), editorMock(t, d), current, []Article{a, future}, groups)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := run(t, base); got.Review || got.Parent != 2 || got.Merge != 3 {
		t.Fatal("expected evidence-backed merge")
	}
	for name, change := range map[string]func(*Decision){
		"unknown parent":     func(d *Decision) { d.Parent = 77 },
		"future parent":      func(d *Decision) { d.Parent = 7 },
		"no explanation":     func(d *Decision) { d.Reason = " " },
		"cycle":              func(d *Decision) { d.Merge = 1 },
		"one side only":      func(d *Decision) { d.Evidence = []int64{2, 2} },
		"invented evidence":  func(d *Decision) { d.Evidence = []int64{2, 5, 99} },
		"ambiguous incident": func(d *Decision) { d.Review = true },
		"uncertain":          func(d *Decision) { d.Confidence = "uncertain" },
	} {
		t.Run(name, func(t *testing.T) {
			d := base
			change(&d)
			if got := run(t, d); !got.Review || got.Merge != 0 || got.Parent != 0 || got.Corrects != 0 {
				t.Fatal("unsafe auto-link")
			}
		})
	}
}

func TestStoryPilotCorrectionRequiresExplicitSameMetric(t *testing.T) {
	a := Article{ID: 1, Fact: "Спасли 48 человек.", Kind: "development", Metric: "rescued", Protected: true}
	for _, tt := range []struct {
		title, metric string
		accept        bool
	}{
		{"МВД исправило ошибку в числе спасённых", "rescued", true},
		{"МВД опровергло слух о закрытии дороги. Спасены 52 человека.", "rescued", false},
		{"Новые данные о числе спасённых", "rescued", false},
		{"Исправлена сводка об обращениях", "medical_visits", false},
	} {
		t.Run(tt.title, func(t *testing.T) {
			d := Decision{Kind: "development", Parent: 1, Corrects: 1, Fact: tt.title, Metric: tt.metric, Confidence: "confirmed"}
			got, err := classify(t.Context(), editorMock(t, d), Article{ID: 2, Title: tt.title}, []Article{a}, []Topic{{ID: 1, Events: []Article{a}}})
			if err != nil || got.Review == tt.accept || got.Protected != tt.accept || (got.Corrects == 1) != tt.accept {
				t.Fatal("incorrect correction handling")
			}
		})
	}
}

func TestStoryPilotEditorialGuard(t *testing.T) {
	now := time.Unix(700, 0)
	events := []Article{
		{ID: 1, Kind: "development", Fact: "Спасены 48 человек", Protected: true},
		{ID: 2, Kind: "development", Fact: "Возвращаться не рекомендуют", Protected: true},
		{ID: 3, Kind: "development", Fact: "Причины выясняют"},
		{ID: 4, Kind: "development", Fact: "Поступили средства на восстановление"},
		{ID: 5, Kind: "development", Fact: "Открыта запись на получение помощи"},
		{ID: 6, Kind: "development", Fact: "Выделены материалы для строительства"},
		{ID: 7, Kind: "development", Fact: "future-only", Protected: true},
	}
	for i := range events {
		events[i].At = now.Add(time.Duration(i-5) * time.Minute)
	}
	old := Version{Keys: []int64{1, 2, 3}, At: events[2].At, Issues: []Issue{{Name: "Возвращение", Text: events[1].Fact, Source: 2}, {Name: "Расследование", Text: events[2].Fact, Source: 3}}}
	topic := Topic{ID: 1, Events: events, Versions: []Version{old}}
	draft := editionDraft{Version: Version{Title: "Заголовок", Intro: "Начало истории", Status: "Выделено финансирование", Keys: []int64{6, 4, 5}, Issues: []Issue{{Name: "Помощь", Text: events[3].Fact, Source: 4}}}}
	got, err := edit(t.Context(), editorMock(t, draft), topic, now)
	if err != nil || !got.At.Equal(now) || !slices.Equal(got.Keys, []int64{1, 2, 4, 5, 6}) || !strings.Contains(got.Reason, "Восстановлено") {
		t.Fatalf("missing evidence %v %v", err, got.Keys)
	}
	if len(got.Issues) != 3 || !slices.Equal(got.Issues[:2], old.Issues) {
		t.Fatal("prior issues displaced")
	}
	merged := topic
	merged.Inherited = []Issue{{Name: "Проверка", Text: events[0].Fact, Source: 1}}
	combined, err := edit(t.Context(), editorMock(t, draft), merged, now)
	if err != nil || !slices.Contains(combined.Issues, merged.Inherited[0]) || !slices.Equal(combined.Issues[:2], old.Issues) {
		t.Fatal("merged questions displaced", err)
	}
	merged.Inherited[0].Name = old.Issues[0].Name
	combined, err = edit(t.Context(), editorMock(t, draft), merged, now)
	if err != nil || len(combined.Issues) != 4 || combined.Issues[2].Name == old.Issues[0].Name {
		t.Fatal("ambiguous issue lost")
	}
	detached := topic
	history := old
	history.Members = []int64{1, 2, 3, 99}
	history.Issues = append(append([]Issue(nil), old.Issues...), Issue{Name: "Detached", Source: 99})
	detached.Versions = []Version{history}
	clean, err := edit(t.Context(), editorMock(t, draft), detached, now)
	if err != nil || len(clean.Issues) != 3 || len(detached.Versions[0].Issues) != 3 {
		t.Fatal("detached evidence leaked")
	}
	for name, change := range map[string]func(*editionDraft){
		"stronger claim":   func(d *editionDraft) { d.Title = "Жителям нельзя возвращаться" },
		"future key":       func(d *editionDraft) { d.Keys = []int64{7, 6, 4} },
		"duplicate":        func(d *editionDraft) { d.Keys = []int64{5, 5, 6} },
		"ungrounded issue": func(d *editionDraft) { d.Issues = []Issue{{Name: "Помощь", Text: "Данные", Source: 42}} },
		"stale update": func(d *editionDraft) {
			d.Issues = []Issue{{Name: "Расследование", Text: "Данные", Source: 1}}
		},
		"model holds": func(d *editionDraft) { d.Hold = true },
	} {
		t.Run(name, func(t *testing.T) {
			d := draft
			change(&d)
			if _, err := edit(t.Context(), editorMock(t, d), topic, now); !errors.Is(err, ErrHold) {
				t.Fatal("expected hold")
			}
		})
	}
	events[1].SupersededBy = 6
	if _, err := edit(t.Context(), editorMock(t, draft), topic, now); !errors.Is(err, ErrHold) {
		t.Fatal("superseded issue retained")
	}
	draft.Issues = []Issue{{Name: "Возвращение", Text: "Рекомендация изменена", Source: 6}}
	got, err = edit(t.Context(), editorMock(t, draft), topic, now)
	if err != nil || slices.Contains(got.Keys, 2) || got.Issues[0].Source != 6 || old.Issues[0].Source != 2 {
		t.Fatal("invalid correction or mutated previous edition")
	}
}

func TestStoryPilotInsufficientEvidenceSkipsRequest(t *testing.T) {
	if _, err := edit(t.Context(), nil, Topic{Events: []Article{{ID: 1, Kind: "development"}, {ID: 2, Kind: "development"}, {ID: 3, Kind: "duplicate"}}}, time.Now()); !errors.Is(err, ErrHold) {
		t.Fatal("expected hold before requesting editorial work")
	}
}
