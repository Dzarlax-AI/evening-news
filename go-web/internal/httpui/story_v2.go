package httpui

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/auth"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
	"github.com/Dzarlax-AI/evening-news/go-web/internal/transport"
	"github.com/jackc/pgx/v5"
	"io"
	"mime"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type editionHandler struct {
	db      *repositories.Postgres
	proxies []*net.IPNet
	limiter *ipWindowLimiter
}

func (h *Handler) RegisterStoryEditions(mux *http.ServeMux, service *auth.Service, db *repositories.Postgres, cidrs []string) {
	e := &editionHandler{db: db, limiter: newIPWindowLimiter(30, time.Minute, nil)}
	for _, s := range cidrs {
		if _, n, err := net.ParseCIDR(s); err == nil {
			e.proxies = append(e.proxies, n)
		}
	}
	slots := make(chan struct{}, 3)
	mux.HandleFunc("GET /api/public/v2/stories", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			writeDigestAPIError(w, 503, "busy")
			return
		}
		e.public(w, r)
	})
	mux.HandleFunc("GET /api/public/v2/stories/matches", e.matches)
	mux.HandleFunc("POST /api/public/v2/stories/feedback", e.feedback)
	for _, path := range []string{"story-editions", "story-editions/{id}", "story-ratings"} {
		mux.Handle("GET /api/v1/"+path, RequireAPIAdmin(service, http.HandlerFunc(e.admin)))
	}
}
func storyNumber(s string, def int64) int64 {
	if s == "" {
		return def
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}
func editionQuery(r *http.Request, keys ...string) bool {
	if len(r.URL.RawQuery) > 1024 || !onlyQueryKeys(r, keys...) {
		return false
	}
	for k, v := range r.URL.Query() {
		if len(v) != 1 {
			return false
		}
		switch k {
		case "from", "to", "as_of", "date":
			if _, err := time.Parse(time.DateOnly, v[0]); err != nil {
				return false
			}
		}
	}
	return true
}
func editionError(w http.ResponseWriter, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		writeDigestAPIError(w, 404, "edition_unavailable")
	} else {
		writeDigestAPIError(w, 503, "unavailable")
	}
}

type readerEvent struct {
	storyEvent
	EventID int64 `json:"event_id"`
}
type readerCard struct {
	storyCard
	Events []readerEvent `json:"events"`
}
type readerEdition struct {
	storyEdition
	Revision string       `json:"revision"`
	Feedback bool         `json:"feedback"`
	Total    int          `json:"total"`
	Cards    []readerCard `json:"cards"`
}

