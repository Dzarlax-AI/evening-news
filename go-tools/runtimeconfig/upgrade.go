package runtimeconfig

import (
	"errors"
	"strconv"
	"strings"
)

const (
	retiredSocket = "NEWS_AI_SOCKET"
	retiredToken  = "NEWS_AI_TOKEN"
	retiredPool   = "NEWS_AI_DB_MAX_CONNS"
)

var (
	ErrRetiredExecutor = errors.New("remove retired executor settings LOG_LEVEL, CACHE_DIR, CATEGORIZATION_MODEL, SOURCE_MANAGER_MODE, ARTICLE_INGESTION_MODE, ARTICLE_INGESTION_URL, ARTICLE_PROCESSING_URL and SCHEDULER_ENABLED from the domain configuration")
	ErrRetiredAI       = errors.New("remove NEWS_AI_SOCKET and NEWS_AI_TOKEN because the domain runs AI in process")
	ErrRetiredPool     = errors.New("remove NEWS_AI_DB_MAX_CONNS and configure the domain pool with DB_POOL_SIZE and DB_MAX_OVERFLOW")
	ErrRetiredTopic    = errors.New("set NEWS_TOPIC_SHADOW_MODE=qdrant-jev and configure semantic indexing, or disable NEWS_TOPIC_SHADOW_ENABLED and remove the old mode")
)

// CheckDomainUpgrade reports only fixed messages, never operator values.
func CheckDomainUpgrade(lookup func(string) (string, bool)) error {
	_, socket := lookup(retiredSocket)
	_, token := lookup(retiredToken)
	if socket || token {
		return ErrRetiredAI
	}
	if _, ok := lookup(retiredPool); ok {
		return ErrRetiredPool
	}
	for _, key := range []string{
		"LOG_LEVEL", "CACHE_DIR", "CATEGORIZATION_MODEL", "SOURCE_MANAGER_MODE",
		"ARTICLE_INGESTION_MODE", "ARTICLE_INGESTION_URL", "ARTICLE_PROCESSING_URL", "SCHEDULER_ENABLED",
	} {
		if _, present := lookup(key); present {
			return ErrRetiredExecutor
		}
	}
	mode, _ := lookup("NEWS_TOPIC_SHADOW_MODE")
	mode = strings.TrimSpace(mode)
	raw, _ := lookup("NEWS_TOPIC_SHADOW_ENABLED")
	enabled, _ := strconv.ParseBool(strings.TrimSpace(raw))
	if mode != "qdrant-jev" && (enabled || mode != "") {
		return ErrRetiredTopic
	}
	return nil
}

// CheckDomainValues applies the same startup rules to a role file or adoption input.
func CheckDomainValues(values map[string]string) error {
	return CheckDomainUpgrade(func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	})
}
