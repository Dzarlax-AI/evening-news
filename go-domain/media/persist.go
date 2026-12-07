package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/Dzarlax-AI/evening-news/go/extractor"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Telegram CDN links (cdnN.telesco.pe/file/...) expire within days. Persister
// copies those images into media_assets and rewrites the article to stable
// SITE_BASE_URL/media/<sha256>.<ext> links served by news-web.

var telegramCDNHostRE = regexp.MustCompile(`^cdn[0-9]{1,3}\.telesco\.pe$`)

const (
	persistStatePersisted     = "persisted"
	persistStateRetry         = "retry"
	persistStateUnrecoverable = "unrecoverable"
)

var errMediaGone = errors.New("media link expired")

var errBudgetExhausted = errors.New("media persist budget exhausted")

// fence is the part of authority.Fence the persister needs; tests substitute it.
type fence interface {
	Validate(context.Context, pgx.Tx) error
}

// candidateSQL selects Telegram-source articles that still reference CDN images.
// Never-attempted and previously persisted (refreshed) rows come first, newest
// first; failed rows are retried at most hourly until they become unrecoverable.
const candidateSQL = `SELECT a.id, COALESCE(a.url,''), s.url, COALESCE(a.image_url,''),
	COALESCE(a.media_files::jsonb,'[]'::jsonb)::text, COALESCE(a.telegram_context->>'telegram_url','')
FROM articles a
JOIN sources s ON s.id = a.source_id
LEFT JOIN media_persist_attempts m ON m.article_id = a.id
WHERE s.source_type = 'telegram'
	AND (a.image_url ~ '^https://cdn[0-9]+\.telesco\.pe/file/'
		OR jsonb_path_exists(COALESCE(a.media_files::jsonb,'[]'::jsonb),
			'$[*] ? ((@.type == "image" && @.url like_regex "^https://cdn[0-9]+\\.telesco\\.pe/file/") || @.thumbnail like_regex "^https://cdn[0-9]+\\.telesco\\.pe/file/")'))
	AND (m.article_id IS NULL OR m.state = 'persisted'
		OR (m.state = 'retry' AND m.last_attempt_at < clock_timestamp() - interval '1 hour'))
ORDER BY (m.article_id IS NULL OR m.state = 'persisted') DESC, a.id DESC
LIMIT $1`

type Persister struct {
	// HTTP downloads CDN images. Redirects are never followed.
	HTTP *http.Client
	// Pages re-reads public t.me post pages when a stored link has expired.
	Pages *Service
	// SiteBase is the public origin that serves /media/ (SITE_BASE_URL).
	SiteBase       string
	MaxImageBytes  int64
	Batch          int
	MaxAttempts    int
	MaxPerArticle  int
	Budget         time.Duration
	RequestTimeout time.Duration
}

func NewPersister(siteBase string, pages *Service) *Persister {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return &Persister{
		HTTP:           &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Pages:          pages,
		SiteBase:       siteBase,
		MaxImageBytes:  5 * 1024 * 1024,
		Batch:          30,
		MaxAttempts:    3,
		MaxPerArticle:  10,
		Budget:         2 * time.Minute,
		RequestTimeout: 20 * time.Second,
	}
}

// PublicBase validates SITE_BASE_URL: HTTPS, or HTTP only on loopback.
func PublicBase(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", false
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", false
		}
	default:
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// TelegramCDNURL reports whether raw is an expiring Telegram CDN media link.
func TelegramCDNURL(raw string) bool {
	if len(raw) > 4096 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" && telegramCDNHostRE.MatchString(strings.ToLower(u.Host)) && strings.HasPrefix(u.Path, "/file/")
}

type candidate struct {
	id                              int64
	articleURL, sourceURL, imageURL string
	mediaRaw, telegramURL           string
}

type asset struct {
	sha, contentType string
	data             []byte
}

func (a asset) ext() string {
	switch a.contentType {
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	}
	return "jpg"
}

// Persist processes one bounded batch and returns a small metrics result.
func (p *Persister) Persist(ctx context.Context, f authority.Fence) (map[string]any, error) {
	result := map[string]any{"articles_checked": 0, "articles_persisted": 0, "articles_retrying": 0, "articles_unrecoverable": 0, "assets_stored": 0}
	base, ok := PublicBase(p.SiteBase)
	if !ok {
		result["status"] = "site_base_unavailable"
		return result, nil
	}
	return p.persist(ctx, f.Pool, f, base, result)
}