func (e *editionHandler) public(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	aid, sid, key := storyNumber(q.Get("article_id"), 0), storyNumber(q.Get("story_id"), 0), storyNumber(q.Get("key"), 0)
	limit, offset := storyNumber(q.Get("limit"), 0), storyNumber(q.Get("offset"), 0)
	top := q.Get("order") == "top"
	if !editionQuery(r, "locale", "date", "article_id", "story_id", "key", "limit", "offset", "order") || q.Has("order") && (!top || limit == 0) || aid < 0 || sid < 0 || aid > 0 && sid > 0 || key < 0 || q.Has("key") && key == 0 || key > 0 && (aid > 0 || sid > 0) || q.Has("story_id") && sid == 0 || q.Has("article_id") && aid == 0 || offset < 0 || offset > 1000000 || limit < 0 || limit > 100 || q.Has("limit") && limit == 0 || offset > 0 && limit == 0 || limit > 0 && (aid > 0 || sid > 0 || key > 0) {
		writeDigestAPIError(w, 400, "invalid_request")
		return
	}
	locale := q.Get("locale")
	if locale == "" {
		locale = "ru"
	}
	if locale != "ru" && locale != "sr-Latn" {
		writeDigestAPIError(w, 404, "edition_unavailable")
		return
	}
	ctx := repositories.WithPublicLocale(r.Context(), locale)
	if top {
		ctx = repositories.WithTopStories(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var d repositories.Edition
	var err error
	// The key is resolved outside the edition snapshot. If an edition was
	// activated in between, the root may be gone: resolve and read once more.
	for attempt := 0; ; attempt++ {
		if key > 0 {
			root, rerr := e.db.ResolveStoryKey(ctx, key)
			if rerr != nil {
				editionError(w, rerr)
				return
			}
			sid = root
		}
		d, err = e.db.ReadEdition(ctx, q.Get("date"), aid, sid, limit, offset)
		if key == 0 || attempt == 1 || !errors.Is(err, pgx.ErrNoRows) {
			break
		}
	}
	if err != nil {
		editionError(w, err)
		return
	}
	ids := make([]int64, 0, len(d.Rows))
	for _, x := range d.Rows {
		ids = append(ids, x.ID)
	}
	pubs, err := e.db.StoryPublications(ctx, ids)
	if err != nil {
		editionError(w, err)
		return
	}
	out := buildReaderEdition(d, pubs, locale, limit > 0 || aid > 0 || sid > 0)
	if (aid > 0 || sid > 0) && len(out.Cards) == 0 {
		editionError(w, pgx.ErrNoRows)
		return
	}
	if aid > 0 {
		if _, ok := pubs[aid]; !ok {
			editionError(w, pgx.ErrNoRows)
			return
		}
	}
	writeJSON(w, 200, out)
}

var installationPattern = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
var releasePattern = regexp.MustCompile("^[A-Za-z0-9._+-]{1,64}$")

func validRating(v repositories.Rating) bool {
	if v.Platform != "ios" && v.Platform != "web" && v.Platform != "android" {
		return false
	}
	if !installationPattern.MatchString(v.Installation) || !releasePattern.MatchString(v.Client) || !releasePattern.MatchString(v.Revision) || v.Story <= 0 || v.Article < 0 || v.Vote == nil || *v.Vote < -1 || *v.Vote > 1 {
		return false
	}
	if v.Reason == "" {
		return true
	}
	if *v.Vote != -1 {
		return false
	}
	if v.Article == 0 {
		return v.Reason == "missing" || v.Reason == "unhelpful"
	}
	return v.Reason == "wrong_story" || v.Reason == "wrong_event" || v.Reason == "duplicate"
}
func (e *editionHandler) feedback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	site := r.Header.Get("Sec-Fetch-Site")
	if hasCrossSiteOrigin(r) || site != "" && site != "same-origin" {
		writeDigestAPIError(w, 403, "forbidden")
		return
	}
	ip, ok := transport.CanonicalClientIP(r, e.proxies)
	if !ok {
		writeDigestAPIError(w, 400, "invalid_request")
		return
	}
	if ok, _ := e.limiter.Allow(ip.String()); !ok {
		writeDigestAPIError(w, 429, "rate_limited")
		return
	}
	typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var v repositories.Rating
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if typ != "application/json" || dec.Decode(&v) != nil || dec.Decode(&struct{}{}) != io.EOF || !validRating(v) {
		writeDigestAPIError(w, 400, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	if err := e.db.RateEdition(ctx, v); err != nil {
		editionError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (e *editionHandler) admin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	off, id := storyNumber(q.Get("offset"), 0), storyNumber(r.PathValue("id"), 0)
	if !editionQuery(r, "q", "revision", "from", "to", "as_of", "platform", "offset", "sort", "group") || off < 0 || off > 1000000 || id < 0 || r.PathValue("id") != "" && id == 0 || q.Get("to") != "" && q.Get("from") > q.Get("to") || q.Get("as_of") != "" && max(q.Get("from"), q.Get("to")) > q.Get("as_of") {
		writeDigestAPIError(w, 400, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	data, err := e.db.EditionReport(ctx, q, id, off, r.URL.Path == "/api/v1/story-ratings")
	if err != nil {
		editionError(w, err)
		return
	}
	writeJSON(w, 200, data)
}
func (e *editionHandler) matches(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ids := []int64{}
	locale := r.URL.Query().Get("locale")
	if !editionQuery(r, "ids", "locale") || locale != "" && locale != "ru" && locale != "sr-Latn" {
		writeDigestAPIError(w, 400, "invalid_request")
		return
	}
	if locale == "" {
		locale = "ru"
	}
	for _, s := range strings.Split(r.URL.Query().Get("ids"), ",") {
		n := storyNumber(s, 0)
		if n <= 0 || len(ids) >= 100 {
			writeDigestAPIError(w, 400, "invalid_request")
			return
		}
		ids = append(ids, n)
	}
	ctx, cancel := context.WithTimeout(repositories.WithPublicLocale(r.Context(), locale), 4*time.Second)
	defer cancel()
	data, err := e.db.EditionMatches(ctx, ids)
	if err != nil {
		editionError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"matches": data})
}

// buildReaderEdition groups edition rows into story cards. focused requests
// (catalog pages and single stories) keep only multi-publication stories.
func buildReaderEdition(d repositories.Edition, pubs map[int64]repositories.StoryPublication, locale string, focused bool) readerEdition {
	out := readerEdition{storyEdition: storyEdition{Version: "2", Run: d.Run, Day: d.Day, Days: d.Days, Items: []storyItem{}, Links: []struct{}{}}, Revision: d.Revision, Feedback: d.Feedback, Total: d.Total, Cards: []readerCard{}}
	groups := map[int64][]repositories.EditionRow{}
	var order []int64
	for _, x := range d.Rows {
		if _, ok := pubs[x.ID]; !ok {
			continue
		}
		if len(groups[x.Story]) == 0 {
			order = append(order, x.Story)
		}
		groups[x.Story] = append(groups[x.Story], x)
	}
	for _, root := range order {
		rows := groups[root]
		// Serbian stories may lack a translated root article: the first translated
		// publication then heads the card, and the story keeps its ID.
		multi := len(rows) > 1 && (rows[0].ID == root || locale != "ru")
		if !multi && focused {
			continue
		}
		head := pubs[rows[0].ID]
		standIn := map[int64]int64{}
		title := head.Title
		if name := d.Names[root]; name != "" {
			title = name
		}
		key := root
		if k := d.Keys[root]; k > 0 {
			key = k
		}
		c := readerCard{storyCard: storyCard{ID: root, Key: key, Aliases: d.Aliases[key], Date: d.Day, Title: title, Intro: head.Summary, Status: pubs[rows[len(rows)-1].ID].Title, Keys: []int64{}}}
		for _, x := range rows {
			if !multi && x.Day != d.Day {
				continue
			}
			p := pubs[x.ID]
			out.Items = append(out.Items, storyItem{ID: x.ID, Date: x.Day, Hour: x.Hour, Seq: x.Seq, Title: p.Title, Source: p.Source, Brief: p.Summary, Category: p.Category, Photo: p.Photo})
			// An event whose own publication is unavailable (untranslated) is
			// represented by its first available publication, shared by all of them.
			event := x.Event
			if _, ok := pubs[event]; !ok {
				if stand, ok := standIn[event]; ok {
					event = stand
				} else {
					standIn[event] = x.ID
					event = x.ID
				}
			}
			kind := "development"
			if event != x.ID {
				kind = "duplicate"
			} else {
				c.Keys = append(c.Keys, x.ID)
			}
			c.Events = append(c.Events, readerEvent{storyEvent{x.ID, kind, p.Title}, event})
		}
		if multi {
			out.Cards = append(out.Cards, c)
		}
	}
	return out
}
