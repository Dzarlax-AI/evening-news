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
	rows, err := p.pool.Query(ctx, `SELECT a.id,coalesce(a.title,''),coalesce(a.summary,''),coalesce(s.name,''),
 coalesce((select c.display_name from article_categories ac join categories c on c.id=ac.category_id where ac.article_id=a.id order by ac.id limit 1),'Другое'),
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
