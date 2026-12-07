package domainops

import (
	"encoding/json"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
)

func TestMediaPersistAuthorizedOnlyForCollectionRuns(t *testing.T) {
	for kind, want := range map[string]bool{"news_processing": true, "news_digest": true, "article_reprocess": false, "backup": false, "telegram_digest": false} {
		err := mediaPersistAuthorized(json.RawMessage(`{}`), authority.ExecutionContext{Kind: kind})
		if (err == nil) != want {
			t.Errorf("%s authorized=%v", kind, err == nil)
		}
	}
	if mediaPersistAuthorized(json.RawMessage(`{"article_id":1}`), authority.ExecutionContext{Kind: "news_processing"}) == nil {
		t.Fatal("unexpected input accepted")
	}
	if !supported("media_persist") {
		t.Fatal("media_persist is not a supported operation")
	}
}
