package extractor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParsePageMonitorSharedPythonOracle(t *testing.T) {
	type oracleCase struct {
		Name             string           `json:"name"`
		URL              string           `json:"url"`
		SourceName       string           `json:"source_name"`
		Now              string           `json:"now"`
		HTML             string           `json:"html"`
		Limit            int              `json:"limit"`
		MinTitleLength   int              `json:"min_title_length"`
		Article          []string         `json:"article_selectors"`
		Title            []string         `json:"title_selectors"`
		Date             []string         `json:"date_selectors"`
		Link             []string         `json:"link_selectors"`
		LearnedContainer []string         `json:"learned_container_selectors"`
		LearnedTitle     []string         `json:"learned_title_selectors"`
		LearnedLink      []string         `json:"learned_link_selectors"`
		LearnedDate      []string         `json:"learned_date_selectors"`
		General          [][]any          `json:"learned_general_selectors"`
		Expected         []map[string]any `json:"expected"`
	}
	var corpus struct {
		Cases []oracleCase `json:"cases"`
	}
	path := filepath.Join("..", "..", "tests", "fixtures", "page-monitor", "list-parity.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &corpus); err != nil {
		t.Fatal(err)
	}
	for _, tc := range corpus.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			now, err := time.Parse("2006-01-02T15:04:05", tc.Now)
			if err != nil {
				t.Fatal(err)
			}
			general := make([]PageMonitorGeneralSelector, 0, len(tc.General))
			for _, pair := range tc.General {
				general = append(general, PageMonitorGeneralSelector{Selector: pair[0].(string), Confidence: pair[1].(float64)})
			}
			got, _, err := ParsePageMonitorList(PageMonitorOptions{
				URL: tc.URL, SourceName: tc.SourceName, HTML: tc.HTML, Now: now.UTC(), Limit: tc.Limit, MinTitleLength: tc.MinTitleLength,
				Selectors:                 PageMonitorSelectors{Article: tc.Article, Title: tc.Title, Date: tc.Date, Link: tc.Link},
				LearnedContainerSelectors: tc.LearnedContainer, LearnedTitleSelectors: tc.LearnedTitle,
				LearnedLinkSelectors: tc.LearnedLink, LearnedDateSelectors: tc.LearnedDate, LearnedGeneral: general,
			})
			if err != nil {
				t.Fatal(err)
			}
			actual := make([]map[string]any, 0, len(got))
			for _, item := range got {
				var published any
				if item.Published != nil {
					published = item.Published.UTC().Format("2006-01-02T15:04:05.999999999")
				}
				actual = append(actual, map[string]any{
					"title": item.Title, "link": item.Link, "description": item.Description,
					"published":    published,
					"content_type": item.ContentType, "id": item.ID, "source": item.Source, "source_url": item.SourceURL,
				})
			}
			if !reflect.DeepEqual(actual, tc.Expected) {
				gotJSON, _ := json.MarshalIndent(actual, "", "  ")
				wantJSON, _ := json.MarshalIndent(tc.Expected, "", "  ")
				t.Fatalf("Go parser differs from Python oracle\n got: %s\nwant: %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestParsePageMonitorListPriorityDedupeLinksAndDates(t *testing.T) {
	now := time.Date(2026, 10, 22, 8, 30, 0, 0, time.UTC)
	html := `<main><article class="configured"><h2>Release 2.0</h2><a href="/release/2">Release</a><time datetime="2026-10-20">Oct 20</time><p>Added feature and improved performance.</p></article><article class="learned"><h2>News: Launch today</h2><time>2 days ago</time><p>We launched an important update today.</p></article><a class="outer" href="/nested"><article class="nested"><h2>Nested article title</h2><p>Published yesterday</p></article></a></main>`
	got, used, err := ParsePageMonitorList(PageMonitorOptions{
		URL: "https://example.com/updates", HTML: html, Now: now, Limit: 20, MinTitleLength: 10,
		Selectors:                 PageMonitorSelectors{Article: []string{".configured", ".learned"}, Title: []string{"h2"}, Date: []string{"time"}},
		LearnedContainerSelectors: []string{".learned"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("items=%d: %#v", len(got), got)
	}
	if got[0].Title != "News: Launch today" || got[0].Link != "https://example.com/updates" {
		t.Fatalf("first item=%#v", got[0])
	}
	if !got[0].Published.Equal(now.Add(-48*time.Hour)) || got[0].ContentType != "news" {
		t.Fatalf("date/type=%#v", got[0])
	}
	if len(used) == 0 || used[0] != ".learned" {
		t.Fatalf("selectors used=%v", used)
	}
}

func TestParsePageMonitorConfiguredArticlesAndAncestorLink(t *testing.T) {
	got, _, err := ParsePageMonitorList(PageMonitorOptions{URL: "https://example.com/original", HTML: `<a href="/nested"><article><h2>Nested article title</h2><p>Published yesterday</p></article></a>`, Now: time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC), Selectors: PageMonitorSelectors{Article: []string{"article"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Link != "https://example.com/nested" {
		t.Fatalf("items=%#v", got)
	}
}

func TestParsePageMonitorOffsetUsesUniqueFirstWindowAndKeepsRawSelectorStop(t *testing.T) {
	now := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	html := `<main>
<article class="learned"><h2>First unique title</h2></article>
<article class="learned"><h2>FIRST UNIQUE TITLE</h2></article>
<article class="learned"><h2>Second unique title</h2></article>
<article class="learned"><h2>Third unique title</h2></article>
<article class="configured-one"><h2>Configured first unique title</h2></article>
<article class="configured-one"><h2>CONFIGURED FIRST UNIQUE TITLE</h2></article>
<article class="configured-one"><h2>Configured second unique title</h2></article>
<article class="configured-two"><h2>Must stop before this title</h2></article>
</main>`
	learned, _, err := ParsePageMonitorList(PageMonitorOptions{
		URL: "https://example.org/", HTML: html, Now: now, Limit: 3, Offset: 1,
		Selectors:                 PageMonitorSelectors{Article: []string{".configured-one", ".configured-two"}, Title: []string{"h2"}},
		LearnedContainerSelectors: []string{".learned"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(learned) != 2 || learned[0].Title != "Second unique title" || learned[1].Title != "Third unique title" {
		t.Fatalf("learned offset page=%#v", learned)
	}
	configured, _, err := ParsePageMonitorList(PageMonitorOptions{
		URL: "https://example.org/", HTML: html, Now: now, Limit: 3, Offset: 1,
		Selectors: PageMonitorSelectors{Article: []string{".configured-one", ".configured-two"}, Title: []string{"h2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(configured) != 1 || configured[0].Title != "Configured second unique title" {
		t.Fatalf("configured raw-limit offset page=%#v", configured)
	}
}

func TestParsePageMonitorKeepsEqualHeadlinesForDistinctLinks(t *testing.T) {
	got, _, err := ParsePageMonitorList(PageMonitorOptions{
		URL: "https://example.test/updates",
		HTML: `<main>
			<article><a href="/alert-a"><h2>The city has issued an alert</h2></a></article>
			<article><a href="/alert-b"><h2>The city has issued an alert</h2></a></article>
			<article><a href="/alert-a"><h2>Updated headline for the first link</h2></a></article>
		</main>`,
		Selectors: PageMonitorSelectors{Article: []string{"article"}, Title: []string{"h2"}},
	})
	if err != nil || len(got) != 2 || got[0].Link != "https://example.test/alert-a" || got[1].Link != "https://example.test/alert-b" {
		t.Fatalf("expected one item per distinct article link: count=%d err=%v", len(got), err)
	}
}

func TestParsePageMonitorOffsetRejectsOutsideWindow(t *testing.T) {
	_, _, err := ParsePageMonitorList(PageMonitorOptions{URL: "https://example.org/", HTML: "", Limit: 2, Offset: 2})
	if err == nil || err.Error() != "invalid_offset" {
		t.Fatalf("offset at window end: %v", err)
	}
}

func TestParsePageMonitorListUsesPythonIDAndOriginalURL(t *testing.T) {
	got, _, err := ParsePageMonitorList(PageMonitorOptions{URL: "https://example.com/original", HTML: `<article><a href="/post"><h2>A sufficiently long title</h2></a></article>`, SourceName: "Source", Now: time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC), Selectors: PageMonitorSelectors{Article: []string{"article"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Link != "https://example.com/post" || got[0].Source != "Source" || got[0].SourceURL != "https://example.com/original" {
		t.Fatalf("item=%#v", got[0])
	}
	if got[0].ID != pageMonitorMD5(got[0].Title+got[0].Link) {
		t.Fatalf("id=%q", got[0].ID)
	}
}

func TestParsePageMonitorNormalizesNonWebLinksToSourceURL(t *testing.T) {
	const sourceURL = "https://example.com/updates"
	html := `<main>
<article><h2>Valid relative article link</h2><a href="/story">read</a></article>
<article><h2>Mail address is not article URL</h2><a href="mailto:editor@example.com">email</a></article>
<article><h2>Telephone address is not article URL</h2><a href="tel:+381111111">call</a></article>
<article><h2>Script address is not article URL</h2><a href="javascript:void(0)">open</a></article>
<article><h2>Credentialed URL is not article URL</h2><a href="https://user:pass@example.net/story">read</a></article>

</main>`
	html = strings.Replace(html, "</main>", `<article><h2>Oversized article URL falls back</h2><a href="https://example.net/`+strings.Repeat("x", 8200)+`">read</a></article></main>`, 1)
	got, _, err := ParsePageMonitorList(PageMonitorOptions{
		URL: sourceURL, SourceName: "Example", HTML: html, Limit: 20,
		Selectors: PageMonitorSelectors{Article: []string{"article"}, Title: []string{"h2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantLinks := []string{
		"https://example.com/story", sourceURL, sourceURL, sourceURL, sourceURL, sourceURL,
	}
	if len(got) != len(wantLinks) {
		t.Fatalf("items=%d, want %d", len(got), len(wantLinks))
	}
	for i, item := range got {
		if item.Link != wantLinks[i] || item.ID != pageMonitorMD5(item.Title+wantLinks[i]) {
			t.Errorf("item %d link/id=%q/%q, want %q/%q", i, item.Link, item.ID, wantLinks[i], pageMonitorMD5(item.Title+wantLinks[i]))
		}
	}
}

func TestParsePageMonitorInvalidLearnedSelectorsDoNotPoisonSubsequentCalls(t *testing.T) {
	opts := PageMonitorOptions{
		URL: "https://example.com/updates", SourceName: "Example",
		HTML: `<article class="learned"><h2>Learned selector recovers on each parse</h2><a href="/story">read</a></article>`,
		Now:  time.Date(2026, 10, 22, 8, 30, 0, 0, time.UTC), Limit: 20, MinTitleLength: 10,
		Selectors:                 PageMonitorSelectors{Article: []string{"article"}, Title: []string{"h2"}},
		LearnedContainerSelectors: []string{"[", ".learned"},
		LearnedTitleSelectors:     []string{"[", ".missing", "h2"},
		LearnedLinkSelectors:      []string{"[", "a[href]"},
		LearnedDateSelectors:      []string{"[", "time"},
		LearnedGeneral:            []PageMonitorGeneralSelector{{Selector: "[", Confidence: 0.99}},
	}
	first, _, err := ParsePageMonitorList(opts)
	if err != nil {
		t.Fatalf("first learned parse: %v", err)
	}
	second, _, err := ParsePageMonitorList(opts)
	if err != nil {
		t.Fatalf("subsequent learned parse: %v", err)
	}
	if len(first) != 1 || !reflect.DeepEqual(first, second) || first[0].Link != "https://example.com/story" {
		t.Fatalf("learned parses differ or fell back incorrectly: first=%#v second=%#v", first, second)
	}
}

func TestParsePageMonitorListRejectsBadSelectorsAndBoundsDescription(t *testing.T) {
	_, _, err := ParsePageMonitorList(PageMonitorOptions{URL: "https://example.com", HTML: "<article/>", Selectors: PageMonitorSelectors{Article: []string{"article["}}})
	if !errors.Is(err, ErrPageMonitorSelector) {
		t.Fatalf("error=%v", err)
	}
	text := strings.Repeat("я", 510)
	got, _, err := ParsePageMonitorList(PageMonitorOptions{URL: "https://example.com", HTML: "<article><h2>Long enough title</h2><p>" + text + "</p></article>", Selectors: PageMonitorSelectors{Article: []string{"article"}}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(got[0].Description)); n != 503 {
		t.Fatalf("description runes=%d", n)
	}
}

func TestParsePageMonitorListBoundsRetainedOutputAndReturnsPrefix(t *testing.T) {
	var html strings.Builder
	for i := 0; i < 100; i++ {
		html.WriteString(`<article class="item"><div class="title">`)
		html.WriteString(strings.Repeat("x", i+1))
		html.WriteString(strings.Repeat("q", 1800))
	}
	for i := 0; i < 100; i++ {
		html.WriteString(`</div></article>`)
	}
	if html.Len() >= 5*1024*1024 {
		t.Fatalf("synthetic HTML unexpectedly large: %d bytes", html.Len())
	}

	items, _, err := ParsePageMonitorList(PageMonitorOptions{
		URL: "https://example.com/updates", HTML: html.String(), Limit: 100, MinTitleLength: 10,
		Selectors: PageMonitorSelectors{Article: []string{"article.item"}, Title: []string{"div.title"}},
	})
	if !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("expected retained-output limit, got %v", err)
	}
	if len(items) == 0 || len(items) >= 100 {
		t.Fatalf("expected a bounded successful prefix, got %d items", len(items))
	}
	retained := 0
	for _, item := range items {
		retained += pageMonitorRetainedItemBytes(item)
	}
	if retained > pageMonitorRetainedOutputLimit {
		t.Fatalf("retained prefix exceeds budget: %d bytes", retained)
	}
}

func TestPageMonitorDateFormatsWindowsAndRelative(t *testing.T) {
	now := time.Date(2026, 10, 22, 8, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Time
		ok   bool
	}{{"2026-10-20", time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC), true}, {"October 2026", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), true}, {"2 days ago", now.Add(-48 * time.Hour), true}, {"yesterday", now.Add(-24 * time.Hour), true}, {"2020-01-01", time.Time{}, false}, {"2027-10-22", time.Time{}, false}} {
		got, ok := pageMonitorDate(tc.in, now)
		if ok != tc.ok || ok && !got.Equal(tc.want) {
			t.Errorf("%q => %v,%v", tc.in, got, ok)
		}
	}
}

func BenchmarkParsePageMonitorList(b *testing.B) {
	type benchmarkCase struct {
		URL              string   `json:"url"`
		SourceName       string   `json:"source_name"`
		Now              string   `json:"now"`
		HTML             string   `json:"html"`
		Limit            int      `json:"limit"`
		MinTitleLength   int      `json:"min_title_length"`
		Article          []string `json:"article_selectors"`
		Title            []string `json:"title_selectors"`
		Date             []string `json:"date_selectors"`
		Link             []string `json:"link_selectors"`
		LearnedContainer []string `json:"learned_container_selectors"`
		LearnedTitle     []string `json:"learned_title_selectors"`
		LearnedLink      []string `json:"learned_link_selectors"`
		LearnedDate      []string `json:"learned_date_selectors"`
	}
	var corpus struct {
		Cases []benchmarkCase `json:"cases"`
	}
	bts, err := os.ReadFile(filepath.Join("..", "..", "tests", "fixtures", "page-monitor", "list-parity.json"))
	if err != nil {
		b.Fatal(err)
	}
	if err := json.Unmarshal(bts, &corpus); err != nil {
		b.Fatal(err)
	}
	tc := corpus.Cases[0]
	now, err := time.Parse("2006-01-02T15:04:05", tc.Now)
	if err != nil {
		b.Fatal(err)
	}
	in := PageMonitorOptions{
		URL: tc.URL, SourceName: tc.SourceName, HTML: tc.HTML, Now: now.UTC(), Limit: tc.Limit, MinTitleLength: tc.MinTitleLength,
		Selectors:                 PageMonitorSelectors{Article: tc.Article, Title: tc.Title, Date: tc.Date, Link: tc.Link},
		LearnedContainerSelectors: tc.LearnedContainer, LearnedTitleSelectors: tc.LearnedTitle,
		LearnedLinkSelectors: tc.LearnedLink, LearnedDateSelectors: tc.LearnedDate,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := ParsePageMonitorList(in); err != nil {
			b.Fatal(err)
		}
	}
}

func TestListingPublicationDates(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ raw, want string }{
		{"2026-12-19T17:39:33-05:00", "2026-12-19T22:39:33Z"},
		{"2026-12-19T17:39:33.12345678999-05:00", "2026-12-19T22:39:33.123456789Z"},
		{"today", "2026-12-20T00:00:00Z"}, {"just now", ""},
	} {
		d, ok := pageMonitorDate(tc.raw, now)
		if ok != (tc.want != "") || ok && d.Format(time.RFC3339Nano) != tc.want {
			t.Errorf("%s: %v", tc.raw, d)
		}
	}
	items, _, err := ParsePageMonitorList(PageMonitorOptions{URL: "https://studenti.org.rs/", Now: now, Selectors: PageMonitorSelectors{Article: []string{"a[href] h2, a[href] h3, a[href] h4", "h2, h3, h4"}, Date: []string{"time"}}, Limit: 3, HTML: `<h2>Listing section heading</h2><a href="/one" class="latest clear"><h2>Winter report</h2><time datetime="2026-12-20T17:12:00.000Z"></time></a><a href="/two"><h2>Undated report</h2></a><a href="/three"><h2>Summer report</h2><time datetime="2026-07-20T17:12:00Z"></time></a>`})
	if err != nil || len(items) != 3 || items[0].Published == nil || items[0].Published.Hour() != 16 || items[1].Published != nil || items[2].Published == nil || items[2].Published.Hour() != 15 {
		t.Fatalf("card dates: %v %v", items, err)
	}
	for _, clock := range []time.Time{now, now.Add(29 * time.Hour)} {
		rows, _, err := ParsePageMonitorList(PageMonitorOptions{URL: "https://replicate.com/", Now: clock, Selectors: PageMonitorSelectors{Article: []string{"li"}}, HTML: `<li><a href="/one">New model release</a> 120 stars</li>`})
		raw, _ := json.Marshal(rows)
		if err != nil || len(rows) != 1 || !strings.Contains(string(raw), `"published":null`) {
			t.Fatal("undated listing did not serialize null")
		}
	}
}

func TestListingExcerptAndImage(t *testing.T) {
	for _, class := range []string{"brief-summary", "excerpt", "summary"} {
		items, _, err := ParsePageMonitorList(PageMonitorOptions{URL: "https://fixture.invalid/news", Selectors: PageMonitorSelectors{Article: []string{"article"}, Title: []string{"h2"}}, HTML: `<article><h2><a href="/story">A headline for a story</a></h2><time>Dec 18</time><p class="` + class + `">Just the excerpt.</p><img src="data:x" data-src="/cover.jpg"></article>`})
		if err != nil || len(items) != 1 || items[0].Description != "Just the excerpt." || items[0].ImageURL != "https://fixture.invalid/cover.jpg" {
			t.Errorf("listing %s", class)
		}
	}
}
