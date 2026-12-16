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
