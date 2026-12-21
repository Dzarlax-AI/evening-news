package extractor

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

var ErrPageMonitorSelector = errors.New("unsupported_selector")

const pageMonitorRetainedOutputLimit = 8 * 1024 * 1024

type PageMonitorSelectors struct {
	Article []string `json:"article,omitempty"`
	Title   []string `json:"title,omitempty"`
	Date    []string `json:"date,omitempty"`
	Link    []string `json:"link,omitempty"`
}

type PageMonitorItem struct {
	Title       string     `json:"title"`
	Link        string     `json:"link"`
	Description string     `json:"description"`
	ImageURL    string     `json:"image_url,omitempty"`
	Published   *time.Time `json:"published"`
	ContentType string     `json:"content_type"`
	ID          string     `json:"id"`
	Source      string     `json:"source"`
	SourceURL   string     `json:"source_url"`
}

type PageMonitorOptions struct {
	Context                   context.Context
	URL                       string
	HTML                      string
	Now                       time.Time
	Limit                     int
	Offset                    int
	MinTitleLength            int
	Selectors                 PageMonitorSelectors
	SourceName                string
	LearnedContainerSelectors []string
	LearnedTitleSelectors     []string
	LearnedLinkSelectors      []string
	LearnedDateSelectors      []string
	LearnedGeneral            []PageMonitorGeneralSelector
}

type PageMonitorGeneralSelector struct {
	Selector   string  `json:"selector"`
	Confidence float64 `json:"confidence"`
}

