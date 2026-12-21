package extractor

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/PuerkitoBio/goquery"
	"github.com/itlightning/dateparse"
)

var metadataDate = regexp.MustCompile(`(?i)\b(?:\d{4}-\d{2}-\d{2}(?:T\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})?)?|\d{1,2}/\d{1,2}/\d{4}|[A-Za-z]+ \d{1,2},? \d{4}|\d{1,2} [A-Za-z]+,? \d{4})\b`)
var dayMonthComma = regexp.MustCompile(`(?i)(\d{1,2} [A-Za-z]+), (\d{4})`)

// Studenti serializes Belgrade wall time with a literal Z in its markup.
var belgrade, _ = time.LoadLocation("Europe/Belgrade") // Embedded tzdata includes this zone.
var numericZone = regexp.MustCompile(`[+-][0-9]{2}:?[0-9]{2}$`)

func publicationTime(value, source string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	var t time.Time
	var err error
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05", "2006-01-02", "2 Jan 2006", "2 January 2006", "1/2/2006", "2/1/2006"} {
		t, err = time.Parse(layout, value)
		if err == nil {
			break
		}
	}
	if err != nil {
		t, err = dateparse.ParseAny(dayMonthComma.ReplaceAllString(value, "$1 $2"))
	}
	if err != nil || t.Year() < 1990 {
		return time.Time{}, false
	}
	if strings.HasSuffix(value, "Z") && strings.Contains(value, ":") {
		if u, e := url.Parse(source); e == nil {
			host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
			if host == "studenti.org.rs" || strings.HasSuffix(host, ".studenti.org.rs") {
				t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), belgrade)
			}
		}
	}
	t = t.UTC()
	return t, t.Year() >= 1990 && t.Year() <= 9999
}

func normalizeMetadataDate(s, source string) string {
	t, ok := publicationTime(s, source)
	if !ok {
		return ""
	}
	if !strings.ContainsAny(s, "Zz+") && !strings.Contains(s, "GMT") && !strings.Contains(s, "UTC") && !numericZone.MatchString(s) {
		return t.Format("2006-01-02T15:04:05.999999999")
	}
	return t.Format(time.RFC3339Nano)
}

const unrelatedDates = `aside,nav,footer,template,noscript,[role="complementary"],[class*="comment"],[id*="comment"],[class*="related"],[id*="related"],[class*="sidebar"],[id*="sidebar"],[itemtype*="Comment"]`
const modifiedDates = `[itemprop="dateModified"],[class*="modified"],[class*="updated"],.update-date,[itemprop="dateUpdated"]`

func articleDate(d *goquery.Document, items []map[string]any, source string) string {
	jsonDate := func(article bool, keys ...string) string {
		for _, key := range keys {
			for _, it := range items {
				raw, ok := it[key].(string)
				if !ok {
					continue
				}
				types, ok := it["@type"].([]any)
				if !ok {
					types = []any{it["@type"]}
				}
				for _, typ := range types {
					name, _ := typ.(string)
					isArticle := strings.HasSuffix(name, "Article") || name == "BlogPosting" || name == "LiveBlogPosting"
					if isArticle != article || !article && name != "WebPage" {
						continue
					}
					if date := normalizeMetadataDate(raw, source); date != "" {
						return date
					}
				}
			}
		}
		return ""
	}
	if date := jsonDate(true, "datePublished", "publishedTime"); date != "" {
		return date
	}
	clean := d.Selection.Clone()
	clean.Find(unrelatedDates + "," + modifiedDates + ",script,style").Remove()
	find := func(scope *goquery.Selection, selectors ...string) string {
		for _, q := range selectors {
			matches := scope.Find(q)
			for i := range matches.Nodes {
				e := matches.Eq(i)
				if insideRecommendationContainer(e) {
					continue
				}
				if e.Is("time") {
					label := strings.ToLower(strings.TrimSpace(e.Text()))
					if prev := e.Nodes[0].PrevSibling; prev != nil && strings.TrimSpace(prev.Data) != "" {
						label = strings.ToLower(strings.TrimSpace(prev.Data)) + " " + label
					}
					if strings.HasPrefix(label, "updated") || strings.HasPrefix(label, "last modified") {
						continue
					}
				}
				raw := e.AttrOr("datetime", e.AttrOr("content", e.AttrOr("value", text(e))))
				if date := normalizeMetadataDate(raw, source); date != "" {
					return date
				}
			}
		}
		return ""
	}
	if date := find(clean, `meta[property="article:published_time"],meta[property="article:published"],meta[name="pubdate"],meta[name="publishdate"],meta[itemprop="datePublished"],meta[name="date"]`); date != "" {
		return date
	}
	if date := jsonDate(false, "datePublished", "publishedTime"); date != "" {
		return date
	}
	scope := clean.Find("article").First()
	if scope.Length() == 0 {
		scope = clean.Find("main,[role=main]").First()
	}
	if scope.Length() == 0 {
		scope = clean.Find("body")
	}
	scope.Find("article").Remove()
	if date := find(scope, `[itemprop="datePublished"],[itemprop="publishedTime"],time[pubdate],.publish-date,.published-date,.publication-date,.date-published,.pub-date`, `time[datetime],time,[itemprop="dateCreated"],.article-date,.date-time,.datetime,.timestamp,.entry-date,.post-date,.news-date,.byline .date,.meta .date,.info .date,header .date`); date != "" {
		return date
	}
	return jsonDate(true, "dateCreated")
}

