package media

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/migration"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type openFence struct{}

func (openFence) Validate(context.Context, pgx.Tx) error { return nil }

func migratedPool(t *testing.T) (*pgxpool.Pool, int64, int64) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	if u, err := url.Parse(dsn); err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") {
		t.Fatal("loopback test database required")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	schema := "media_" + hex.EncodeToString(nonce[:])
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE") })
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if result, err := migration.Run(ctx, pool, true, false); err != nil || len(result.Errors) > 0 {
		t.Fatalf("migrate: %v %+v", err, result.Errors)
	}
	var tg, rss int64
	if err = pool.QueryRow(ctx, `INSERT INTO sources(name,source_type,url,enabled) VALUES('Fixture TG','telegram','https://t.me/s/fixture',true) RETURNING id`).Scan(&tg); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, `INSERT INTO sources(name,source_type,url,enabled) VALUES('Fixture RSS','rss','https://example.test/feed',true) RETURNING id`).Scan(&rss); err != nil {
		t.Fatal(err)
	}
	return pool, tg, rss
}

func insertArticle(t *testing.T, pool *pgxpool.Pool, source int64, link, image string, media any, context any) int64 {
	t.Helper()
	raw, _ := json.Marshal(media)
	var ctxValue any
	if context != nil {
		b, _ := json.Marshal(context)
		ctxValue = string(b)
	}
	var imageValue any
	if image != "" {
		imageValue = image
	}
	var id int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO articles(source_id,title,url,image_url,media_files,telegram_context,fetched_at) VALUES($1,'Synthetic',$2,$3,$4::jsonb,$5::jsonb,now()) RETURNING id`, source, link, imageValue, string(raw), ctxValue).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func emptyResult() map[string]any {
	return map[string]any{"articles_checked": 0, "articles_persisted": 0, "articles_retrying": 0, "articles_unrecoverable": 0, "assets_stored": 0}
}

func receipts(t *testing.T, pool *pgxpool.Pool) map[int64]string {
	t.Helper()
	states := map[int64]string{}
	rows, err := pool.Query(t.Context(), `SELECT article_id, state FROM media_persist_attempts`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var state string
		_ = rows.Scan(&id, &state)
		states[id] = state
	}
	return states
}

// TestPersistAgainstIsolatedDatabase exercises the candidate query, rewrite and
// receipts against a freshly migrated schema on a loopback test database.
func TestPersistAgainstIsolatedDatabase(t *testing.T) {
	ctx := context.Background()
	pool, tg, rss := migratedPool(t)
	insert := func(source int64, link, image string, media any, context any) int64 {
		return insertArticle(t, pool, source, link, image, media, context)
	}
	live := "https://cdn4.telesco.pe/file/live.jpg"
	dead := "https://cdn4.telesco.pe/file/dead.jpg"
	fresh := "https://cdn4.telesco.pe/file/fresh.jpg"
	persisted := insert(tg, "https://t.me/fixture/1", live, []map[string]any{{"type": "image", "url": live, "thumbnail": live}, {"type": "video", "url": "https://cdn4.telesco.pe/file/clip.mp4"}}, nil)
	refreshed := insert(tg, "https://example.test/story", dead, []map[string]any{{"type": "image", "url": dead}}, map[string]any{"telegram_url": "https://t.me/fixture/2"})
	lost := insert(tg, "https://example.test/other", dead, []map[string]any{{"type": "image", "url": dead}}, nil)
	videoOnly := insert(tg, "https://t.me/fixture/3", "", []map[string]any{{"type": "video", "url": "https://cdn4.telesco.pe/file/clip.mp4"}}, nil)
	rssArticle := insert(rss, "https://example.test/rss", live, []map[string]any{{"type": "image", "url": live}}, nil)

	page := `<div class="tgme_widget_message" data-post="fixture/2"><a class="tgme_widget_message_photo_wrap" style="background-image:url('` + fresh + `')"></a></div>`
	pages := New()
	pages.HTTP = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://t.me/s/fixture/2" {
			return status(404)(), nil
		}
		return ok([]byte(page))(), nil
	})}
	p, seen := cdnPersister(map[string]func() *http.Response{
		live:  ok(pngFixture(t, 1)),
		dead:  status(404),
		fresh: ok(pngFixture(t, 2)),
	})
	p.Pages = pages
	result, err := p.persist(ctx, pool, openFence{}, "https://news.example.test", map[string]any{"articles_checked": 0, "articles_persisted": 0, "articles_retrying": 0, "articles_unrecoverable": 0, "assets_stored": 0})
	if err != nil {
		t.Fatal(err)
	}
	if result["articles_checked"] != 3 || result["articles_persisted"] != 2 || result["articles_unrecoverable"] != 1 || result["assets_stored"] != 2 {
		t.Fatalf("result = %v (requests %v)", result, *seen)
	}
	read := func(id int64) (string, string) {
		var image, media string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(image_url,''), media_files::text FROM articles WHERE id=$1`, id).Scan(&image, &media); err != nil {
			t.Fatal(err)
		}
		return image, media
	}
	for _, id := range []int64{persisted, refreshed} {
		image, media := read(id)
		if !strings.HasPrefix(image, "https://news.example.test/media/") || strings.Contains(media, `"url": "https://cdn4.telesco.pe/file/live.jpg"`) || strings.Contains(media, fresh+`", "type"`) {
			t.Fatalf("article %d not rewritten: %s %s", id, image, media)
		}
		sha := strings.TrimSuffix(strings.TrimPrefix(image, "https://news.example.test/media/"), ".png")
		var size int
		if err := pool.QueryRow(ctx, `SELECT byte_size FROM media_assets WHERE sha256=$1 AND content_type='image/png'`, sha).Scan(&size); err != nil || size == 0 {
			t.Fatalf("asset %s missing: %v", sha, err)
		}
	}
	if _, media := read(persisted); !strings.Contains(media, "clip.mp4") {
		t.Fatalf("video entry lost: %s", media)
	}
	if image, _ := read(lost); image != dead {
		t.Fatalf("unrecoverable article changed: %s", image)
	}
	if image, _ := read(rssArticle); image != live {
		t.Fatal("RSS article rewritten")
	}
	states := map[int64]string{}
	rows, err := pool.Query(ctx, `SELECT article_id, state FROM media_persist_attempts`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var state string
		_ = rows.Scan(&id, &state)
		states[id] = state
	}
	rows.Close()
	if states[persisted] != "persisted" || states[refreshed] != "persisted" || states[lost] != "unrecoverable" || states[videoOnly] != "" {
		t.Fatalf("receipts = %v", states)
	}
	// A second run finds nothing left to do.
	*seen = nil
	again, err := p.persist(ctx, pool, openFence{}, "https://news.example.test", map[string]any{"articles_checked": 0, "articles_persisted": 0, "articles_retrying": 0, "articles_unrecoverable": 0, "assets_stored": 0})
	if err != nil || again["articles_checked"] != 0 || len(*seen) != 0 {
		t.Fatalf("second run = %v %v %v", again, err, *seen)
	}
}