// ParsePageMonitorList extracts a bounded list from one parsed document. Selector
// groups preserve Python's priority order, including learned confidence order.
func ParsePageMonitorList(in PageMonitorOptions) ([]PageMonitorItem, []string, error) {
	if in.Context == nil {
		in.Context = context.Background()
	}
	if len(in.HTML) > 5*1024*1024 {
		return nil, nil, ErrOutputLimit
	}
	if in.Limit == 0 {
		in.Limit = 20
	}
	if in.Limit < 1 || in.Limit > 100 {
		return nil, nil, errors.New("invalid_limit")
	}
	if in.Offset < 0 || in.Offset >= in.Limit {
		return nil, nil, errors.New("invalid_offset")
	}
	if in.MinTitleLength == 0 {
		in.MinTitleLength = 10
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	if in.Now.Location() != time.UTC {
		in.Now = in.Now.UTC()
	}
	// Configured selectors are explicit caller input and stay strict. Learned
	// selectors are persisted best-effort hints; malformed ones are skipped.
	for _, group := range [][]string{in.Selectors.Article, in.Selectors.Title, in.Selectors.Date, in.Selectors.Link} {
		for _, selector := range group {
			if _, e := cascadia.Compile(selector); e != nil {
				return nil, nil, fmt.Errorf("%w: %s", ErrPageMonitorSelector, selector)
			}
		}
	}
	for _, learned := range in.LearnedGeneral {
		if !finitePageMonitorConfidence(learned.Confidence) {
			return nil, nil, errors.New("invalid_learned_confidence")
		}
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(in.HTML))
	if err != nil {
		return nil, nil, err
	}
	rawItems := []PageMonitorItem{}
	seenItems := map[[32]byte]struct{}{}
	uniqueCount := 0
	rawCount := 0
	retainedBytes := 0
	outputLimitReached := false
	used := []string{}
	collect := func(selectors []string, stopAtFirst bool, rawLimit int) {
		for _, selector := range selectors {
			if in.Context.Err() != nil || outputLimitReached {
				return
			}
			matcher, compileErr := cascadia.Compile(selector)
			if compileErr != nil {
				continue
			}
			before := rawCount
			doc.FindMatcher(matcher).EachWithBreak(func(_ int, element *goquery.Selection) bool {
				if in.Context.Err() != nil {
					return false
				}
				item, ok := pageMonitorItem(in, element, in.Now)
				if ok {
					rawCount++
					keyText := "url:" + item.Link
					if item.Link == in.URL {
						// Items without a distinct link still share the monitor's source URL.
						keyText = "title:" + cases.Lower(language.Und).String(strings.TrimSpace(item.Title))
					}
					key := sha256.Sum256([]byte(keyText))
					if _, duplicate := seenItems[key]; !duplicate && uniqueCount < in.Limit {
						seenItems[key] = struct{}{}
						uniqueCount++
						if uniqueCount > in.Offset {
							itemBytes := pageMonitorRetainedItemBytes(item)
							if itemBytes > pageMonitorRetainedOutputLimit-retainedBytes {
								outputLimitReached = true
								return false
							}
							rawItems = append(rawItems, item)
							retainedBytes += itemBytes
						}
					}
					// The Python source finishes the current selector before checking
					// its raw article count against the configured limit. Keeping only
					// unique output items bounds memory while preserving that behavior.
					if uniqueCount >= in.Limit {
						return false
					}
				}
				return true
			})
			if outputLimitReached {
				return
			}
			if rawCount > before {
				used = append(used, selector)
				if stopAtFirst {
					break
				}
			}
			if rawLimit > 0 && rawCount >= rawLimit {
				break
			}
		}
	}
	if len(in.LearnedContainerSelectors) > 0 {
		collect(in.LearnedContainerSelectors, true, 0)
	}
	general := append([]PageMonitorGeneralSelector(nil), in.LearnedGeneral...)
	sort.SliceStable(general, func(i, j int) bool { return general[i].Confidence > general[j].Confidence })
	generalCount := 0
	if uniqueCount == 0 {
		for _, g := range general {
			if g.Confidence > .7 {
				collect([]string{g.Selector}, true, 0)
				generalCount++
				if uniqueCount > 0 || generalCount >= 3 {
					break
				}
			}
		}
	}
	if uniqueCount == 0 {
		collect(in.Selectors.Article, false, in.Limit)
	}
	items := rawItems
	if err := in.Context.Err(); err != nil {
		return items, used, err
	}
	if outputLimitReached {
		return items, used, ErrOutputLimit
	}
	return items, used, nil
}

func pageMonitorRetainedItemBytes(item PageMonitorItem) int {
	return len(item.Title) + len(item.Link) + len(item.Description) + len(item.ImageURL) + len(item.ContentType) +
		len(item.ID) + len(item.Source) + len(item.SourceURL) + 256
}

func finitePageMonitorConfidence(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func pageMonitorItem(in PageMonitorOptions, element *goquery.Selection, now time.Time) (PageMonitorItem, bool) {
	title := pageMonitorTextBySelectors(in.Context, element, append(append([]string{}, in.LearnedTitleSelectors...), in.Selectors.Title...))
	if in.Context.Err() != nil {
		return PageMonitorItem{}, false
	}
	if title == "" {
		title = pageMonitorText(element, false)
		if len([]rune(title)) > 200 {
			title = string([]rune(title)[:200])
		}
	}
	if title == "" || utf8.RuneCountInString(title) < in.MinTitleLength {
		return PageMonitorItem{}, false
	}
	link, linkFound := pageMonitorLink(in.Context, element, in.LearnedLinkSelectors)
	if in.Context.Err() != nil {
		return PageMonitorItem{}, false
	}
	if linkFound && !strings.HasPrefix(link, "#") {
		base, baseErr := url.Parse(in.URL)
		ref, refErr := url.Parse(link)
		if baseErr == nil && refErr == nil {
			resolved := base.ResolveReference(ref)
			if pageMonitorHTTPLink(resolved) {
				link = resolved.String()
			} else {
				link = in.URL
			}
		} else {
			link = in.URL
		}
	} else {
		link = in.URL
	}
	scope := listingDateScope(element)
	published, ok := pageMonitorSelectedDate(in.Context, scope, in.LearnedDateSelectors, true, now, in.URL)
	if in.Context.Err() != nil {
		return PageMonitorItem{}, false
	}
	if !ok {
		published, ok = pageMonitorSelectedDate(in.Context, scope, in.Selectors.Date, false, now, in.URL)
	}
	if !ok {
		text := pageMonitorText(scope, false)
		if len([]rune(text)) > 300 {
			text = string([]rune(text)[:300])
		}
		published, ok = pageMonitorDateFromText(text, now)
	}
	var date *time.Time
	if ok && published.Year() >= 1990 {
		date = &published
	}
	description := pageMonitorText(listingExcerpt(element), true)
	if len([]rune(description)) > 500 {
		description = string([]rune(description)[:500]) + "..."
	}
	contentType := pageMonitorContentType(title + " " + description)
	if in.Context.Err() != nil {
		return PageMonitorItem{}, false
	}
	return PageMonitorItem{Title: title, Link: link, Description: description, ImageURL: listingImage(element, in.URL), Published: date, ContentType: contentType, ID: pageMonitorMD5(title + link), Source: in.SourceName, SourceURL: in.URL}, true
}

func listingExcerpt(card *goquery.Selection) *goquery.Selection {
	for _, selector := range []string{".brief-summary", ".excerpt", "p.summary", ".post-excerpt", ".entry-summary"} {
		if excerpt := card.Find(selector).First(); pageMonitorText(excerpt, true) != "" {
			return excerpt
		}
	}
	return card
}

func listingImage(card *goquery.Selection, base string) string {
	var image string
	card.Find("img").EachWithBreak(func(_ int, img *goquery.Selection) bool {
		for _, key := range []string{"data-src", "data-lazy-src", "src"} {
			if image = safeRSSHTTPURL(strings.TrimSpace(img.AttrOr(key, "")), base); image != "" {
				return false
			}
		}
		return true
	})
	return image
}

func pageMonitorHTTPLink(link *url.URL) bool {
	// Python's article wire model accepts only ordinary HTTP(S) links. Replace
	// script, contact, credentialed, oversized, and malformed targets with the
	// source URL so one bad href cannot invalidate the entire extracted batch.
	return link != nil && (link.Scheme == "http" || link.Scheme == "https") && link.Hostname() != "" && link.User == nil && link.Opaque == "" && len(link.String()) <= 8192
}

func pageMonitorTextBySelectors(ctx context.Context, s *goquery.Selection, selectors []string) string {
	for _, q := range selectors {
		if ctx.Err() != nil {
			return ""
		}
		if s == nil || s.Length() == 0 {
			return ""
		}
		m, e := cascadia.Compile(q)
		if e != nil {
			continue
		}
		t := pageMonitorText(s.FindMatcher(m).First(), false)
		if t != "" {
			return t
		}
	}
	return ""
}
func pageMonitorLink(ctx context.Context, s *goquery.Selection, selectors []string) (string, bool) {
	for _, q := range selectors {
		if ctx.Err() != nil {
			return "", false
		}
		if s == nil || s.Length() == 0 {
			return "", false
		}
		m, e := cascadia.Compile(q)
		if e != nil {
			continue
		}
		selected := s.FindMatcher(m).First()
		v, ok := selected.Attr("href")
		if selected.Length() > 0 && ok && v != "" && !strings.HasPrefix(v, "#") {
			return v, true
		}
	}
	descendant := s.Find("a[href]").First()
	if descendant.Length() > 0 {
		v, _ := descendant.Attr("href")
		if v == "" || strings.HasPrefix(v, "#") {
			return "", false
		}
		return v, true
	}
	if s.Is("a[href]") {
		v, _ := s.Attr("href")
		if v != "" && !strings.HasPrefix(v, "#") {
			return v, true
		}
	}
	parent := s.ParentsFiltered("a[href]").First()
	if parent.Length() > 0 {
		v, _ := parent.Attr("href")
		return v, true
	}
	return "", false
}

// A heading may be only part of the clickable card. Never widen the
// search to a list or a parent containing other links.
func listingDateScope(s *goquery.Selection) *goquery.Selection {
	if link := s.Closest("a[href]"); link.Length() > 0 {
		s = link
	}
	if s.Find(modifiedDates).Length() > 0 {
		s = s.Clone()
		s.Find(modifiedDates).Remove()
	}
	return s
}

func pageMonitorSelectedDate(ctx context.Context, s *goquery.Selection, selectors []string, learned bool, now time.Time, source string) (time.Time, bool) {
	for _, q := range selectors {
		if ctx.Err() != nil {
			return time.Time{}, false
		}
		if s == nil || s.Length() == 0 {
			return time.Time{}, false
		}
		m, e := cascadia.Compile(q)
		if e != nil {
			continue
		}
		dateElement := s.FindMatcher(m).First()
		if dateElement.Length() == 0 {
			continue
		}
		v, _ := dateElement.Attr("datetime")
		if v != "" {
			if d, ok := listingDate(v, now, source); ok {
				return d, true
			}
		}
		if !learned || v == "" {
			v = pageMonitorText(dateElement, false)
			if d, ok := listingDate(v, now, source); ok {
				return d, true
			}
		}
	}
	return time.Time{}, false
}
func pageMonitorText(s *goquery.Selection, separator bool) string {
	if s == nil || s.Length() == 0 {
		return ""
	}
	var parts []string
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, excluded bool) {
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style" || n.Data == "template") {
			excluded = true
		}
		if n.Type == html.TextNode && !excluded {
			v := strings.TrimSpace(n.Data)
			if v != "" {
				parts = append(parts, v)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, excluded)
		}
	}
	for _, node := range s.Nodes {
		walk(node, false)
	}
	join := ""
	if separator {
		join = " "
		return strings.Join(strings.Fields(strings.Join(parts, join)), " ")
	}
	return strings.Join(parts, join)
}
func pageMonitorMD5(s string) string { h := md5.Sum([]byte(s)); return hex.EncodeToString(h[:]) }