func (p *Persister) persist(ctx context.Context, pool *pgxpool.Pool, f fence, base string, result map[string]any) (map[string]any, error) {
	candidates, err := p.candidates(ctx, pool, f)
	if err != nil {
		return nil, err
	}
	// Network work (downloads and post refreshes) runs under the batch budget,
	// so an active article cannot outlive it. Receipts use the parent context:
	// an article interrupted by the budget is left untouched for the next run.
	netCtx, cancel := context.WithTimeout(ctx, p.Budget)
	defer cancel()
	for _, c := range candidates {
		if netCtx.Err() != nil {
			break
		}
		outcome, stored, err := p.persistArticle(ctx, netCtx, pool, f, base, c)
		if errors.Is(err, errBudgetExhausted) {
			break
		}
		if err != nil {
			if errors.Is(err, authority.ErrStale) || errors.Is(err, authority.ErrAuthorityUnavailable) || ctx.Err() != nil {
				return nil, err
			}
			continue
		}
		result["articles_checked"] = result["articles_checked"].(int) + 1
		result["assets_stored"] = result["assets_stored"].(int) + stored
		switch outcome {
		case persistStatePersisted:
			result["articles_persisted"] = result["articles_persisted"].(int) + 1
		case persistStateRetry:
			result["articles_retrying"] = result["articles_retrying"].(int) + 1
		case persistStateUnrecoverable:
			result["articles_unrecoverable"] = result["articles_unrecoverable"].(int) + 1
		}
	}
	return result, nil
}

