package httpui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/backend"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
)

type storyEditionReader interface {
	PublicStoryEdition(context.Context, string) (json.RawMessage, error)
}
type storyPublications interface {
	StoryPublications(context.Context, []int64) (map[int64]repositories.StoryPublication, error)
}

type storyItem struct {
	ID       int64  `json:"id"`
	Date     string `json:"d"`
	Hour     string `json:"h"`
	Seq      int64  `json:"n"`
	Title    string `json:"t"`
	Source   string `json:"src"`
	Brief    string `json:"brief,omitempty"`
	Category string `json:"category,omitempty"`
	Photo    string `json:"photo,omitempty"`
}
type storyEvent struct {
	ID   int64  `json:"id"`
	Kind string `json:"k"`
	Fact string `json:"f"`
}
type storyCard struct {
	ID     int64        `json:"id"`
	Date   string       `json:"d"`
	Title  string       `json:"t"`
	Intro  string       `json:"intro"`
	Status string       `json:"status"`
	Keys   []int64      `json:"keys"`
	Events []storyEvent `json:"events"`
}
type storyEdition struct {
	Version string      `json:"version"`
	Run     int64       `json:"run"`
	Day     string      `json:"day"`
	Days    []string    `json:"days"`
	Cards   []storyCard `json:"cards"`
	Items   []storyItem `json:"items"`
	Links   []struct{}  `json:"links"`
}

func (h *Handler) RegisterStoryReader(mux *http.ServeMux, source storyEditionReader) {
	mux.HandleFunc("GET /stories", redirectLegacySerbian(h.storyPage))
	// Bound concurrent archive work independently of the live feed.
	slots := make(chan struct{}, 3)
	mux.HandleFunc("GET /api/public/stories", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		q, err := url.ParseQuery(r.URL.RawQuery)
		locale := q.Get("locale")
		if err != nil || len(r.URL.RawQuery) > 128 || !onlyQueryKeys(r, "date", "locale") || len(q["locale"]) > 1 || q.Has("locale") && locale != "ru" && locale != "sr-Latn" {
			writeDigestAPIError(w, 400, "invalid_request")
			return
		}
		day := q.Get("date")
		if q.Has("date") {
			if _, err := time.Parse(time.DateOnly, day); err != nil || len(q["date"]) != 1 {
				writeDigestAPIError(w, 400, "invalid_request")
				return
			}
		}
		if locale == "sr-Latn" {
			writeDigestAPIError(w, 404, "edition_unavailable")
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.Header().Set("Retry-After", "5")
			writeDigestAPIError(w, 503, "busy")
			return
		}
		reader, ok := h.cfg.Reader.(storyPublications)
		if !ok || source == nil {
			writeDigestAPIError(w, 503, "unavailable")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		raw, err := source.PublicStoryEdition(ctx, day)
		if err != nil {
			var api *backend.APIError
			if errors.As(err, &api) && api.Status == 404 {
				writeDigestAPIError(w, 404, "edition_unavailable")
				return
			}
			writeDigestAPIError(w, 503, "unavailable")
			return
		}
		var ed storyEdition
		if json.Unmarshal(raw, &ed) != nil || ed.Version != "1" || ed.Run <= 0 || ed.Day == "" || day != "" && ed.Day != day || len(ed.Items) > 15000 || len(ed.Days) == 0 {
			writeDigestAPIError(w, 503, "unavailable")
			return
		}
		ids := make([]int64, 0, len(ed.Items))
		for _, item := range ed.Items {
			ids = append(ids, item.ID)
		}
		pub, err := reader.StoryPublications(ctx, ids)
		if err != nil {
			writeDigestAPIError(w, 503, "unavailable")
			return
		}
		ed.project(pub)
		writeJSON(w, 200, ed)
	})
}

func (ed *storyEdition) project(pub map[int64]repositories.StoryPublication) {
	ed.Links = []struct{}{}
	seen := make(map[int64]bool, len(ed.Items))
	for _, a := range ed.Items {
		if _, ok := pub[a.ID]; ok && a.Date <= ed.Day {
			seen[a.ID] = true
		}
	}
	used := make(map[int64]bool)
	cards := make([]storyCard, 0, len(ed.Cards))
	for _, c := range ed.Cards {
		valid := c.Date == ed.Day && len(c.Events) > 1
		for _, event := range c.Events {
			if !seen[event.ID] {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		for _, event := range c.Events {
			used[event.ID] = true
		}
		cards = append(cards, c)
	}
	ed.Cards = cards
	items := make([]storyItem, 0, len(ed.Items))
	for _, i := range ed.Items {
		if !seen[i.ID] || i.Date != ed.Day && !used[i.ID] {
			continue
		}
		a := pub[i.ID]
		i.Title, i.Source, i.Brief, i.Photo, i.Category = a.Title, a.Source, a.Summary, a.Photo, a.Category
		items = append(items, i)
	}
	ed.Items = items
}

func (h *Handler) storyPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("edition") == "2" {
		// The versioned reader lives inside the site's shared layout.
		title := "Сюжеты"
		if locale, _ := requestLocale(r); locale == "sr-Latn" {
			title = "Priče"
		}
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		h.renderPage(w, r, "public/stories_v2.html", map[string]any{
			"Title": title, "Page": "stories",
			"StoryCSS": h.assetURL("css/story-edition.css"), "StoryJS": h.assetURL("js/stories.js"),
			"Placeholders": []int{1, 2, 3, 4},
		})
		return
	}
	data, err := os.ReadFile(filepath.Join(h.cfg.TemplatesDir, "public", "stories.html"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	for _, asset := range []string{"css/stories.css", "js/stories.js"} {
		data = bytes.ReplaceAll(data, []byte("/static/"+asset), []byte(h.assetURL(asset)))
	}
	// The reader script takes its language from the document; /sr/stories is Serbian.
	if hasSerbianPath(r) {
		data = bytes.Replace(data, []byte(`<html lang="ru">`), []byte(`<html lang="sr-Latn">`), 1)
	}
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}