var pmRelativeDate = regexp.MustCompile(`(?i)(\d+)\s+(second|minute|hour|day|week|month|year)s?\s+ago`)
var pmEmbeddedDatePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(\d{4})-(\d{2})-(\d{2})\b`),
	regexp.MustCompile(`(?i)\b(\w+)\s+(\d{1,2}),?\s+(\d{4})\b`),
	regexp.MustCompile(`(?i)\b(\d{1,2})\s+(\w+)\s+(\d{4})\b`),
	regexp.MustCompile(`(?i)(January|February|March|April|May|June|July|August|September|October|November|December)\s+(\d{1,2}),?\s+(\d{4})`),
	regexp.MustCompile(`(?i)(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\s+(\d{1,2}),?\s+(\d{4})`),
	regexp.MustCompile(`(?i)(\d{1,2})\s+(January|February|March|April|May|June|July|August|September|October|November|December)\s+(\d{4})`),
	regexp.MustCompile(`(?i)(\d{1,2})\s+(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\s+(\d{4})`),
	regexp.MustCompile(`(\d{1,2})/(\d{1,2})/(\d{4})`),
	regexp.MustCompile(`(\d{1,2})-(\d{1,2})-(\d{4})`),
	regexp.MustCompile(`(\d{4})/(\d{1,2})/(\d{1,2})`),
}

func pageMonitorDate(s string, now time.Time) (time.Time, bool) {
	return listingDate(s, now, "")
}
func listingDate(s string, now time.Time, source string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if len(s) > 10 && s[10] == 'T' {
		if d, ok := publicationTime(s, source); ok && !d.After(now.Add(24*time.Hour)) && !d.Before(now.AddDate(0, 0, -730)) {
			return d, true
		}
		return time.Time{}, false
	}
	formats := []string{"2006-01-02", "2006-01-02 15:04:05", "2006/01/02", "2006/01/02 15:04:05", "January 2, 2006", "Jan 2, 2006", "1/2/2006", "1-2-2006", "2 January 2006", "2 Jan 2006", "2/1/2006", "2.1.2006", "2-1-2006", "2006-01-02 15:04", "2.1.2006 15:04", "January 2006", "2006-01"}
	for _, f := range formats {
		var d time.Time
		var e error
		d, e = time.ParseInLocation(f, s, time.UTC)
		if e == nil {
			if d.Year() < 1990 || d.After(now.Add(24*time.Hour)) || d.Before(now.AddDate(0, 0, -730)) {
				continue
			}
			return d.UTC(), true
		}
	}
	lower := strings.ToLower(s)
	if m := pmRelativeDate.FindStringSubmatch(lower); len(m) == 3 {
		count := 0
		fmt.Sscanf(m[1], "%d", &count)
		switch m[2] {
		case "second":
			return now.Add(-time.Duration(count) * time.Second), true
		case "minute":
			return now.Add(-time.Duration(count) * time.Minute), true
		case "hour":
			return now.Add(-time.Duration(count) * time.Hour), true
		case "day":
			return now.AddDate(0, 0, -count), true
		case "week":
			return now.AddDate(0, 0, -7*count), true
		case "month":
			return now.AddDate(0, 0, -30*count), true
		case "year":
			return now.AddDate(0, 0, -365*count), true
		}
	}
	for _, x := range []struct {
		needle string
		days   int
	}{{"yesterday", 1}, {"last week", 7}, {"last month", 30}} {
		if strings.Contains(lower, x.needle) {
			return now.AddDate(0, 0, -x.days), true
		}
	}
	if strings.Contains(lower, "today") && !strings.Contains(lower, "just now") {
		return now.UTC().Truncate(24 * time.Hour), true
	}
	return time.Time{}, false
}

func pageMonitorDateFromText(text string, now time.Time) (time.Time, bool) {
	for i, pattern := range pmEmbeddedDatePatterns {
		candidate := pattern.FindString(text)
		if candidate == "" {
			continue
		}
		parts := pattern.FindStringSubmatch(text)
		if len(parts) == 4 {
			switch i {
			case 1, 3, 4:
				candidate = parts[1] + " " + parts[2] + ", " + parts[3]
			case 2, 5, 6:
				candidate = parts[1] + " " + parts[2] + " " + parts[3]
			}
		}
		if date, ok := pageMonitorDate(candidate, now); ok {
			return date, true
		}
	}
	return time.Time{}, false
}
func pageMonitorContentType(text string) string {
	t := strings.ToLower(text)
	for i, g := range pmContentPatterns {
		n := 0
		for _, p := range g {
			if p.MatchString(t) {
				n++
			}
		}
		if n >= 2 {
			return pmContentTypes[i]
		}
	}
	return "general"
}

var pmContentPatterns = [][]*regexp.Regexp{
	{regexp.MustCompile(`\b(version|v\d+|\d+\.\d+)`), regexp.MustCompile(`\b(released?|updated?|fixed?|added?|improved?)`), regexp.MustCompile(`\b(feature|bug|improvement|enhancement)`)},
	{regexp.MustCompile(`\b(breaking|urgent|announced?|launched?)`), regexp.MustCompile(`\b(today|yesterday|this week|latest)`), regexp.MustCompile(`\b(update|news|press|release)`)},
	{regexp.MustCompile(`\b(posted|published|written|authored)`), regexp.MustCompile(`\b(tutorial|guide|how.?to|tips)`), regexp.MustCompile(`\b(learn|understand|master)`)},
}

var pmContentTypes = []string{"changelog", "news", "blog"}