func (p *Persister) candidates(ctx context.Context, pool *pgxpool.Pool, f fence) ([]candidate, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer rollback(tx)
	if err = f.Validate(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, candidateSQL, p.Batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []candidate
	for rows.Next() {
		var c candidate
		if err = rows.Scan(&c.id, &c.articleURL, &c.sourceURL, &c.imageURL, &c.mediaRaw, &c.telegramURL); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func rollback(tx pgx.Tx) {
	c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = tx.Rollback(c)
}

// planned is the rewritten media for one article.
type planned struct {
	imageURL  string
	media     []map[string]any
	assets    map[string]asset
	remaining int
	// changed is set when the article's stored media must be rewritten.
	changed bool
}

func (p *Persister) persistArticle(ctx, netCtx context.Context, pool *pgxpool.Pool, f fence, base string, c candidate) (string, int, error) {
	var media []map[string]any
	if json.Unmarshal([]byte(c.mediaRaw), &media) != nil {
		media = nil
	}
	plan, gone, err := p.download(netCtx, base, c.imageURL, media)
	if netCtx.Err() != nil {
		return "", 0, errBudgetExhausted
	}
	if err != nil {
		// Keep every image that did download; the failed ones stay for later.
		return p.record(ctx, pool, f, c, plan, persistStateRetry)
	}
	if !gone && len(plan.assets) == 0 && plan.remaining == 0 {
		// The query matched links this stricter parser will not fetch: close
		// the receipt so the row does not occupy every future batch.
		return p.record(ctx, pool, f, c, nil, persistStateUnrecoverable)
	}
	if gone {
		fresh, found, refreshErr := p.refreshed(netCtx, c)
		switch {
		case netCtx.Err() != nil:
			return "", 0, errBudgetExhausted
		case refreshErr != nil:
			return p.record(ctx, pool, f, c, plan, persistStateRetry)
		case !found:
			return p.record(ctx, pool, f, c, plan, persistStateUnrecoverable)
		}
		freshImage := c.imageURL
		if TelegramCDNURL(c.imageURL) {
			freshImage = firstImage(fresh)
		}
		replanned, stillGone, err := p.download(netCtx, base, freshImage, mergeFresh(media, fresh))
		if netCtx.Err() != nil {
			return "", 0, errBudgetExhausted
		}
		// The post was re-read, so its current media replaces the stale list
		// even when nothing needs downloading (e.g. the post has no media now).
		replanned.changed = true
		if err != nil || stillGone {
			return p.record(ctx, pool, f, c, replanned, persistStateRetry)
		}
		plan = replanned
	}
	state := persistStatePersisted
	if plan.remaining > 0 {
		state = persistStateRetry
	}
	return p.record(ctx, pool, f, c, plan, state)
}

// download fetches every CDN image referenced by the article and plans the
// rewrite. gone reports that at least one link has expired.
func (p *Persister) download(ctx context.Context, base, imageURL string, media []map[string]any) (*planned, bool, error) {
	plan := &planned{imageURL: imageURL, assets: map[string]asset{}}
	fetched := map[string]*asset{}
	gone := false
	var transient error
	resolve := func(raw string) (string, bool) {
		if !TelegramCDNURL(raw) {
			return raw, false
		}
		if a, seen := fetched[raw]; seen {
			if a == nil {
				return raw, true
			}
			plan.changed = true
			return base + "/media/" + a.sha + "." + a.ext(), false
		}
		if len(fetched) >= p.MaxPerArticle {
			return raw, true
		}
		a, err := p.fetchImage(ctx, raw)
		if err != nil {
			fetched[raw] = nil
			if errors.Is(err, errMediaGone) {
				gone = true
			} else {
				transient = err
			}
			return raw, true
		}
		fetched[raw] = &a
		plan.assets[a.sha] = a
		plan.changed = true
		return base + "/media/" + a.sha + "." + a.ext(), false
	}
	var missing bool
	if plan.imageURL, missing = resolve(imageURL); missing {
		plan.remaining++
	}
	plan.media = make([]map[string]any, 0, len(media))
	durableImages := map[string]bool{}
	for _, item := range media {
		copyItem := make(map[string]any, len(item)+1)
		for k, v := range item {
			copyItem[k] = v
		}
		origin := ""
		if item["type"] == "image" {
			if raw, _ := item["url"].(string); TelegramCDNURL(raw) {
				if copyItem["url"], missing = resolve(raw); missing {
					plan.remaining++
				} else {
					origin = raw
				}
			}
		}
		if raw, _ := item["thumbnail"].(string); TelegramCDNURL(raw) {
			if copyItem["thumbnail"], missing = resolve(raw); missing {
				plan.remaining++
			} else if origin == "" && item["type"] == "image" {
				origin = raw
			}
		}
		if origin != "" {
			copyItem["origin_url"] = origin
		}
		// A refreshed post re-lists images that an earlier attempt already
		// persisted; identical bytes give the identical durable URL, so keep
		// only the first entry for it.
		if u, _ := copyItem["url"].(string); item["type"] == "image" && strings.HasPrefix(u, base+"/media/") {
			if durableImages[u] {
				plan.changed = true
				continue
			}
			durableImages[u] = true
		}
		plan.media = append(plan.media, copyItem)
	}
	if transient != nil && !gone {
		return plan, false, transient
	}
	return plan, gone, nil
}

func (p *Persister) fetchImage(ctx context.Context, raw string) (asset, error) {
	reqCtx, cancel := context.WithTimeout(ctx, p.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, raw, nil)
	if err != nil {
		return asset{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Accept", "image/*")
	resp, err := p.HTTP.Do(req)
	if err != nil {
		return asset{}, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusForbidden:
		return asset{}, errMediaGone
	case resp.StatusCode != http.StatusOK:
		return asset{}, errors.New("media download failed")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, p.MaxImageBytes+1))
	if err != nil {
		return asset{}, err
	}
	if len(data) == 0 || int64(len(data)) > p.MaxImageBytes {
		return asset{}, errors.New("media size is out of bounds")
	}
	contentType := http.DetectContentType(data)
	switch contentType {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		return asset{}, errors.New("media is not a supported image")
	}
	sum := sha256.Sum256(data)
	return asset{sha: hex.EncodeToString(sum[:]), contentType: contentType, data: data}, nil
}

// refreshed reads the current media of the original post. found is false when
// the post cannot be addressed or no longer exists.
func (p *Persister) refreshed(ctx context.Context, c candidate) ([]map[string]any, bool, error) {
	if p.Pages == nil {
		return nil, false, nil
	}
	target, id, ok := PostTarget(c.articleURL, c.sourceURL)
	if !ok {
		target, id, ok = PostTarget(c.telegramURL, c.sourceURL)
	}
	if !ok {
		return nil, false, nil
	}
	page, status, err := p.Pages.fetchPage(ctx, target)
	switch {
	case err != nil:
		return nil, false, err
	case status == http.StatusNotFound || status == http.StatusGone || (status >= 300 && status < 400):
		// The post or the public channel preview no longer exists.
		return nil, false, nil
	case status != http.StatusOK:
		// Rate limits and server errors are temporary: keep the receipt retryable.
		return nil, false, errors.New("telegram post page unavailable")
	case page == "":
		return nil, false, nil
	}
	files, found, err := extractor.ParseTelegramPostMediaBounded(page, target, id, int(p.Pages.MaxBytes*4))
	if err != nil || !found {
		return nil, false, err
	}
	return files, true, nil
}

// mergeFresh replaces stale Telegram CDN entries with the post's current media
// at the position of the first stale entry and keeps every other entry.
func mergeFresh(old, fresh []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(old)+len(fresh))
	inserted := false
	for _, item := range old {
		u, _ := item["url"].(string)
		thumb, _ := item["thumbnail"].(string)
		if TelegramCDNURL(u) || TelegramCDNURL(thumb) {
			if !inserted {
				out = append(out, fresh...)
				inserted = true
			}
			continue
		}
		out = append(out, item)
	}
	if !inserted {
		out = append(fresh, out...)
	}
	return out
}

func firstImage(media []map[string]any) string {
	for _, item := range media {
		if item["type"] == "image" {
			if u, ok := item["url"].(string); ok {
				return u
			}
		}
	}
	return ""
}

// record writes the assets, the rewritten media and the attempt receipt in one
// short transaction, provided the article media did not change meanwhile.
func (p *Persister) record(ctx context.Context, pool *pgxpool.Pool, f fence, c candidate, plan *planned, state string) (string, int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", 0, err
	}
	defer rollback(tx)
	if err = f.Validate(ctx, tx); err != nil {
		return "", 0, err
	}
	var image, mediaText string
	err = tx.QueryRow(ctx, `SELECT COALESCE(image_url,''), COALESCE(media_files::jsonb,'[]'::jsonb)::text FROM articles WHERE id=$1 FOR UPDATE`, c.id).Scan(&image, &mediaText)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	if image != c.imageURL || mediaText != c.mediaRaw {
		return "", 0, nil
	}
	stored := 0
	if plan != nil && plan.changed {
		for _, a := range plan.assets {
			tag, err := tx.Exec(ctx, `INSERT INTO media_assets(sha256,content_type,byte_size,bytes) VALUES($1,$2,$3,$4) ON CONFLICT (sha256) DO NOTHING`, a.sha, a.contentType, len(a.data), a.data)
			if err != nil {
				return "", 0, err
			}
			stored += int(tag.RowsAffected())
		}
		encoded, err := json.Marshal(plan.media)
		if err != nil {
			return "", 0, err
		}
		var imageValue any
		if plan.imageURL != "" {
			imageValue = plan.imageURL
		}
		if _, err = tx.Exec(ctx, `UPDATE articles SET image_url=$2, media_files=$3::jsonb WHERE id=$1`, c.id, imageValue, string(encoded)); err != nil {
			return "", 0, err
		}
	}
	if state == persistStateRetry {
		var attempts int
		err = tx.QueryRow(ctx, `SELECT attempts FROM media_persist_attempts WHERE article_id=$1 AND state='retry'`, c.id).Scan(&attempts)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", 0, err
		}
		if attempts+1 >= p.MaxAttempts {
			state = persistStateUnrecoverable
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO media_persist_attempts(article_id,state,attempts,last_attempt_at) VALUES($1,$2,1,clock_timestamp())
		ON CONFLICT (article_id) DO UPDATE SET state=EXCLUDED.state,
			attempts=CASE WHEN media_persist_attempts.state='retry' AND EXCLUDED.state<>'persisted' THEN LEAST(media_persist_attempts.attempts+1,1000) ELSE 1 END,
			last_attempt_at=EXCLUDED.last_attempt_at`, c.id, state); err != nil {
		return "", 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return "", 0, err
	}
	return state, stored, nil
}
