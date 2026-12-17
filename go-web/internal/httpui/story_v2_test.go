package httpui

import (
	"encoding/json"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
	"testing"
)

func TestVersionedStoryRating(t *testing.T) {
	vote := -1
	r := repositories.Rating{Revision: "stories-1", Client: "1.2.24", Platform: "ios", Story: 12, Installation: "ad207187-0e60-46fc-83d1-527667838be6", Vote: &vote, Reason: "missing"}
	if !validRating(r) {
		t.Fatal("valid story")
	}
	r.Article = 3
	if validRating(r) {
		t.Fatal("story reason for article")
	}
	r.Reason = "duplicate"
	if !validRating(r) {
		t.Fatal("valid article")
	}
	vote = 0
	if validRating(r) {
		t.Fatal("undo with reason")
	}
	r.Reason = ""
	if !validRating(r) {
		t.Fatal("valid undo")
	}
	r.Vote = nil
	if validRating(r) {
		t.Fatal("missing vote")
	}
}
func TestOldEditionWireUnaffected(t *testing.T) {
	old := storyEdition{Version: "1", Cards: []storyCard{}}
	b, _ := json.Marshal(old)
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m["version"] != "1" || m["feedback"] != nil || m["revision"] != nil {
		t.Fatal("v1 changed")
	}
	b, _ = json.Marshal(readerEdition{storyEdition: storyEdition{Version: "2"}, Cards: []readerCard{{storyCard: storyCard{ID: 10}, Events: []readerEvent{{storyEvent: storyEvent{ID: 30}, EventID: 20}}}}})
	var wire struct {
		Cards []struct {
			ID     int
			Events []struct {
				ID    int
				Event int `json:"event_id"`
			}
		}
	}
	if json.Unmarshal(b, &wire) != nil || len(wire.Cards) != 1 || wire.Cards[0].ID != 10 || len(wire.Cards[0].Events) != 1 || wire.Cards[0].Events[0].ID != 30 || wire.Cards[0].Events[0].Event != 20 {
		t.Fatal("v2 shape")
	}
}

func TestSerbianStoryWithoutTranslatedRoot(t *testing.T) {
	rows := []repositories.EditionRow{
		{ID: 101, Story: 101, Event: 101, Seq: 1, Day: "2026-12-16", Hour: "09:00"},
		{ID: 102, Story: 101, Event: 101, Seq: 2, Day: "2026-12-16", Hour: "09:10"},
		{ID: 103, Story: 101, Event: 101, Seq: 3, Day: "2026-12-16", Hour: "09:20"},
		{ID: 104, Story: 101, Event: 104, Seq: 4, Day: "2026-12-16", Hour: "10:00"},
	}
	// The Serbian read has no translation of the root article 101.
	pubs := map[int64]repositories.StoryPublication{102: {Title: "Drugi"}, 103: {Title: "Treći"}, 104: {Title: "Četvrti"}}
	d := repositories.Edition{Day: "2026-12-16", Rows: rows}
	out := buildReaderEdition(d, pubs, "sr-Latn", true)
	if len(out.Cards) != 1 {
		t.Fatalf("cards: %d", len(out.Cards))
	}
	c := out.Cards[0]
	if c.ID != 101 || c.Title != "Drugi" || c.Status != "Četvrti" {
		t.Fatalf("card: %+v", c.storyCard)
	}
	want := []struct {
		id, event int64
		kind      string
	}{{102, 102, "development"}, {103, 102, "duplicate"}, {104, 104, "development"}}
	if len(c.Events) != len(want) {
		t.Fatalf("events: %+v", c.Events)
	}
	for i, w := range want {
		e := c.Events[i]
		if e.ID != w.id || e.EventID != w.event || e.Kind != w.kind {
			t.Fatalf("event %d: %+v", i, e)
		}
	}
	// Russian keeps requiring the root publication.
	if ru := buildReaderEdition(d, pubs, "ru", true); len(ru.Cards) != 0 {
		t.Fatal("russian card without its root")
	}
}

func TestStoryNameReplacesFirstTitle(t *testing.T) {
	rows := []repositories.EditionRow{
		{ID: 201, Story: 201, Event: 201, Seq: 1, Day: "2026-12-16", Hour: "09:00"},
		{ID: 202, Story: 201, Event: 202, Seq: 2, Day: "2026-12-16", Hour: "10:00"},
		{ID: 301, Story: 301, Event: 301, Seq: 3, Day: "2026-12-16", Hour: "11:00"},
		{ID: 302, Story: 301, Event: 302, Seq: 4, Day: "2026-12-16", Hour: "12:00"},
	}
	pubs := map[int64]repositories.StoryPublication{201: {Title: "Жителей призвали отойти от окон"}, 202: {Title: "ЕС выделит помощь"}, 301: {Title: "Первая"}, 302: {Title: "Последняя"}}
	d := repositories.Edition{Day: "2026-12-16", Rows: rows, Names: map[int64]string{201: "Взрывы на заводе в Бариче"}}
	out := buildReaderEdition(d, pubs, "ru", true)
	if len(out.Cards) != 2 {
		t.Fatalf("cards: %d", len(out.Cards))
	}
	if c := out.Cards[0]; c.Title != "Взрывы на заводе в Бариче" || c.Status != "ЕС выделит помощь" {
		t.Fatalf("named card: %+v", c.storyCard)
	}
	// A story without a name keeps its first publication's title.
	if c := out.Cards[1]; c.Title != "Первая" || c.Status != "Последняя" {
		t.Fatalf("unnamed card: %+v", c.storyCard)
	}
}
