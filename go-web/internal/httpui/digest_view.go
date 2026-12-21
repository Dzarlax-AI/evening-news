package httpui

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
)

type EditorialDigestView struct {
	DateLabel    string
	IssueURL     string
	EditionID    string
	Main         []DigestStoryView
	BriefGroups  []DigestBriefGroup
	MainCount    int
	BriefCount   int
	ArticleCount int
	MainLabel    string
	BriefLabel   string
	ArticleLabel string
	// Neighbouring issues for the day switcher; empty when there is none.
	PrevURL, PrevLabel string
	NextURL, NextLabel string
}

type DigestStoryView struct {
	ID               string
	Title            string
	Summary          string
	ArticleURL       string
	Sources          []DigestSourceView
	Category         string
	CategoryID       string
	PrimaryArticleID string
	ArticleIDs       []string
}

type digestSourceGroup struct {
	Name  string
	Links []DigestSourceView
}

// SourceGroups is for HTML only. API consumers still receive individual links.
func (s DigestStoryView) SourceGroups() []digestSourceGroup {
	var groups []digestSourceGroup
	index := make(map[string]int)
	for _, source := range s.Sources {
		key := strings.ToLower(strings.TrimSpace(source.Name))
		i, exists := index[key]
		if !exists {
			i = len(groups)
			index[key] = i
			groups = append(groups, digestSourceGroup{Name: source.Name})
		}
		groups[i].Links = append(groups[i].Links, source)
	}
	return groups
}

type DigestSourceView struct {
	Title string
	Name  string
	URL   string
}

type DigestBriefGroup struct {
	ID      string
	Name    string
	Stories []DigestStoryView
}

type LegacyDigestView struct {
	DateLabel    string
	Categories   []LegacyDigestCategory
	ArticleCount int
	SummaryCount int
}

type LegacyDigestCategory struct {
	ID       string
	Name     string
	Summary  string
	Articles []LegacyDigestArticle
}

type LegacyDigestArticle struct {
	ID         string
	Title      string
	Summary    string
	ArticleURL string
	Source     DigestSourceView
}

type ArticleMediaView struct {
	Thumbnail string
	Kind      string
	URL       string
	Label     string
}

type ArticleCategoryView struct {
	Color      string
	TextColor  string
	Name       string
	Confidence int
}

type ArticleView struct {
	SourceUnverified  bool
	FallbackImage     string
	Categories        []ArticleCategoryView
	AICategories      []ArticleCategoryView
	IsAdvertisement   bool
	AdReasoning       string
	AdMarkers         []string
	Images            []ArticleMediaView
	OtherMedia        []ArticleMediaView
	ID                string
	Title             string
	Summary           string
	Content           string
	SourceName        string
	SourceURL         string
	Category          string
	CategoryColor     string
	CategoryTextColor string
	PublishedAt       string
	PublishedISO      string
	FetchedISO        string
}

