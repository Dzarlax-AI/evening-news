package webbackend

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storylibrary"
)

func parseLibraryQuery(raw, pathID string) (storylibrary.Query, bool) {
	var q storylibrary.Query
	if len(raw) > 4096 {
		return q, false
	}
	params, err := url.ParseQuery(raw)
	if err != nil {
		return q, false
	}
	if pathID == "" && len(params) == 1 && len(params["group"]) == 1 && params.Get("group") == "proposals" {
		q.Group = "proposals"
		return q, true
	}
	if pathID != "" {
		q.ID, err = strconv.ParseInt(pathID, 10, 64)
		if err != nil || q.ID < 1 || pathID[0] == '+' {
			return q, false
		}
	}
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		return q, false
	}
	for name, values := range params {
		if len(values) != 1 || (q.ID != 0 && name != "as_of") || name == "id" {
			return q, false
		}
		switch name {
		case "as_of", "from", "to":
			t, err := time.ParseInLocation(time.DateOnly, values[0], loc)
			if err != nil || t.Year() < 1 {
				return q, false
			}
			switch name {
			case "as_of":
				q.Before = t.AddDate(0, 0, 1)
			case "from":
				q.From = t
			case "to":
				q.Until = t.AddDate(0, 0, 1)
			}
			params.Del(name)
		case "group":
			if values[0] == "revived" {
				q.Group = "revived"
				params.Del(name)
			}
		}
	}
	if !q.From.IsZero() && (!q.Until.IsZero() && !q.From.Before(q.Until) || !q.Before.IsZero() && !q.From.Before(q.Before)) {
		return q, false
	}
	base, ok := parseArchiveQuery(params.Encode())
	q.Offset, q.Search = base.Offset, base.Search
	if q.Group == "" {
		q.Group = base.Group
	}
	return q, ok
}

func (s *Server) storyLibraryRead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	query, ok := parseLibraryQuery(r.URL.RawQuery, r.PathValue("storyID"))
	if !ok {
		reject(w, 422, "Invalid query")
		return
	}
	if s.Pool == nil {
		reject(w, 503, "Library unavailable")
		return
	}
	var data []byte
	var err error
	if query.Group == "proposals" {
		data, err = storylibrary.Proposals(r.Context(), s.Pool)
	} else {
		data, err = storylibrary.Report(r.Context(), s.Pool, query)
	}
	if err != nil {
		rejectLibrary(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func (s *Server) storyLibraryReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	id, err := strconv.ParseUint(r.PathValue("storyID"), 10, 63)
	var req storylibrary.ReviewRequest
	data := readAll(r)
	if err != nil || id == 0 || r.URL.RawQuery != "" || len(data) > 2048 || decodeObject(data, &req) != nil || !req.Valid() {
		reject(w, 422, "Invalid review")
		return
	}
	if s.Pool == nil {
		reject(w, 503, "Library unavailable")
		return
	}
	if err := storylibrary.Review(r.Context(), s.Pool, int64(id), req); err != nil {
		rejectLibrary(w, err)
		return
	}
	write(w, 200, map[string]bool{"ok": true})
}

func rejectLibrary(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storylibrary.ErrMissing):
		reject(w, 404, "Story not found")
	case errors.Is(err, storylibrary.ErrConflict):
		reject(w, 409, "Story changed or action unavailable")
	default:
		reject(w, 503, "Library unavailable")
	}
}

func (s *Server) publicStoryEdition(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(params) > 0 && (len(params) != 1 || len(params["date"]) != 1) {
		reject(w, 400, "Invalid query")
		return
	}
	day := params.Get("date")
	if len(params) > 0 {
		if _, err := time.Parse(time.DateOnly, day); err != nil {
			reject(w, 400, "Invalid date")
			return
		}
	}
	if s.Pool == nil {
		reject(w, 503, "Library unavailable")
		return
	}
	data, err := storylibrary.PublicEdition(r.Context(), s.Pool, day)
	if err != nil {
		rejectLibrary(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}
