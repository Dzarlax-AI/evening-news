package repositories

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
)

type StoryPublication struct {
	Title, Summary, Source, Category, Photo string
}

// StoryPublications applies publication and media rules again at read time.
// No private snapshot text, article body or advertisement enters the reader.
func (p *Postgres) StoryPublications(ctx context.Context, ids []int64) (map[int64]StoryPublication, error) {
	out := make(map[int64]StoryPublication, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	// Serbian readers get completed translations only; untranslated publications are left out.
	title, summary, category, fallback := "a.title", "a.summary", "c.display_name", "'Другое'"
	if isSerbian(ctx) {
		title = `(SELECT l.title FROM article_localizations l WHERE l.article_id=a.id AND l.locale='sr-Latn' AND l.status='completed')`
		summary = `(SELECT l.summary FROM article_localizations l WHERE l.article_id=a.id AND l.locale='sr-Latn' AND l.status='completed')`
		category = `(SELECT cl.display_name FROM category_localizations cl WHERE cl.category_id=c.id AND cl.locale='sr-Latn')`
		fallback = "'Ostale teme'"
	}
	rows, err := p.pool.Query(ctx, `SELECT a.id,coalesce(`+title+`,''),coalesce(`+summary+`,''),coalesce(s.name,''),
 coalesce((select `+category+` from article_categories ac join categories c on c.id=ac.category_id where ac.article_id=a.id order by ac.id limit 1),`+fallback+`),
 coalesce(s.source_type,''),coalesce(a.url,''),`+displayedMedia+`,`+p.mediaEvidenceExpression()+`
 FROM articles a LEFT JOIN sources s ON s.id=a.source_id
 WHERE a.id=ANY($1::bigint[]) AND `+published(false)+` AND a.is_advertisement IS NOT TRUE`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var a StoryPublication
		var kind, rawURL string
		var media, evidence []byte
		if err := rows.Scan(&id, &a.Title, &a.Summary, &a.Source, &a.Category, &kind, &rawURL, &media, &evidence); err != nil {
			return nil, err
		}
		a.Title = cleanText(a.Title)
		if strings.TrimSpace(a.Title) == "" {
			continue
		}
		a.Summary = cleanText(a.Summary)
		var files []any
		_ = json.Unmarshal(media, &files)
		_, cover := projectArticleMediaWithCover(files, kind, rawURL, evidence)
		if cover != nil {
			u, err := url.Parse(*cover)
			if err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.HasSuffix(strings.ToLower(u.Hostname()), ".telesco.pe") {
				a.Photo = *cover
			}
		}
		out[id] = a
	}
	return out, rows.Err()
}