func buildEditorialDigestView(date time.Time, edition *repositories.EditorialDigestEdition) EditorialDigestView {
	view := EditorialDigestView{DateLabel: russianDateLabel(date), EditionID: edition.ID}
	if edition.Locale == "sr-Latn" {
		view.DateLabel = serbianDateLabel(date, true)
	}
	view.IssueURL = localizedPageURL(edition.Locale, "/digest/"+date.Format("2006-01-02"), url.Values{"edition": {edition.ID}})
	articles := make(map[string]repositories.EditorialDigestArticle, len(edition.Snapshot.Articles))
	for _, article := range edition.Snapshot.Articles {
		if validArticleID(article.ID) {
			articles[article.ID] = article
		}
	}

	mainArticleIDs := make(map[string]bool)
	articleIDsByStory := make(map[string][]string)
	mainStories := make([]DigestStoryView, 0)
	briefStories := make([]DigestStoryView, 0)
	seenMainStories := make(map[string]bool)
	for _, story := range edition.Edition.Stories {
		viewStory, ids, ok := editorialStoryView(story, articles, edition.Locale)
		if !ok {
			continue
		}
		switch story.Kind {
		case "main":
			if seenMainStories[story.ID] {
				continue
			}
			seenMainStories[story.ID] = true
			mainStories = append(mainStories, viewStory)
			for _, id := range ids {
				mainArticleIDs[id] = true
			}
		case "brief":
			briefStories = append(briefStories, viewStory)
			articleIDsByStory[viewStory.ID] = ids
		}
	}
	view.Main = mainStories
	view.MainCount = len(mainStories)
	uniqueArticleIDs := make(map[string]bool)
	for id := range mainArticleIDs {
		uniqueArticleIDs[id] = true
	}
	groupsByName := make(map[string]int)
	for _, story := range briefStories {
		storyIDs := articleIDsByStory[story.ID]
		duplicate := false
		for _, id := range storyIDs {
			if mainArticleIDs[id] || uniqueArticleIDs[id] {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		name := story.Category
		if name == "" {
			name = "Другие темы"
			if edition.Locale == "sr-Latn" {
				name = "Ostale teme"
			}
		}
		groupIndex, exists := groupsByName[name]
		if !exists {
			groupIndex = len(view.BriefGroups)
			groupsByName[name] = groupIndex
			view.BriefGroups = append(view.BriefGroups, DigestBriefGroup{ID: fmt.Sprintf("briefs-%d", groupIndex), Name: name})
		}
		view.BriefGroups[groupIndex].Stories = append(view.BriefGroups[groupIndex].Stories, story)
		for _, id := range storyIDs {
			uniqueArticleIDs[id] = true
		}
	}
	for _, group := range view.BriefGroups {
		view.BriefCount += len(group.Stories)
	}
	view.ArticleCount = len(uniqueArticleIDs)
	view.MainLabel = russianCount(view.MainCount, "главный сюжет", "главных сюжета", "главных сюжетов")
	view.BriefLabel = russianCount(view.BriefCount, "короткая новость", "короткие новости", "коротких новостей")
	view.ArticleLabel = russianCount(view.ArticleCount, "материал", "материала", "материалов")
	if edition.Locale == "sr-Latn" {
		view.MainLabel = fmt.Sprintf("Glavne priče: %d", view.MainCount)
		view.BriefLabel = fmt.Sprintf("Kratke vesti: %d", view.BriefCount)
		view.ArticleLabel = fmt.Sprintf("Članci: %d", view.ArticleCount)
		for i := range view.Main {
			view.Main[i].ArticleURL = localizedPagePath("sr-Latn", view.Main[i].ArticleURL)
		}
		for i := range view.BriefGroups {
			for j := range view.BriefGroups[i].Stories {
				view.BriefGroups[i].Stories[j].ArticleURL = localizedPagePath("sr-Latn", view.BriefGroups[i].Stories[j].ArticleURL)
			}
		}
	}
	return view
}

func editorialStoryView(story repositories.EditorialDigestStory, articles map[string]repositories.EditorialDigestArticle, locale string) (DigestStoryView, []string, bool) {
	if story.Kind != "main" && story.Kind != "brief" {
		return DigestStoryView{}, nil, false
	}
	if !validArticleID(story.PrimaryArticleID) {
		return DigestStoryView{}, nil, false
	}
	primary, exists := articles[story.PrimaryArticleID]
	if !exists || strings.TrimSpace(story.Title) == "" {
		return DigestStoryView{}, nil, false
	}
	ids := []string{story.PrimaryArticleID}
	seen := map[string]bool{story.PrimaryArticleID: true}
	for _, id := range story.ArticleIDs {
		if validArticleID(id) && !seen[id] {
			if _, ok := articles[id]; ok {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	categoryID, categoryName := strings.TrimSpace(primary.CategoryID), strings.TrimSpace(primary.CategoryName)
	if categoryID == "" {
		categoryID = "other"
	}
	if categoryName == "" {
		categoryName = "Другие темы"
		if locale == "sr-Latn" {
			categoryName = "Ostale teme"
		}
	}
	view := DigestStoryView{ID: story.ID, Title: story.Title, Summary: story.Summary, ArticleURL: "/article/" + story.PrimaryArticleID, Category: categoryName, CategoryID: categoryID, PrimaryArticleID: story.PrimaryArticleID, ArticleIDs: append([]string(nil), ids...)}
	seenSources := make(map[string]bool)
	for _, id := range ids {
		article := articles[id]
		sourceURL := safeExternalURL(article.URL)
		name := strings.TrimSpace(article.SourceName)
		if name == "" {
			continue
		}
		key := name + "\x00" + sourceURL
		if sourceURL != "" && !seenSources[key] {
			seenSources[key] = true
			view.Sources = append(view.Sources, DigestSourceView{Name: name, URL: sourceURL, Title: article.Title})
		}
	}
	return view, ids, true
}

func validArticleID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0
}

func safeExternalURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return u.String()
}

func buildLegacyDigestView(page repositories.DigestPage) LegacyDigestView {
	view := LegacyDigestView{DateLabel: russianDateLabel(page.Date), SummaryCount: len(page.Summaries)}
	summaries := make(map[string]string, len(page.Summaries))
	for _, summary := range page.Summaries {
		summaries[summary.Category] = summary.Text
	}
	seen := make(map[string]bool)
	for index, category := range page.Categories {
		id := fmt.Sprintf("category-%d", index)
		viewCategory := LegacyDigestCategory{ID: id, Name: category.Name, Summary: summaries[category.Name]}
		for _, article := range category.Articles {
			if article.ID < 1 || seen[strconv.FormatInt(article.ID, 10)] {
				continue
			}
			articleID := strconv.FormatInt(article.ID, 10)
			seen[articleID] = true
			item := LegacyDigestArticle{ID: articleID, Title: article.Title, ArticleURL: "/article/" + articleID}
			if article.Summary != nil {
				item.Summary = *article.Summary
			}
			if external := safeExternalURL(article.URL); external != "" && strings.TrimSpace(article.SourceName) != "" {
				item.Source = DigestSourceView{Name: article.SourceName, URL: external}
			}
			viewCategory.Articles = append(viewCategory.Articles, item)
			view.ArticleCount++
		}
		view.Categories = append(view.Categories, viewCategory)
	}
	categoryNames := make(map[string]bool, len(view.Categories))
	for _, category := range view.Categories {
		categoryNames[category.Name] = true
	}
	for _, summary := range page.Summaries {
		if !categoryNames[summary.Category] {
			view.Categories = append(view.Categories, LegacyDigestCategory{ID: fmt.Sprintf("category-%d", len(view.Categories)), Name: summary.Category, Summary: summary.Text})
			categoryNames[summary.Category] = true
		}
	}
	return view
}

func russianDateLabel(date time.Time) string {
	months := [...]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	return fmt.Sprintf("%d %s %d", date.Day(), months[date.Month()-1], date.Year())
}

func serbianDateLabel(date time.Time, year bool) string {
	months := [...]string{"januar", "februar", "mart", "april", "maj", "jun", "jul", "avgust", "septembar", "oktobar", "novembar", "decembar"}
	if !year {
		return fmt.Sprintf("%d. %s", date.Day(), months[date.Month()-1])
	}
	return fmt.Sprintf("%d. %s %d.", date.Day(), months[date.Month()-1], date.Year())
}

// shortDateLabel is a day and month without the year, for the day switcher.
func shortDateLabel(date time.Time, locale string) string {
	if locale == "sr-Latn" {
		return serbianDateLabel(date, false)
	}
	months := [...]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	return fmt.Sprintf("%d %s", date.Day(), months[date.Month()-1])
}

func russianCount(count int, one, few, many string) string {
	mod100 := count % 100
	form := many
	if mod100 < 11 || mod100 > 14 {
		switch count % 10 {
		case 1:
			form = one
		case 2, 3, 4:
			form = few
		}
	}
	return fmt.Sprintf("%d %s", count, form)
}

func buildArticleView(id int64, article map[string]any) ArticleView {
	view := ArticleView{ID: strconv.FormatInt(id, 10), Title: stringField(article, "title"), Summary: stringField(article, "summary"), Content: stringField(article, "content"), SourceName: stringField(article, "source_name"), SourceURL: safeExternalURL(stringField(article, "url")), Category: stringField(article, "category"), PublishedISO: stringField(article, "published_at"), FetchedISO: stringField(article, "fetched_at")}

	view.SourceUnverified, _ = article["source_unverified"].(bool)
	view.IsAdvertisement, _ = article["is_advertisement"].(bool)
	view.AdReasoning = stringField(article, "ad_reasoning")
	if markers, ok := article["ad_markers"].([]any); ok {
		for _, marker := range markers {
			if text, ok := marker.(string); ok {
				view.AdMarkers = append(view.AdMarkers, text)
			}
		}
	}
	for _, pair := range []struct {
		key    string
		target *[]ArticleCategoryView
		ai     bool
	}{{"categories", &view.Categories, false}, {"ai_categories", &view.AICategories, true}} {
		if list, ok := article[pair.key].([]any); ok {
			for _, raw := range list {
				if item, ok := raw.(map[string]any); ok {
					name := stringField(item, "display_name")
					if pair.ai {
						name = stringField(item, "ai_category")
					}
					if name == "" {
						name = stringField(item, "name")
					}
					if name == "" {
						name = stringField(item, "category")
					}
					if pair.ai {
						if mapped := stringField(item, "mapped_to"); mapped != "" {
							name += " → " + mapped
						}
					}
					confidence, _ := item["confidence"].(float64)
					if name != "" {
						color, textColor := categoryColors(stringField(item, "color"))
						*pair.target = append(*pair.target, ArticleCategoryView{Name: name, Confidence: int(confidence*100 + 0.5), Color: color, TextColor: textColor})
					}
				}
			}
		}
	}
	view.CategoryColor, view.CategoryTextColor = categoryColors("")
	if len(view.Categories) > 0 {
		view.Category = view.Categories[0].Name
		view.CategoryColor, view.CategoryTextColor = view.Categories[0].Color, view.Categories[0].TextColor
	}
	for _, key := range []string{"image_url", "primary_image"} {
		if u := safeExternalURL(stringField(article, key)); u != "" {
			view.FallbackImage = u
			break
		}
	}
	seen := map[string]bool{}
	if media, ok := article["media_files"].([]any); ok {
		for _, raw := range media {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			kind := stringField(item, "type")
			u := safeExternalURL(stringField(item, "url"))
			if u == "" || seen[u] {
				continue
			}
			label := stringField(item, "filename")
			if label == "" {
				label = kind
			}
			switch kind {
			case "image":
				thumbnail := safeExternalURL(stringField(item, "thumbnail_url"))
				if thumbnail == "" {
					thumbnail = safeExternalURL(stringField(item, "thumbnail"))
				}
				if thumbnail == "" {
					thumbnail = u
				}
				view.Images = append(view.Images, ArticleMediaView{URL: u, Label: label, Thumbnail: thumbnail})
			case "video", "audio", "document", "gif", "sticker", "animated_sticker":
				view.OtherMedia = append(view.OtherMedia, ArticleMediaView{URL: u, Label: label, Kind: playableMediaKind(kind, u)})
			default:
				continue
			}
			seen[u] = true
		}
	}
	if len(view.Images) == 0 {
		for _, key := range []string{"image_url", "primary_image"} {
			if u := safeExternalURL(stringField(article, key)); u != "" {
				view.Images = append(view.Images, ArticleMediaView{URL: u, Label: "Image", Thumbnail: u})
				break
			}
		}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02T15:04:05"} {
		if published, err := time.Parse(layout, view.PublishedISO); err == nil {
			if published.After(time.Now()) {
				view.PublishedISO = ""
				break
			}
			if published.Equal(published.Truncate(24 * time.Hour)) {
				view.PublishedISO = published.UTC().Format(time.DateOnly)
				view.PublishedAt = published.UTC().Format("02.01.2006")
				break
			}
			view.PublishedISO = published.UTC().Format(time.RFC3339Nano)
			view.PublishedAt = published.UTC().Format("02.01.2006, 15:04 UTC")
			break
		}
	}
	return view
}

func categoryColors(value string) (string, string) {
	if len(value) != 7 || value[0] != '#' {
		value = "#6c757d"
	}
	for _, c := range value[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			value = "#6c757d"
			break
		}
	}
	rgb, err := strconv.ParseUint(value[1:], 16, 24)
	if err != nil {
		value = "#6c757d"
		rgb = 0x6c757d
	}
	r, g, b := (rgb>>16)&255, (rgb>>8)&255, rgb&255
	if (299*r + 587*g + 114*b) > 127500 {
		return value, "#000000"
	}
	return value, "#ffffff"
}

func playableMediaKind(kind, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	path := strings.ToLower(u.Path)
	extensions := map[string][]string{"video": {".mp4", ".webm", ".ogg"}, "audio": {".mp3", ".wav", ".m4a", ".ogg", ".opus"}}
	for _, ext := range extensions[kind] {
		if strings.HasSuffix(path, ext) {
			return kind
		}
	}
	return ""
}

func stringField(values map[string]any, key string) string {
	value, ok := values[key].(string)
	if !ok {
		return ""
	}
	return value
}
