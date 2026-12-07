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

func TestAmbiguousFilenameWordsStayArticlePhotos(t *testing.T) {
	for _, raw := range []string{
		"https://example.test/2026/12/google-pixel-review.jpg",
		"https://example.test/2026/12/blank-verse-reading.jpg",
		"https://example.test/2026/12/sprite-soda-launch.jpg",
	} {
		if siteChromeURL(raw) {
			t.Errorf("%s classified as site chrome", raw)
		}
	}
	if !siteChromeURL("https://example.test/assets/sprites/ui.png") {
		t.Error("sprite directory no longer recognized")
	}
}

func TestEditorialCoverRejectsSiteChrome(t *testing.T) {
	raw := []any{map[string]any{"type": "image", "url": "https://fixture.test/photo.jpg", "data": map[string]any{"editorial_order": float64(1)}}}
	evidence := []byte(`{"version":1,"article_scope":"verified","article_url":"https://example.test/story","editorial_cover":{"source":"og_image","article_url":"https://example.test/story","url":"https://fixture.test/img/site-logo.png"}}`)
	_, cover := projectArticleMediaWithCover(raw, "custom", "https://example.test/story", evidence)
	if cover == nil || *cover != "https://fixture.test/photo.jpg" {
		t.Fatalf("cover = %v", cover)
	}
}

func TestSearchFallbackSkipsSiteChrome(t *testing.T) {
	item := map[string]any{"title": "Fixture", "media_files": []any{
		map[string]any{"type": "image", "url": "https://fixture.test/logo.png"},
		map[string]any{"type": "image", "url": "https://fixture.test/photo.jpg"},
	}}
	if got := searchArticle(item, "fixture", true)["primary_image"]; got != "https://fixture.test/photo.jpg" {
		t.Fatalf("primary = %v", got)
	}
	item["media_files"] = []any{map[string]any{"type": "image", "url": "https://fixture.test/logo.png"}}
	if got := searchArticle(item, "fixture", true)["primary_image"]; got != nil {
		t.Fatalf("chrome-only fallback = %v", got)
	}
}
