package webbackend

import (
	"encoding/json"
	"net/http"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

func (s *Server) storyPilotRead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		reject(w, 422, "Invalid query")
		return
	}
	if s.Pool == nil {
		reject(w, 503, "Pilot unavailable")
		return
	}
	data, err := storypilot.Report(r.Context(), s.Pool)
	if err != nil || !json.Valid(data) {
		reject(w, 503, "Pilot unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}
