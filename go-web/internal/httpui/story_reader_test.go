package httpui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
)

type storyFake struct{ *fakeReader }

func (storyFake) PublicStoryEdition(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage(`{"version":"1","run":1,"day":"2026-03-06","days":["2026-03-06"],"items":[{"id":1,"d":"2026-03-06","t":"private"},{"id":2,"d":"2026-03-06","brief":"private"},{"id":3,"d":"2026-03-05"}],"cards":[{"id":1,"d":"2026-03-06","reason":"private","events":[{"id":1},{"id":3}]},{"id":2,"d":"2026-03-06","t":"private","events":[{"id":1},{"id":2}]}],"links":[{"data":"private"}]}`), nil
}
func (storyFake) StoryPublications(context.Context, []int64) (map[int64]repositories.StoryPublication, error) {
	return map[int64]repositories.StoryPublication{1: {Title: "public"}, 3: {Title: "history"}}, nil
}
func TestPublicStoryEdition(t *testing.T) {
	f := storyFake{&fakeReader{}}
	m := http.NewServeMux()
	testHandler(f).RegisterStoryReader(m, f)
	for q, want := range map[string]int{"locale=ru": 200, "date=2026-03-06": 200, "date=2026-03-07": 503, "locale=sr-Latn": 404, "date=2026-02-30": 400, "run=1": 400, "locale=ru&locale=ru": 400, "date=2026-03-06&date=2026-03-06": 400} {
		w := request(m, "GET", "/api/public/stories?"+q)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body)
		}
		if want == 200 {
			var ed storyEdition
			if json.Unmarshal(w.Body.Bytes(), &ed) != nil || len(ed.Items) != 2 || ed.Items[0].Title != "public" || ed.Items[1].ID != 3 || len(ed.Cards) != 1 || ed.Cards[0].ID != 1 || len(ed.Links) != 0 {
				t.Fatal(w.Body)
			}
		}
	}
}

func TestLegacyStoriesPageRedirectsToCurrentReader(t *testing.T) {
	f := storyFake{&fakeReader{}}
	m := http.NewServeMux()
	h := testHandler(&localizedStoryFake{storyFake: f})
	h.Register(m)
	h.RegisterStoryReader(m, f)
	for path, want := range map[string]string{
		"/stories":               "/stories?edition=2",
		"/stories?story_id=7":    "/stories?edition=2&story_id=7",
		"/sr/stories?story_id=7": "/sr/stories?edition=2&story_id=7",
	} {
		w := request(m, "GET", path)
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != want {
			t.Errorf("%s: status %d location %q, want 301 %q", path, w.Code, w.Header().Get("Location"), want)
		}
	}
}
