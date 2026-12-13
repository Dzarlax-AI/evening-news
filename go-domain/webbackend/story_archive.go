package webbackend

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

func parseArchiveQuery(raw string) (storypilot.ArchiveQuery, bool) {
	var q storypilot.ArchiveQuery
	if len(raw) > 4096 {
		return q, false
	}
	params, err := url.ParseQuery(raw)
	if err != nil {
		return q, false
	}
	for key, values := range params {
		if len(values) != 1 {
			return q, false
		}
		value := values[0]
		switch key {
		case "group":
			switch value {
			case "ready", "forming", "review", "single", "merged":
				q.Group = value
			default:
				return q, false
			}
		case "q":
			if !utf8.ValidString(value) || utf8.RuneCountInString(value) > 200 || strings.ContainsRune(value, 0) {
				return q, false
			}
			q.Search = value
		case "id", "offset":
			n, err := strconv.ParseUint(value, 10, 63)
			if err != nil || (key == "id" && n == 0) {
				return q, false
			}
			if key == "id" {
				q.ID = int64(n)
			} else {
				q.Offset = int64(n)
			}
		default:
			return q, false
		}
	}
	return q, true
}

func (s *Server) storyArchiveRead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	query, ok := parseArchiveQuery(r.URL.RawQuery)
	if !ok {
		reject(w, 422, "Invalid query")
		return
	}
	if s.Pool == nil {
		reject(w, 503, "Archive unavailable")
		return
	}
	data, err := storypilot.ArchiveReport(r.Context(), s.Pool, query)
	if errors.Is(err, storypilot.ErrArchiveTopicNotFound) {
		reject(w, 404, "Story not found")
		return
	}
	if err != nil {
		reject(w, 503, "Archive unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}
