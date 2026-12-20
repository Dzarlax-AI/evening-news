package airuntime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	ai "github.com/Dzarlax-AI/go-ai"
	"regexp"
	"strconv"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/Dzarlax-AI/evening-news/go-domain/digestworkflow"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type digestEnvelope struct {
	Version    int    `json:"version"`
	JobID      string `json:"job_id"`
	Attempt    int    `json:"attempt_generation"`
	OwnerID    string `json:"owner_id"`
	Generation int    `json:"generation"`
	BackendPID int    `json:"backend_pid"`
	ExecutorID string `json:"executor_instance_id"`
	Deadline   string `json:"deadline_at"`
}
type digestInput struct {
	Operation          string          `json:"operation"`
	OperationID        string          `json:"operation_id"`
	DomainInstanceID   string          `json:"domain_instance_id"`
	Envelope           digestEnvelope  `json:"envelope"`
	Fingerprint        string          `json:"input_fingerprint"`
	Input              json.RawMessage `json:"input"`
	Kind               string          `json:"kind"`
	Payload            json.RawMessage `json:"payload"`
	ExecutorBackendPID int             `json:"executor_backend_pid"`
}
type digestRegistry struct {
	prepared digestworkflow.PreparedCache
}

func validDigest(v digestInput) (time.Time, bool) {
	e := v.Envelope
	deadline, err := time.Parse(time.RFC3339Nano, e.Deadline)
	if err != nil || !deadline.After(time.Now()) || deadline.After(time.Now().Add(24*time.Hour)) || deadline.Nanosecond()%1000 != 0 || e.Version != 1 || !uuidPattern.MatchString(e.JobID) || !uuidPattern.MatchString(e.OwnerID) || !uuidPattern.MatchString(e.ExecutorID) || !uuidPattern.MatchString(v.OperationID) || !uuidPattern.MatchString(v.DomainInstanceID) || e.Attempt <= 0 || e.Attempt > 2147483647 || e.Generation <= 0 || e.Generation > 2147483647 || e.BackendPID <= 0 || e.BackendPID > 2147483647 || v.ExecutorBackendPID <= 0 || v.ExecutorBackendPID > 2147483647 || len(v.Payload) > 16384 || !json.Valid(v.Payload) {
		return deadline, false
	}
	switch v.Operation {
	case "summary_status", "summaries_generate", "digest_prepare", "digest_publish", "serbian_digest_retry", "viber_digest_delivery":
	default:
		return deadline, false
	}
	var input map[string]any
	if json.Unmarshal(v.Input, &input) != nil || input == nil {
		return deadline, false
	}
	if v.Operation == "digest_publish" {
		token, ok := input["prepared_token"].(string)
		if !ok || len(input) < 1 || len(input) > 2 || !uuidPattern.MatchString(token) {
			return deadline, false
		}
		for key, value := range input {
			switch key {
			case "prepared_token":
			case "serbian_incomplete_code":
				code, isString := value.(string)
				if !isString || (code != "" && !safeSerbianGenerationCode(code)) {
					return deadline, false
				}
			default:
				return deadline, false
			}
		}
	} else if len(input) != 0 {
		return deadline, false
	}
	canonical, err := json.Marshal(input)
	if err != nil {
		return deadline, false
	}
	h := sha256.Sum256(canonical)
	if hex.EncodeToString(h[:]) != v.Fingerprint {
		return deadline, false
	}
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(v.Payload))
	decoder.UseNumber()
	if decoder.Decode(&payload) != nil || payload == nil {
		return deadline, false
	}
	if v.Kind == "viber_digest_delivery" {
		id, ok := payload["delivery_id"].(string)
		if v.Operation != "viber_digest_delivery" || len(payload) != 1 || !ok || !uuidPattern.MatchString(id) {
			return deadline, false
		}
	} else if v.Kind == "serbian_digest_retry" {
		id, ok := payload["russian_edition_id"].(string)
		if v.Operation != "serbian_digest_retry" || len(payload) != 1 || !ok || !uuidPattern.MatchString(id) {
			return deadline, false
		}
	} else if v.Kind == "summaries_generate" {
		if v.Operation != "summaries_generate" || len(payload) != 0 {
			return deadline, false
		}
	} else if v.Kind == "news_digest" || v.Kind == "telegram_digest" {
		allowed := map[string]bool{"schedule_id": true, "scheduled_for": true, "timeout_seconds": true}
		if v.Kind == "news_digest" {
			allowed["run_processing"] = true
			allowed["send_telegram"] = true
		}
		for key, val := range payload {
			if !allowed[key] {
				return deadline, false
			}
			switch key {
			case "run_processing", "send_telegram":
				b, ok := val.(bool)
				if !ok || key == "send_telegram" && !b {
					return deadline, false
				}
			case "schedule_id", "timeout_seconds":
				n, ok := val.(json.Number)
				if !ok {
					return deadline, false
				}
				i, e := strconv.ParseInt(string(n), 10, 64)
				if e != nil || i < 1 || (key == "timeout_seconds" && i > 86400) {
					return deadline, false
				}
			case "scheduled_for":
				if _, ok := val.(string); !ok {
					return deadline, false
				}
			}
		}
		_, a := payload["schedule_id"]
		_, b := payload["scheduled_for"]
		if a != b {
			return deadline, false
		}
	} else {
		return deadline, false
	}
	return deadline, true
}
func IsPublishOperation(operation string) bool {
	return operation == "digest_publish" || operation == "serbian_digest_retry" || operation == "viber_digest_delivery"
}

