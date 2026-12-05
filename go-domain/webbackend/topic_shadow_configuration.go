package webbackend

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/Dzarlax-AI/evening-news/go-domain/appsettings"
	"github.com/Dzarlax-AI/evening-news/go-domain/privateapi"
)

func (s *Server) topicShadowConfiguration(w http.ResponseWriter, r *http.Request) {
	store := appsettings.Store{Pool: s.Pool}
	if r.Method == http.MethodGet {
		cadence, err := store.TopicShadowCadence(r.Context())
		if err != nil {
			reject(w, 503, "Settings unavailable")
			return
		}
		write(w, 200, cadence)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	var fields map[string]json.RawMessage
	var revision *int64
	var minutes *int
	if err != nil || privateapi.DecodeJSON(body, &fields) != nil || len(fields) != 2 ||
		json.Unmarshal(fields["expected_revision"], &revision) != nil || revision == nil ||
		json.Unmarshal(fields["interval_minutes"], &minutes) != nil || minutes == nil {
		reject(w, 422, "Invalid settings request")
		return
	}
	update := appsettings.TopicShadowCadenceUpdate{ExpectedRevision: *revision, IntervalMinutes: *minutes}
	cadence, err := store.UpdateTopicShadowCadence(r.Context(), update)
	switch {
	case errors.Is(err, appsettings.ErrInvalid):
		reject(w, 422, "Invalid settings request")
	case errors.Is(err, appsettings.ErrConflict):
		reject(w, 409, "Settings changed; reload before saving")
	case err != nil:
		reject(w, 503, "Settings unavailable")
	default:
		write(w, 200, cadence)
	}
}
