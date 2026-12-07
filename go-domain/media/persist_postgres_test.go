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

	"github.com/Dzarlax-AI/evening-news/go-domain/migration"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type openFence struct{}

func (openFence) Validate(context.Context, pgx.Tx) error { return nil }

// TestPersistAgainstIsolatedDatabase exercises the candidate query, rewrite and
// receipts against a freshly migrated schema on a loopback test database.
func TestPersistAgainstIsolatedDatabase(t *testing.T) {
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
	defer admin.Close(ctx)
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	schema := "media_" + hex.EncodeToString(nonce[:])
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE") }()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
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
	insert := func(source int64, link, image string, media any, context any) int64 {
		t.Helper()
		raw, _ := json.Marshal(media)
		var ctxValue any
		if context != nil {
			b, _ := json.Marshal(context)
			ctxValue = string(b)
		}
		var id int64
		var imageValue any
		if image != "" {
			imageValue = image
		}
		if err := pool.QueryRow(ctx, `INSERT INTO articles(source_id,title,url,image_url,media_files,telegram_context,fetched_at) VALUES($1,'Synthetic',$2,$3,$4::jsonb,$5::jsonb,now()) RETURNING id`, source, link, imageValue, string(raw), ctxValue).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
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