func PublishOutcomeMayBeUnknown(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, authority.ErrStale) {
		return true
	}
	switch {
	case errors.Is(err, digestworkflow.ErrNotReady), errors.Is(err, digestworkflow.ErrCategoryTranslationMissing),
		errors.Is(err, digestworkflow.ErrArticleTranslationMissing), errors.Is(err, digestworkflow.ErrSerbianSourceStale),
		errors.Is(err, digestworkflow.ErrSerbianAttemptsExhausted), errors.Is(err, digestworkflow.ErrSerbianProviderFailed),
		errors.Is(err, digestworkflow.ErrSerbianDeliveryRejected),
		errors.Is(err, digestworkflow.ErrDestination),
		errors.Is(err, digestworkflow.ErrInvalid), errors.Is(err, digestworkflow.ErrLimit),
		errors.Is(err, ErrAISettingsInvalid):
		return false
	default:
		return true
	}
}

func digestErrorCode(err error) string {
	if errors.Is(err, digestworkflow.ErrSerbianProviderFailed) {
		return "serbian_provider_failed"
	}
	var providerErr *ai.Error
	if errors.As(err, &providerErr) {
		switch providerErr.Kind {
		case "timeout", "cancelled":
			return "editorial_provider_timeout"
		case "request_too_large_or_invalid", "response_too_large":
			return "editorial_resource_limit"
		case "incomplete", "refusal", "invalid_response", "invalid_json", "invalid_schema":
			return "editorial_invalid_result"
		default:
			return "editorial_provider_unavailable"
		}
	}
	if errors.Is(err, ErrAISettingsInvalid) {
		return "editorial_provider_unavailable"
	}

	switch {
	case errors.Is(err, authority.ErrStale):
		return "stale_fence"
	case errors.Is(err, context.DeadlineExceeded):
		return "editorial_provider_timeout"
	case errors.Is(err, digestworkflow.ErrNotReady):
		return "editorial_not_ready"
	case errors.Is(err, digestworkflow.ErrCategoryTranslationMissing):
		return "serbian_category_translation_missing"
	case errors.Is(err, digestworkflow.ErrArticleTranslationMissing):
		return "serbian_article_translation_missing"
	case errors.Is(err, digestworkflow.ErrSerbianSourceStale):
		return "serbian_source_stale"
	case errors.Is(err, digestworkflow.ErrSerbianAttemptsExhausted):
		return "serbian_attempts_exhausted"
	case errors.Is(err, digestworkflow.ErrSerbianProviderFailed):
		return "serbian_provider_failed"
	case errors.Is(err, digestworkflow.ErrSerbianDeliveryRejected):
		return "serbian_delivery_rejected"
	case errors.Is(err, digestworkflow.ErrTelegramDeliveryRejected):
		return "telegram_delivery_rejected"
	case errors.Is(err, digestworkflow.ErrLimit):
		return "editorial_resource_limit"
	case errors.Is(err, digestworkflow.ErrInvalid):
		return "editorial_invalid_result"
	case errors.Is(err, digestworkflow.ErrPrepared):
		return "prepared_digest_missing"
	case errors.Is(err, digestworkflow.ErrDestination):
		return "telegram_configuration_incomplete"
	}
	switch err.Error() {
	case "provider_summary_missing":
		return "editorial_not_ready"
	case "provider_timeout", "provider_cancelled":
		return "editorial_provider_timeout"
	case "provider_not_configured", "provider_invalid_configuration", "provider_transport_error", "provider_rejected_credentials", "provider_rate_limited", "provider_unavailable":
		return "editorial_provider_unavailable"
	case "provider_request_too_large", "provider_response_too_large", "render_story_too_large":
		return "editorial_resource_limit"
	case "provider_invalid_response", "provider_empty_response", "provider_incomplete_response", "provider_invalid_editorial_json", "provider_invalid_editorial_edition":
		return "editorial_invalid_result"
	}
	return "domain_operation_failed"
}
