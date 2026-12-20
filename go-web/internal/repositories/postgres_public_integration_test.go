package repositories

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// This integration fixture deliberately uses an isolated schema and refuses
// non-loopback hosts. It exercises the public read SQL against PostgreSQL 17.
func TestPostgresPublicReaderMultiCategoryAndReadPaths(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" {
		t.Fatalf("refusing non-loopback TEST_DATABASE_URL host %q", parsed.Hostname())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	adminCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(ctx, adminCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var random [6]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "web_public_" + hex.EncodeToString(random[:])
	if _, err = admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, `DROP SCHEMA `+schema+` CASCADE`)
	}()
	ddl := []string{
		`CREATE TABLE ` + schema + `.sources(id bigint PRIMARY KEY,name text NOT NULL,enabled boolean NOT NULL DEFAULT true,source_type text NOT NULL DEFAULT 'custom')`,
		`CREATE TABLE ` + schema + `.categories(id bigint PRIMARY KEY,name text NOT NULL,display_name text NOT NULL,color text NOT NULL)`,
		`CREATE TABLE ` + schema + `.articles(id bigint PRIMARY KEY,source_id bigint,title text NOT NULL,summary text,content text,url text NOT NULL,image_url text,media_evidence jsonb,telegram_context jsonb,media_files jsonb,published_at timestamp,fetched_at timestamp,is_advertisement boolean,ad_confidence real,ad_type text,ad_reasoning text,ad_markers jsonb,processing_state text,ad_processed boolean)`,
		`CREATE TABLE ` + schema + `.article_categories(id bigint PRIMARY KEY,article_id bigint NOT NULL,category_id bigint NOT NULL,confidence real,ai_category text)`,
		`CREATE TABLE ` + schema + `.article_localizations(article_id bigint,locale text,title text,summary text,status text)`,
		`CREATE TABLE ` + schema + `.category_localizations(category_id bigint,locale text,display_name text)`,
		`CREATE TABLE ` + schema + `.daily_summaries(id bigint PRIMARY KEY,date date NOT NULL,category text NOT NULL,summary_text text NOT NULL,articles_count integer NOT NULL)`,
		`CREATE TABLE ` + schema + `.editorial_digest_editions(id uuid PRIMARY KEY,edition_date date NOT NULL,locale varchar(16) NOT NULL,policy_version varchar(32),snapshot_hash varchar(64),snapshot jsonb NOT NULL,edition jsonb NOT NULL,rendered jsonb NOT NULL,provider_usage jsonb NOT NULL DEFAULT '{}'::jsonb,job_id uuid,attempt_generation integer,created_at timestamp NOT NULL DEFAULT timezone('UTC',now()))`,
	}
	for _, statement := range ddl {
		if _, err = admin.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	seed := []string{
		`INSERT INTO ` + schema + `.sources(id,name,enabled) VALUES(7,'Fixture source',true)`,
		`INSERT INTO ` + schema + `.categories(id,name,display_name,color) VALUES(1,'tech','Технологии','#123456'),(2,'science','Наука','#abcdef')`,
		`INSERT INTO ` + schema + `.articles(id,source_id,title,summary,content,url,image_url,media_files,published_at,fetched_at,is_advertisement,ad_confidence,processing_state,ad_processed,ad_markers) VALUES(42,7,'Тестовый заголовок','Краткое содержание: Короткий пересказ','Полный исходный текст','https://example.test/story/42',NULL,'[]','2026-10-26 09:00:00','2026-10-26 09:05:00',false,0,'completed',false,'[]')`,
		// Python's DataService uses relationship iteration order for primary category.
		// The deliberately lower confidence on the first link catches accidental
		// reordering by confidence in the Go projection.
		`INSERT INTO ` + schema + `.article_categories(id,article_id,category_id,confidence,ai_category) VALUES(1,42,1,0.2,'Technology'),(2,42,2,0.95,'Science')`,
		`INSERT INTO ` + schema + `.daily_summaries(id,date,category,summary_text,articles_count) VALUES(1,'2026-10-26','Технологии','Новости дня',1)`,
	}
	for _, statement := range seed {
		if _, err = admin.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	readerCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	readerCfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, readerCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	reader := &Postgres{pool: pool}
	if _, err := pool.Exec(ctx, `INSERT INTO article_localizations VALUES (42,'sr-Latn','Probni naslov','Kratak pregled','completed'); INSERT INTO category_localizations VALUES (1,'sr-Latn','Tehnologija')`); err != nil {
		t.Fatal(err)
	}
	sr := WithPublicLocale(ctx, "sr-Latn")
	localized, err := reader.Feed(sr, FeedQuery{Limit: 20, HideAds: true})
	if err != nil || len(localized.Articles) != 1 || localized.Articles[0]["title"] != "Probni naslov" {
		t.Fatalf("Serbian feed = %#v, %v", localized, err)
	}
	results, err := reader.Search(sr, SearchQuery{Query: "Probni", Limit: 20, HideAds: true})
	if err != nil || results["results_count"] != 1 {
		t.Fatalf("Serbian search = %#v, %v", results, err)
	}
	results, err = reader.Search(sr, SearchQuery{Query: "Тестовый", Limit: 20, HideAds: true})
	if err != nil || results["results_count"] != 0 {
		t.Fatalf("Russian search matched Serbian index = %#v, %v", results, err)
	}
	localizedAPIFeed, err := reader.APIFeed(sr, APIFeedQuery{Limit: 20})
	if err != nil || len(localizedAPIFeed.Items) != 1 || stringValue(localizedAPIFeed.Items[0]["title"]) != "Probni naslov" {
		t.Fatalf("Serbian API feed: %#v, %v", localizedAPIFeed, err)
	}
	localizedRSSArticles, err := reader.RSS(sr, 20)
	if err != nil || len(localizedRSSArticles) != 1 || localizedRSSArticles[0].Title == nil || *localizedRSSArticles[0].Title != "Probni naslov" || localizedRSSArticles[0].Summary == nil || *localizedRSSArticles[0].Summary != "Kratak pregled" {
		t.Fatalf("Serbian RSS: %#v, %v", localizedRSSArticles, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE article_localizations SET status='retry_wait' WHERE article_id=42`); err != nil {
		t.Fatal(err)
	}
	localized, err = reader.Feed(sr, FeedQuery{Limit: 20, HideAds: true})
	if err != nil || len(localized.Articles) != 0 {
		t.Fatalf("unready article included = %#v, %v", localized, err)
	}
	localizedAPIFeed, err = reader.APIFeed(sr, APIFeedQuery{Limit: 20})
	if err != nil || len(localizedAPIFeed.Items) != 0 {
		t.Fatalf("unready API feed: %#v, %v", localizedAPIFeed, err)
	}
	localizedRSSArticles, err = reader.RSS(sr, 20)
	if err != nil || len(localizedRSSArticles) != 0 {
		t.Fatalf("unready RSS: %#v, %v", localizedRSSArticles, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE article_localizations SET status='completed' WHERE article_id=42`); err != nil {
		t.Fatal(err)
	}
	snapshot := json.RawMessage(`{"date":"2026-10-26","cutoff_utc":"2026-10-26T09:00:00Z","site_base_url":"https://example.test","edition_url":"https://example.test/digest/2026-10-26","articles":[{"id":"42","title":"Frozen snapshot title","summary":"Frozen source summary","content":"Frozen source body","source_name":"Frozen source","url":"https://snapshot.example/story/42","category_id":"1","category_name":"Технологии"}]}`)
	editionJSON := json.RawMessage(`{"version":"1","locale":"ru","date":"2026-10-26","cutoff_utc":"2026-10-26T09:00:00Z","site_base_url":"https://example.test","edition_url":"https://example.test/digest/2026-10-26","source_snapshot_hash":"snapshot-hash","content_hash":"content-hash","stories":[{"id":"main-1","kind":"main","title":"Frozen editorial headline","summary":"Frozen editorial summary","primary_article_id":"42","article_ids":["42"],"evidence":[]}],"excluded":[]}`)
	const editionID = "8c93bb34-383d-449c-9e85-28aa9121a4fe"
	if _, err = pool.Exec(ctx, `INSERT INTO editorial_digest_editions(id,edition_date,locale,snapshot_hash,snapshot,edition,rendered) VALUES($1,'2026-10-26','ru','snapshot-hash',$2,$3,'{}')`, editionID, snapshot, editionJSON); err != nil {
		t.Fatal(err)
	}
	const pairID = "42a8bb34-383d-449c-9e85-28aa9121a4fe"
	const pairJob = "d490bb34-383d-449c-9e85-28aa9121a4fe"
	if _, err = pool.Exec(ctx, `UPDATE editorial_digest_editions SET job_id=$2,attempt_generation=1 WHERE id=$1`, editionID, pairJob); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO editorial_digest_editions(id,edition_date,locale,snapshot_hash,snapshot,edition,rendered,job_id,attempt_generation) VALUES($1,'2026-10-26','sr-Latn','snapshot-hash',$2,$3,'{}',$4,1)`, pairID, snapshot, editionJSON, pairJob); err != nil {
		t.Fatal(err)
	}
	pair, err := reader.EditorialDigestCounterpart(ctx, time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC), editionID, "ru", "sr-Latn")
	if err != nil || pair != pairID {
		t.Fatalf("paired edition %q %v", pair, err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO editorial_digest_editions(id,edition_date,locale,snapshot_hash,snapshot,edition,rendered,job_id,attempt_generation) VALUES('52a8bb34-383d-449c-9e85-28aa9121a4fe','2026-10-26','sr-Latn','snapshot-hash',$1,$2,'{}',$3,1)`, snapshot, editionJSON, pairJob); err != nil {
		t.Fatal(err)
	}
	pair, err = reader.EditorialDigestCounterpart(ctx, time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC), editionID, "ru", "sr-Latn")
	if err != nil || pair != "" {
		t.Fatalf("ambiguous pairing should fail closed: %q %v", pair, err)
	}
	feed, err := reader.Feed(ctx, FeedQuery{Limit: 20, HideAds: true})
	if err != nil {
		t.Fatal(err)
	}
	if feed.Total != 1 || len(feed.Articles) != 1 {
		t.Fatalf("unexpected feed: %+v", feed)
	}
	if got := feed.Articles[0]["category"]; got != "Технологии" {
		t.Fatalf("primary category order changed: %v", got)
	}
	categories, ok := feed.Articles[0]["categories"].([]any)
	if !ok || len(categories) != 2 {
		t.Fatalf("multi-category values lost: %#v", feed.Articles[0]["categories"])
	}
	article, err := reader.Article(ctx, 42, false)
	if err != nil {
		t.Fatal(err)
	}
	if article == nil || article["content"] != "Полный исходный текст" {
		t.Fatalf("article mapping differs: %#v", article)
	}
	search, err := reader.Search(ctx, SearchQuery{Query: "Тестовый", Limit: 20, Sort: "relevance", HideAds: true})
	if err != nil {
		t.Fatal(err)
	}
	if search["results_count"] != 1 {
		t.Fatalf("search result missing: %#v", search)
	}
	config, err := reader.CategoriesConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := config["categories"].(map[string]any)["tech"]; !ok {
		t.Fatalf("category config missing: %#v", config)
	}
	stats, err := reader.Categories(ctx, StatsQuery{HideAds: true})
	if err != nil {
		t.Fatal(err)
	}
	if stats["total"] != 1 {
		t.Fatalf("category totals mismatch: %#v", stats)
	}
	sourceStats, err := reader.Sources(ctx, StatsQuery{HideAds: true})
	if err != nil {
		t.Fatal(err)
	}
	if sourceStats["total"] != 1 {
		t.Fatalf("source totals mismatch: %#v", sourceStats)
	}
	apiFeed, err := reader.APIFeed(ctx, APIFeedQuery{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(apiFeed.Items) != 1 {
		t.Fatalf("API feed missing: %+v", apiFeed)
	}
	rss, err := reader.RSS(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(rss) != 1 {
		t.Fatalf("RSS result missing: %+v", rss)
	}
	digest, err := reader.Digest(ctx, time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(digest.Summaries) != 1 || len(digest.Categories) != 2 {
		t.Fatalf("digest mapping mismatch: %+v", digest)
	}
	if _, err = pool.Exec(ctx, `UPDATE articles SET title='Mutated live title',url='https://mutated.example/story/42' WHERE id=42`); err != nil {
		t.Fatal(err)
	}
	editorial, err := reader.EditorialDigest(ctx, time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC), editionID, "ru")
	if err != nil {
		t.Fatal(err)
	}
	if editorial == nil || editorial.Snapshot.Articles[0].Title != "Frozen snapshot title" || editorial.Snapshot.Articles[0].URL != "https://snapshot.example/story/42" || editorial.Edition.Stories[0].Title != "Frozen editorial headline" {
		t.Fatalf("immutable editorial snapshot changed with current article rows: %#v", editorial)
	}
	latest, err := reader.EditorialDigest(ctx, time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC), "", "ru")
	if err != nil || latest == nil || latest.ID != editionID {
		t.Fatalf("latest editorial edition lookup failed: edition=%#v err=%v", latest, err)
	}
	testPublicRSSImagePolicy(t, ctx, reader, pool)
	testPublicExactFeedDuplicatePolicy(t, ctx, reader, pool)
	testPublicationOrder(t, ctx, reader, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO sources(id,name,source_type) VALUES(991,'Channel','telegram');
 INSERT INTO articles(id,source_id,title,url,content,processing_state,telegram_context)
 VALUES(991,991,'Fixture','https://example.test/story','Wrong body','completed','{"source_unverified":true,"telegram_url":"https://t.me/channel/1","source_text":"First\nSecond"}')`); err != nil {
		t.Fatal("post fixture")
	}
	post, err := reader.Article(ctx, 991, false)
	if err != nil || post["url"] != "https://t.me/channel/1" || post["content"] != "First\nSecond" || post["source_name"] != "Telegram · Channel" || post["source_unverified"] != true {
		t.Fatal("post attribution")
	}
}

func TestPostgresEditorialDigestStatusDoesNotNeedLegacySummaries(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" {
		t.Fatalf("refusing non-loopback TEST_DATABASE_URL host %q", parsed.Hostname())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	adminCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(ctx, adminCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var random [6]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "web_editorial_status_" + hex.EncodeToString(random[:])
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	readerCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	readerCfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, readerCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `CREATE TABLE editorial_digest_editions(id uuid PRIMARY KEY,edition_date date NOT NULL,locale varchar(16) NOT NULL,policy_version varchar(32),snapshot_hash varchar(64),snapshot jsonb NOT NULL,edition jsonb NOT NULL,rendered jsonb NOT NULL,provider_usage jsonb NOT NULL DEFAULT '{}'::jsonb,job_id uuid,attempt_generation integer,created_at timestamp NOT NULL DEFAULT timezone('UTC',now()))`); err != nil {
		t.Fatal(err)
	}
	snapshot := json.RawMessage(`{"date":"2026-10-27","cutoff_utc":"2026-10-27T09:00:00Z","site_base_url":"https://example.test","edition_url":"https://example.test/digest/2026-10-27","articles":[{"id":"42","title":"Frozen title","summary":"Frozen summary","content":"Private frozen source content","source_name":"Source","url":"https://source.example/42","category_id":"1","category_name":"Технологии"},{"id":"43","title":"Second title","source_name":"Source 2","url":"https://source.example/43","category_id":"2","category_name":"Мир"}]}`)
	issued := json.RawMessage(`{"version":"1","locale":"ru","date":"2026-10-27","cutoff_utc":"2026-10-27T09:00:00Z","site_base_url":"https://example.test","edition_url":"https://example.test/digest/2026-10-27","source_snapshot_hash":"snapshot-hash","content_hash":"content-hash","stories":[{"id":"main-1","kind":"main","title":"Main story","summary":"Main copy","primary_article_id":"42","article_ids":["42"],"evidence":[]},{"id":"brief-1","kind":"brief","title":"Short item","summary":"Brief copy","primary_article_id":"43","article_ids":["43"],"evidence":[]}],"excluded":[]}`)
	const editionID = "8c93bb34-383d-449c-9e85-28aa9121a4fe"
	if _, err := pool.Exec(ctx, `INSERT INTO editorial_digest_editions(id,edition_date,locale,snapshot_hash,snapshot,edition,rendered) VALUES($1,'2026-10-27','ru','snapshot-hash',$2,$3,'{}')`, editionID, snapshot, issued); err != nil {
		t.Fatal(err)
	}
	reader := &Postgres{pool: pool}
	status, err := reader.EditorialDigestStatus(ctx, time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC), "ru")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Ready || status.EditionID != editionID || status.Date != "2026-10-27" || status.Locale != "ru" || status.MainCount != 1 || status.BriefCount != 1 || status.StoryCount != 2 || status.ArticleCount != 2 {
		t.Fatalf("editorial status mismatch with zero daily_summaries table: %+v", status)
	}
	missing, err := reader.EditorialDigestStatus(ctx, time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC), "ru")
	if err != nil || missing.Ready || missing.EditionID != "" || missing.ArticleCount != 0 {
		t.Fatalf("missing edition was presented as ready: status=%+v err=%v", missing, err)
	}
}

func testPublicRSSImagePolicy(t *testing.T, ctx context.Context, reader *Postgres, pool *pgxpool.Pool) {
	t.Helper()
	const trusted = `[{"type":"image","source":"rss_feed","url":"https://fixture.test/feed1.jpg"},{"type":"image","source":"content_html","url":"https://fixture.test/avatar.jpg"},{"type":"image","source":"rss_feed","url":"https://fixture.test/feed2.png"}]`
	const decorated = `[{"type":"image","source":"rss_feed","url":"https://fixture.test/icon.svg","data":{"width":60,"height":60}},{"type":"image","source":"rss_feed","url":"https://fixture.test/photo.jpg"}]`
	const coverEvidence = `{"version":1,"editorial_cover":{"source":"og_image","article_url":"https://example.test/story/42","url":"https://fixture.test/editorial.jpg"}}`
	const cardLogo = `[{"type":"image","source":"img_tag","url":"https://fixture.test/logo.svg","data":{"article_body_scope":"outside"}}]`
	const legacy = `[{"type":"image","url":"https://fixture.test/legacy.jpg"}]`
	const scoped = `{"version":1,"article_url":"https://example.test/story/42","article_scope":"verified"}`
	const unknown = `{"version":1,"article_url":"https://example.test/story/42","article_scope":"unknown"}`
	const ordered = `[{"type":"image","url":"https://fixture.test/card.jpg"},{"type":"image","url":"https://fixture.test/second.jpg","data":{"editorial_order":2}},{"type":"image","url":"https://fixture.test/first.jpg","data":{"editorial_order":1}},{"type":"audio","url":"https://fixture.test/narration.mp3","data":{"editorial_order":3}}]`
	const telegram = `[{"type":"image","url":"https://fixture.test/attachment.jpg","thumbnail":"https://fixture.test/attachment.jpg"},{"type":"audio","url":"https://fixture.test/voice.mp3","source":"direct_audio"}]`
	for _, tc := range []struct {
		name, source, media, evidence string
		filter                        bool
		want                          []string
		cover                         string
	}{
		{"rss_trusted", "rss", trusted, "", false, []string{"https://fixture.test/feed1.jpg", "https://fixture.test/feed2.png"}, "https://fixture.test/feed1.jpg"},
		{"rss_legacy", "rss", legacy, "", false, []string{}, ""},
		{"rss_empty", "rss", `[]`, "", false, []string{}, ""},
		{"custom", "custom", legacy, "", false, []string{"https://fixture.test/legacy.jpg"}, "https://fixture.test/cover.jpg"},
		{"telegram", "telegram", legacy, "", false, []string{"https://fixture.test/legacy.jpg"}, "https://fixture.test/cover.jpg"},
		{"rss_filtered", "rss", decorated, "", true, []string{"https://fixture.test/photo.jpg"}, "https://fixture.test/photo.jpg"},
		{"rss_previous_projection", "rss", decorated, "", false, []string{"https://fixture.test/icon.svg", "https://fixture.test/photo.jpg"}, "https://fixture.test/icon.svg"},
		{"custom_editorial_order", "custom", ordered, scoped, true, []string{"https://fixture.test/first.jpg", "https://fixture.test/second.jpg", "https://fixture.test/narration.mp3"}, "https://fixture.test/first.jpg"},
		{"custom_verified_empty", "custom", legacy, scoped, true, []string{}, ""},
		{"custom_unknown_scope", "custom", legacy, unknown, true, []string{}, ""},
		{"telegram_existing_attachments", "telegram", telegram, "", true, []string{"https://fixture.test/attachment.jpg", "https://fixture.test/voice.mp3"}, "https://fixture.test/attachment.jpg"},
		{"custom_filtered", "custom", legacy, "", true, []string{"https://fixture.test/legacy.jpg"}, "https://fixture.test/legacy.jpg"},
		{"custom_verified", "custom", cardLogo, coverEvidence, true, []string{}, "https://fixture.test/editorial.jpg"},
		{"custom_verified_prioritizes_cover", "custom", legacy, coverEvidence, true, []string{"https://fixture.test/legacy.jpg"}, "https://fixture.test/editorial.jpg"},
		{"custom_verified_rollback", "custom", cardLogo, coverEvidence, false, []string{"https://fixture.test/logo.svg"}, "https://fixture.test/cover.jpg"},
		{"rss_ignores_verified_web_cover", "rss", trusted, coverEvidence, true, []string{"https://fixture.test/feed1.jpg", "https://fixture.test/feed2.png"}, "https://fixture.test/feed1.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &Postgres{pool: reader.pool, filterArticleMedia: tc.filter}
			if _, err := pool.Exec(ctx, `UPDATE sources SET source_type=$1 WHERE id=7`, tc.source); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `UPDATE articles SET url='https://example.test/story/42',media_files=$1,media_evidence=NULLIF($2,'')::jsonb,image_url='https://fixture.test/cover.jpg',title='Fixture article',summary='Fixture summary <img src="https://fixture.test/summary.jpg">',content='<img src="https://fixture.test/page.jpg">' WHERE id=42`, tc.media, tc.evidence); err != nil {
				t.Fatal(err)
			}
			check := func(name string, item map[string]any, want []string) {
				t.Helper()
				media, ok := item["media_files"].([]any)
				if !ok {
					t.Fatalf("%s invalid media: %#v", name, item["media_files"])
				}
				if len(media) != len(want) {
					t.Fatalf("%s image count=%d, want=%d: %#v", name, len(media), len(want), media)
				}
				for i, m := range media {
					if m.(map[string]any)["url"] != want[i] {
						t.Fatalf("%s order/media differs: %#v", name, media)
					}
				}
				if stringValue(item["image_url"]) != tc.cover {
					t.Fatalf("%s cover=%v want=%s", name, item["image_url"], tc.cover)
				}
			}
			feed, err := reader.Feed(ctx, FeedQuery{Limit: 20, HideAds: true})
			if err != nil || len(feed.Articles) != 1 {
				t.Fatalf("feed: %v", err)
			}
			check("feed", feed.Articles[0], tc.want)
			article, err := reader.Article(ctx, 42, false)
			if err != nil {
				t.Fatal(err)
			}
			check("article", article, tc.want)
			api, err := reader.APIFeed(ctx, APIFeedQuery{Limit: 20})
			if err != nil || len(api.Items) != 1 {
				t.Fatalf("api: %v", err)
			}
			check("api", api.Items[0], tc.want)
			search, err := reader.Search(ctx, SearchQuery{Query: "Fixture", Limit: 20, HideAds: true})
			if err != nil {
				t.Fatal(err)
			}
			matches := search["articles"].([]map[string]any)
			wantSearch := append([]string{}, tc.want...)
			if tc.source != "rss" && !tc.filter {
				wantSearch = append(wantSearch, "https://fixture.test/page.jpg")
			}
			if len(matches) != 1 {
				t.Fatalf("search: %#v", search)
			}
			check("search", matches[0], wantSearch)
			if tc.source == "rss" && strings.Contains(stringValue(matches[0]["summary"]), "<img") {
				t.Fatal("RSS summary can reintroduce a page image")
			}
			digest, err := reader.Digest(ctx, time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			var covers []string
			for _, category := range digest.Categories {
				for _, a := range category.Articles {
					if a.ImageURL == nil {
						covers = append(covers, "")
					} else {
						covers = append(covers, *a.ImageURL)
					}
				}
			}
			digestCover := tc.cover
			if tc.source != "rss" && !tc.filter {
				digestCover = tc.want[0]
			}
			// Site logos and icons never become a cover, even in rollback mode.
			if siteChromeURL(digestCover) {
				digestCover = ""
			}
			if len(covers) != 1 || covers[0] != digestCover {
				t.Fatalf("digest covers=%v, want=%s", covers, digestCover)
			}
			var stored string
			if err := pool.QueryRow(ctx, `SELECT media_files::text FROM articles WHERE id=42`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			var before, after any
			_ = json.Unmarshal([]byte(tc.media), &before)
			_ = json.Unmarshal([]byte(stored), &after)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("reader rewrote stored media")
			}
		})
	}
}

func testPublicExactFeedDuplicatePolicy(t *testing.T, ctx context.Context, reader *Postgres, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		INSERT INTO articles(id,source_id,title,url,published_at,fetched_at,is_advertisement,processing_state)
		VALUES (43,7,'Duplicate story','https://example.test/story/43','2026-10-26 09:00','2026-10-26 09:10',false,'completed'),
		       (44,7,'Material update','https://example.test/story/44','2026-10-26 09:12','2026-10-26 09:12',false,'completed');
		INSERT INTO categories(id,name,display_name,color) VALUES (3,'local','Local','#123456');
		INSERT INTO article_categories(id,article_id,category_id,confidence) VALUES (99,43,3,0.9);
		INSERT INTO article_localizations VALUES (43,'sr-Latn','Duplikat','Sažetak','completed');
		CREATE VIEW article_feed_duplicate_predecessors AS SELECT 43::bigint AS article_id, 42::bigint AS predecessor_id;
	`); err != nil {
		t.Fatal(err)
	}

	filtered := &Postgres{pool: reader.pool}
	filtered.EnableExactFeedDuplicateFilter()
	for _, tc := range []struct {
		name     string
		reader   *Postgres
		ctx      context.Context
		category string
		web, api []int64
	}{
		{"off", reader, ctx, "", []int64{44, 43, 42}, []int64{44, 43, 42}},
		{"on", filtered, ctx, "", []int64{44, 42}, []int64{44, 42}},
		{"predecessor outside selected category", filtered, ctx, "local", []int64{43}, []int64{43}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids := func(articles []map[string]any) []int64 {
				out := make([]int64, 0, len(articles))
				for _, item := range articles {
					out = append(out, item["article_id"].(int64))
				}
				return out
			}
			web, err := tc.reader.Feed(tc.ctx, FeedQuery{Limit: 20, Category: tc.category, Source: "Fixture source", HideAds: true})
			if err != nil || !reflect.DeepEqual(ids(web.Articles), tc.web) {
				t.Fatalf("web feed IDs = %v, err=%v", ids(web.Articles), err)
			}
			api, err := tc.reader.APIFeed(tc.ctx, APIFeedQuery{Limit: 20, Category: tc.category})
			if err != nil || !reflect.DeepEqual(ids(api.Items), tc.api) {
				t.Fatalf("mobile feed IDs = %v, err=%v", ids(api.Items), err)
			}
		})
	}
	if _, err := pool.Exec(ctx, `UPDATE article_localizations SET status='retry_wait' WHERE article_id=42`); err != nil {
		t.Fatal(err)
	}
	sr := WithPublicLocale(ctx, "sr-Latn")
	localized, err := filtered.APIFeed(sr, APIFeedQuery{Limit: 20})
	if err != nil || len(localized.Items) != 1 || localized.Items[0]["article_id"] != int64(43) {
		t.Fatalf("localized feed lost the only eligible copy: %+v, %v", localized.Pagination, err)
	}
	web, err := filtered.Feed(ctx, FeedQuery{Limit: 1, Offset: 1, HideAds: true})
	if err != nil || len(web.Articles) != 1 || web.Articles[0]["article_id"] != int64(42) {
		t.Fatalf("web feed pagination: count=%d, err=%v", len(web.Articles), err)
	}
	api, err := filtered.APIFeed(ctx, APIFeedQuery{Limit: 1, Offset: 1})
	if err != nil || len(api.Items) != 1 || api.Items[0]["article_id"] != int64(42) {
		t.Fatalf("mobile feed pagination: %+v, %v", api.Pagination, err)
	}
	for _, id := range []int64{42, 43} {
		article, err := filtered.Article(ctx, id, false)
		if err != nil || article["article_id"] != id {
			t.Fatalf("direct link to %d returned article ID %v, err=%v", id, article["article_id"], err)
		}
	}
	// Related candidates honor exact-duplicate exclusion in RU (43 hidden because 42 is visible)
	// and localization fallback in sr-Latn (42 is retry_wait so 43 becomes eligible with Serbian title).
	ruRelated, err := filtered.RelatedArticleCandidates(ctx, []int64{42, 43, 44})
	if err != nil || len(ruRelated) != 2 || ruRelated[42].ID != 42 || ruRelated[44].ID != 44 {
		t.Fatalf("expected RU related candidates {42,44} without duplicate 43, got %+v, err=%v", ruRelated, err)
	}
	srRelated, err := filtered.RelatedArticleCandidates(sr, []int64{42, 43, 44})
	if err != nil || len(srRelated) != 1 || srRelated[43].Title != "Duplikat" {
		t.Fatalf("expected sr-Latn related candidate {43:'Duplikat'}, got %+v, err=%v", srRelated, err)
	}
}

func testPublicationOrder(t *testing.T, ctx context.Context, reader *Postgres, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO articles(id,source_id,title,url,published_at,fetched_at,is_advertisement,processing_state)
 VALUES (81,7,'Future','https://example.test/81','2099-01-03','2027-01-01 08:00',false,'completed'),
 (82,7,'Unknown','https://example.test/82',NULL,'2027-01-01 09:00',false,'completed'),
 (83,7,'Calendar','https://example.test/83','2027-01-01','2027-01-01 09:00',false,'completed'),
 (84,7,'Exact','https://example.test/84','2027-01-01 08:30','2027-01-01 10:00',false,'completed')`); err != nil {
		t.Fatal("date fixtures")
	}
	for offset, id := range []int64{83, 82, 84, 81} {
		feed, err := reader.Feed(ctx, FeedQuery{Offset: offset, Limit: 1, HideAds: true})
		if err != nil || len(feed.Articles) != 1 || feed.Articles[0]["id"] != id {
			t.Fatalf("feed order at %d", offset)
		}
	}
	// Released mobile apps page this API by offset in collection order.
	for offset, id := range []int64{84, 83, 82, 81} {
		api, err := reader.APIFeed(ctx, APIFeedQuery{Offset: offset, Limit: 1})
		if err != nil || len(api.Items) != 1 || api.Items[0]["article_id"] != id {
			t.Fatalf("API order at %d", offset)
		}
	}
	rss, err := reader.RSS(ctx, 4)
	if err != nil || len(rss) != 4 || rss[0].ID != 83 || rss[1].ID != 82 || rss[1].PublishedAt != nil || rss[3].ID != 81 {
		t.Fatal("RSS publication order")
	}
	if _, err = pool.Exec(ctx, `UPDATE articles SET fetched_at=(now() AT TIME ZONE 'UTC')-interval '3 hours' WHERE id=81`); err != nil {
		t.Fatal("recency fixture")
	}
	hours := 1
	feed, err := reader.Feed(ctx, FeedQuery{SinceHours: &hours, Limit: 20})
	if err != nil {
		t.Fatal("recency query")
	}
	for _, a := range feed.Articles {
		if a["id"] == int64(81) {
			t.Fatal("future date bypassed recency")
		}
	}
}

func TestTelegramPostFallback(t *testing.T) {
	text, link := telegramPostFallback([]byte(`{"source_text":"Caption","telegram_url":"https://t.me/channel/1"}`))
	if text != "Caption" || link != "https://t.me/channel/1" {
		t.Fatal("post projection")
	}
	if _, link = telegramPostFallback([]byte(`{"telegram_url":"https://t.me.example/channel/1"}`)); link != "" {
		t.Fatal("unsafe fallback")
	}
}
