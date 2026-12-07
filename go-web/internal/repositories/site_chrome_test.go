package repositories

import "testing"

func TestSiteChromeImagesNeverBecomeCover(t *testing.T) {
	raw := []any{
		map[string]any{"type": "image", "url": "https://www.tanjug.rs/files/img/header-logo.png"},
		map[string]any{"type": "image", "url": "https://www.tanjug.rs/files/img/icons/zoom.png"},
		map[string]any{"type": "image", "url": "https://www.tanjug.rs/data/images/2026-11-13/441566_screenshot_f.png"},
	}
	got, primary := projectArticleMedia(raw, "telegram")
	if len(got) != 1 || primary == nil || *primary != "https://www.tanjug.rs/data/images/2026-11-13/441566_screenshot_f.png" {
		t.Fatalf("projection=%v primary=%v", got, primary)
	}
	logo := "https://www.tanjug.rs/files/img/header-logo.png"
	if cover := coverWithoutSiteChrome(&logo, raw); cover == nil || *cover != *primary {
		t.Fatalf("unfiltered cover = %v", cover)
	}
	if cover := coverWithoutSiteChrome(&logo, raw[:2]); cover != nil {
		t.Fatalf("logo-only media kept cover %v", *cover)
	}
	story := "https://example.test/news/logistics-ecology-catalog.jpg"
	if cover := coverWithoutSiteChrome(&story, nil); cover == nil || *cover != story {
		t.Fatal("ordinary words containing chrome substrings were rejected")
	}
	for raw, want := range map[string]bool{
		"https://example.test/static/favicon.ico":       true,
		"https://example.test/logos/brand.svg":          true,
		"https://example.test/img/site_logo-2x.png":     true,
		"https://example.test/img/placeholder.jpg":      true,
		"https://example.test/2026/12/photo.jpg":        false,
		"https://example.test/2026/12/logotype-war.jpg": false,
		"https://example.test/media/" + "abc.jpg":       false,
	} {
		if got := siteChromeURL(raw); got != want {
			t.Errorf("%s = %v", raw, got)
		}
	}
}