// TestPersistRetriesPartialAndClosesEmptyRefresh covers review findings: a
// partial download keeps its successful copies under a retry receipt, a post
// that now has no media replaces the stale reference instead of looping, and
// an exhausted budget leaves the article untouched for the next run.
func TestPersistRetriesPartialAndClosesEmptyRefresh(t *testing.T) {
	ctx := context.Background()
	pool, tg, _ := migratedPool(t)
	cover := "https://cdn4.telesco.pe/file/cover.jpg"
	flaky := "https://cdn4.telesco.pe/file/flaky.jpg"
	expired := "https://cdn4.telesco.pe/file/expired.jpg"
	partial := insertArticle(t, pool, tg, "https://t.me/fixture/10", cover, []map[string]any{{"type": "image", "url": cover}, {"type": "image", "url": flaky}}, nil)
	empty := insertArticle(t, pool, tg, "https://t.me/fixture/11", expired, []map[string]any{{"type": "image", "url": expired}}, nil)

	pages := New()
	pages.HTTP = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		// The post still exists but no longer carries media.
		return ok([]byte(`<div class="tgme_widget_message" data-post="fixture/11"><div class="tgme_widget_message_text">text only</div></div>`))(), nil
	})}
	p, _ := cdnPersister(map[string]func() *http.Response{cover: ok(pngFixture(t, 4)), flaky: status(502), expired: status(404)})
	p.Pages = pages
	result, err := p.persist(ctx, pool, openFence{}, "https://news.example.test", emptyResult())
	if err != nil || result["articles_retrying"] != 1 || result["articles_persisted"] != 1 {
		t.Fatalf("result = %v %v", result, err)
	}
	var image, media string
	if err = pool.QueryRow(ctx, `SELECT COALESCE(image_url,''), media_files::text FROM articles WHERE id=$1`, partial).Scan(&image, &media); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(image, "https://news.example.test/media/") || !strings.Contains(media, flaky) {
		t.Fatalf("partial article: %s %s", image, media)
	}
	if err = pool.QueryRow(ctx, `SELECT COALESCE(image_url,''), media_files::text FROM articles WHERE id=$1`, empty).Scan(&image, &media); err != nil {
		t.Fatal(err)
	}
	if image != "" || strings.Contains(media, "telesco.pe") {
		t.Fatalf("empty refresh left stale media: %q %s", image, media)
	}
	states := receipts(t, pool)
	if states[partial] != "retry" || states[empty] != "persisted" {
		t.Fatalf("receipts = %v", states)
	}
	// The emptied article is no longer a candidate; the partial one waits an hour.
	again, err := p.persist(ctx, pool, openFence{}, "https://news.example.test", emptyResult())
	if err != nil || again["articles_checked"] != 0 {
		t.Fatalf("second run = %v %v", again, err)
	}

	// An exhausted budget leaves the article and its receipt untouched.
	slow := insertArticle(t, pool, tg, "https://t.me/fixture/12", "https://cdn4.telesco.pe/file/slow.jpg", []map[string]any{}, nil)
	p.HTTP = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	p.Budget = 50 * time.Millisecond
	if _, err = p.persist(ctx, pool, openFence{}, "https://news.example.test", emptyResult()); err != nil {
		t.Fatal(err)
	}
	if _, found := receipts(t, pool)[slow]; found {
		t.Fatal("budget-interrupted article got a receipt")
	}
}
