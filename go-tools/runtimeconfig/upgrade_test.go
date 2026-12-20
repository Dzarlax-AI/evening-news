package runtimeconfig

import (
	"encoding/json"
	"testing"
)

func TestDomainUpgrade(t *testing.T) {
	for _, tc := range []struct {
		values map[string]string
		want   error
	}{
		{map[string]string{"NEWS_AI_TOKEN": ""}, ErrRetiredAI},
		{map[string]string{"NEWS_AI_SOCKET": "private"}, ErrRetiredAI},
		{map[string]string{"NEWS_AI_TOKEN": "private"}, ErrRetiredAI},
		{map[string]string{"NEWS_AI_DB_MAX_CONNS": "2"}, ErrRetiredPool},
		{map[string]string{"NEWS_TOPIC_SHADOW_ENABLED": "true"}, ErrRetiredTopic},
		{map[string]string{"NEWS_TOPIC_SHADOW_MODE": "luna"}, ErrRetiredTopic},
		{map[string]string{"NEWS_TOPIC_SHADOW_ENABLED": "1", "NEWS_TOPIC_SHADOW_MODE": "qdrant-jev"}, nil},
		{map[string]string{"LOG_LEVEL": ""}, ErrRetiredExecutor},
		{map[string]string{"CACHE_DIR": ""}, ErrRetiredExecutor},
		{map[string]string{"CATEGORIZATION_MODEL": ""}, ErrRetiredExecutor},
		{map[string]string{"SOURCE_MANAGER_MODE": ""}, ErrRetiredExecutor},
		{map[string]string{"ARTICLE_INGESTION_MODE": ""}, ErrRetiredExecutor},
		{map[string]string{"ARTICLE_INGESTION_URL": ""}, ErrRetiredExecutor},
		{map[string]string{"ARTICLE_PROCESSING_URL": ""}, ErrRetiredExecutor},
		{map[string]string{"SCHEDULER_ENABLED": ""}, ErrRetiredExecutor},
		{map[string]string{}, nil},
	} {
		if got := CheckDomainValues(tc.values); got != tc.want {
			t.Errorf("upgrade error=%v, want %v", got, tc.want)
		}
		data, _ := json.Marshal(Manifest{Version: Version, Service: "domain", InstallationID: "test", Values: tc.values})
		_, err := Decode(data, "domain", []string{"NEWS_TOPIC_SHADOW_MODE", "NEWS_TOPIC_SHADOW_ENABLED"}, nil)
		if err != tc.want {
			t.Errorf("manifest error=%v, want %v", err, tc.want)
		}
	}
}