func metadata(d *goquery.Document, r *Result) {
	if d == nil {
		return
	}
	r.Title = meta(d, `meta[property="og:title"]`, `meta[name="twitter:title"]`, "title", "h1")
	r.Description = meta(d, `meta[property="og:description"]`, `meta[name="twitter:description"]`, `meta[name="description"]`)
	r.Author = ""
	for _, q := range []string{`[itemprop="author"]`, `[rel="author"]`, ".author", ".byline", ".author-name", ".writer", ".journalist"} {
		s := text(selectSafe(d.Selection, q).First())
		if s != "" && runeLen(s) < 100 {
			r.Author = s
			break
		}
	}
	if r.Author == "" {
		r.Author = meta(d, `meta[name="author"]`)
	}
	items := jsonItems(d)
	r.PublicationDate = articleDate(d, items, r.URL)
	if r.ImageURL == "" {
		r.ImageURL = meta(d, `meta[property="og:image"]`, `meta[property="og:image:url"]`, `meta[name="twitter:image"]`, `meta[name="twitter:image:src"]`, `link[rel="image_src"]`)
		if strings.HasPrefix(r.ImageURL, "//") {
			r.ImageURL = "https:" + r.ImageURL
		}
		if !strings.HasPrefix(r.ImageURL, "http://") && !strings.HasPrefix(r.ImageURL, "https://") {
			r.ImageURL = ""
		}
	}
	if r.ImageURL == "" {
		var image func(any) string
		image = func(v any) string {
			switch x := v.(type) {
			case string:
				if strings.HasPrefix(x, "http") {
					return x
				}
			case map[string]any:
				return image(x["url"])
			case []any:
				if len(x) > 0 {
					return image(x[0])
				}
			}
			return ""
		}
		for _, it := range items {
			if s := image(it["image"]); s != "" {
				r.ImageURL = s
				break
			}
		}
	}
	if r.ImageURL == "" {
		for _, q := range []string{"article", "main", `[role="main"]`} {
			selectSafe(d.Selection, q).First().Find("img[src]").EachWithBreak(func(_ int, e *goquery.Selection) bool {
				src := e.AttrOr("src", "")
				if !strings.HasPrefix(src, "http") {
					return true
				}
				low := strings.ToLower(src)
				for _, p := range []string{"icon", "avatar", "logo", "pixel", "tracker", "1x1"} {
					if strings.Contains(low, p) {
						return true
					}
				}
				var w, h int
				if _, err := fmt.Sscan(e.AttrOr("width", ""), &w); err == nil {
					if _, err = fmt.Sscan(e.AttrOr("height", ""), &h); err == nil && (w < 100 || h < 100) {
						return true
					}
				}
				r.ImageURL = src
				return false
			})
			if r.ImageURL != "" {
				break
			}
		}
	}
}
