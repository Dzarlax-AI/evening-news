package repositories

import (
	"net/url"
	"strings"
)

// projectArticleMedia returns a new view; stored media is never modified. RSS
// provenance remains mandatory even for old records without extra metadata.
func projectArticleMedia(raw []any, sourceType string) ([]any, *string) {
	out := make([]any, 0, len(raw))
	seen := make(map[string]bool)
	for _, entry := range raw {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if sourceType == "rss" && m["source"] != "rss_feed" {
			continue
		}
		data, _ := m["data"].(map[string]any)
		if sourceType != "rss" && data["article_body_scope"] == "outside" {
			continue
		}
		if data["html_wrapper"] == true {
			continue
		}
		typ, _ := m["type"].(string)
		u, _ := m["url"].(string)
		if typ != "image" {
			out = append(out, entry)
			continue
		}
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			continue
		}
		if data["decorative"] == true || (smallDimension(data["width"]) && smallDimension(data["height"])) || siteChromeImage(parsed) {
			continue
		}
		key := u
		// Explicit canonical metadata can group unsigned variants. Keep all query
		// parameters on either URL intact: they may select content or sign access.
		if canonical, ok := data["canonical_url"].(string); ok && parsed.RawQuery == "" {
			if c, err := url.Parse(canonical); err == nil && (c.Scheme == "http" || c.Scheme == "https") && c.Host != "" && c.RawQuery == "" {
				key = canonical
			}
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, entry)
	}
	var primary *string
	for _, entry := range out {
		if m, ok := entry.(map[string]any); ok && m["type"] == "image" {
			if value, ok := m["url"].(string); ok {
				primary = &value
				break
			}
		}
	}
	return out, primary
}

func smallDimension(value any) bool {
	switch n := value.(type) {
	case float64:
		return n > 0 && n <= 64
	case int:
		return n > 0 && n <= 64
	}
	return false
}

// siteChromeImage recognizes site logos, favicons and UI icons that page
// extraction can pick up from headers (e.g. /files/img/header-logo.png). They are
// never article media, so they are dropped from galleries and never become the
// cover. Matching uses whole path segments or file-name words, not substrings of
// unrelated words.
func siteChromeImage(u *url.URL) bool {
	path := strings.ToLower(u.EscapedPath())
	segments := strings.Split(strings.Trim(path, "/"), "/")
	for i, segment := range segments {
		if i < len(segments)-1 {
			switch segment {
			case "icons", "icon", "logo", "logos", "favicon", "favicons", "sprites", "emoji":
				return true
			}
			continue
		}
		name := segment
		if dot := strings.LastIndex(name, "."); dot > 0 {
			name = name[:dot]
		}
		for _, word := range strings.FieldsFunc(name, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
			switch word {
			// Only unambiguous words: "pixel", "blank" or "sprite" also name
			// real photos (e.g. google-pixel-review.jpg), so they need a
			// directory signal such as /sprites/ instead.
			case "logo", "favicon", "placeholder", "spacer":
				return true
			}
		}
	}
	return false
}

// coverWithoutSiteChrome keeps the unfiltered cover unless it is a site logo or
// icon; then the first other image in stored media replaces it, or nothing.
func coverWithoutSiteChrome(cover *string, media []any) *string {
	if cover == nil || !siteChromeURL(*cover) {
		return cover
	}
	for _, entry := range media {
		m, ok := entry.(map[string]any)
		if !ok || m["type"] != "image" {
			continue
		}
		if value, ok := m["url"].(string); ok && value != "" && !siteChromeURL(value) {
			return &value
		}
	}
	return nil
}

func siteChromeURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && siteChromeImage(u)
}
