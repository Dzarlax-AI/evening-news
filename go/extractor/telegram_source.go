package extractor

import (
	"errors"
	stdhtml "html"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Dzarlax-AI/evening-news/go/articlelink"
	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
)

var (
	ErrTelegramInvalidInput = errors.New("telegram_invalid_input")
	ErrTelegramMalformed    = errors.New("telegram_malformed_html")
	ErrTelegramByteLimit    = errors.New("telegram_byte_limit")
	ErrTelegramTextLimit    = errors.New("telegram_text_limit")
	ErrTelegramEmpty        = errors.New("telegram_empty_channel")
)

const telegramSourceMaxBytes = 5 * 1024 * 1024
const telegramSourceMaxChars = 100000

// TelegramArticle mirrors the Python Article shape for offline Telegram page parsing.
// ParseTelegramChannel performs no network or persistence operations.
type TelegramArticle struct {
	Title       string           `json:"title"`
	URL         string           `json:"url"`
	Content     string           `json:"content"`
	Summary     *string          `json:"summary"`
	PublishedAt *time.Time       `json:"published_at"`
	SourceType  string           `json:"source_type"`
	SourceName  string           `json:"source_name"`
	ImageURL    *string          `json:"image_url"`
	MediaFiles  []map[string]any `json:"media_files"`
	RawData     map[string]any   `json:"raw_data"`
}

// ParseTelegramPostMedia extracts media from the exact captured post without
// requiring article text or a publication date. A missing post is distinct from
// a present post with no media. Poll, location and contact pseudo-URLs use the
// existing stable Go identities; the old Python hashes varied across processes.
func ParseTelegramPostMedia(pageHTML, pageURL, postID string) ([]map[string]any, bool, error) {
	return ParseTelegramPostMediaBounded(pageHTML, pageURL, postID, telegramSourceMaxBytes)
}

// ParseTelegramPostMediaBounded uses the caller's configured page-byte limit.
func ParseTelegramPostMediaBounded(pageHTML, pageURL, postID string, maxBytes int) ([]map[string]any, bool, error) {
	if maxBytes < 1 || len(pageHTML) > maxBytes {
		return nil, false, ErrTelegramByteLimit
	}
	if strings.TrimSpace(pageHTML) == "" || strings.TrimSpace(postID) == "" {
		return nil, false, ErrTelegramInvalidInput
	}
	u, err := url.Parse(pageURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, false, ErrTelegramInvalidInput
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(pageHTML))
	if err != nil {
		return nil, false, ErrTelegramMalformed
	}
	var selected *goquery.Selection
	doc.Find("[data-post]").EachWithBreak(func(_ int, msg *goquery.Selection) bool {
		if msg.AttrOr("data-post", "") == postID {
			selected = msg
			return false
		}
		return true
	})
	if selected == nil {
		return nil, false, nil
	}
	media := telegramSourceMedia(selected, pageURL)
	// The historical Python refresh only accepts a sticker when the matched
	// wrapper contains an img; a bare matching img has no descendant img.
	// Keep the existing channel collector unchanged and adapt only this path.
	stickerURLs := map[string]bool{}
	for _, selector := range []string{".tgme_widget_message_sticker", ".sticker_wrap", ".animated_sticker", ".message_sticker"} {
		selected.Find(selector).Each(func(_ int, wrapper *goquery.Selection) {
			img := wrapper.Find("img").First()
			raw := img.AttrOr("src", img.AttrOr("data-src", ""))
			if value := telegramNormalizeURL(raw, pageURL); value != "" {
				stickerURLs[value] = true
			}
		})
	}
	filtered := make([]map[string]any, 0, len(media))
	for _, item := range media {
		kind, _ := item["type"].(string)
		if kind == "audio" {
			value, _ := item["url"].(string)
			selected.Find("audio[src]").EachWithBreak(func(_ int, element *goquery.Selection) bool {
				if telegramNormalizeURL(element.AttrOr("src", ""), pageURL) == value {
					item["source"] = "direct_audio"
					return false
				}
				return true
			})
		}
		if kind == "sticker" || kind == "animated_sticker" {
			value, _ := item["url"].(string)
			if !stickerURLs[value] {
				continue
			}
			item["thumbnail"] = value
		}
		filtered = append(filtered, item)
	}
	return filtered, true, nil
}

// ParseTelegramChannel extracts ordered posts from captured Telegram channel HTML.
// The snapshot clock is never a publication timestamp.
func ParseTelegramChannel(pageHTML, pageURL, sourceName string, limit int, fallbackTime time.Time) ([]TelegramArticle, error) {
	if limit <= 0 || fallbackTime.IsZero() || strings.TrimSpace(pageURL) == "" || strings.TrimSpace(sourceName) == "" {
		return nil, ErrTelegramInvalidInput
	}
	if len(pageHTML) > telegramSourceMaxBytes {
		return nil, ErrTelegramByteLimit
	}
	if strings.TrimSpace(pageHTML) == "" {
		return nil, ErrTelegramMalformed
	}
	u, err := url.Parse(pageURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, ErrTelegramInvalidInput
	}
	doc, parseErr := goquery.NewDocumentFromReader(strings.NewReader(pageHTML))
	if parseErr != nil {
		return nil, ErrTelegramMalformed
	}
	var messages *goquery.Selection
	for _, selector := range []string{".tgme_widget_message", ".message", "[data-post]"} {
		messages = doc.Find(selector)
		if messages.Length() > 0 {
			break
		}
	}
	if messages == nil || messages.Length() == 0 {
		return []TelegramArticle{}, ErrTelegramEmpty
	}
	channel := telegramChannelName(u)
	articles := make([]TelegramArticle, 0, min(limit, messages.Length()))
	var postErr error
	messages.EachWithBreak(func(_ int, msg *goquery.Selection) bool {
		if len(articles) >= limit {
			return false
		}
		article, ok, err := parseTelegramPost(msg, pageURL, channel, sourceName)
		if err != nil {
			postErr = err
			return false
		}
		if ok {
			articles = append(articles, article)
		}
		return len(articles) < limit
	})
	if postErr != nil {
		return articles, postErr
	}
	if len(articles) == 0 {
		return articles, ErrTelegramEmpty
	}
	return articles, nil
}

func telegramChannelName(page *url.URL) string {
	parts := strings.Split(strings.Trim(page.Path, "/"), "/")
	for i, part := range parts {
		if part == "s" && i+1 < len(parts) {
			return strings.ToLower(parts[i+1])
		}
	}
	if len(parts) > 0 && parts[0] != "" {
		return strings.ToLower(parts[0])
	}
	return ""
}

func parseTelegramPost(original *goquery.Selection, pageURL, channel, sourceName string) (TelegramArticle, bool, error) {
	msg := original.Clone()
	forwarded := optionalTelegramText(original.Find(".tgme_widget_message_forwarded_from").First())
	messageURL := telegramPostURL(original, channel)
	messageID := telegramPostID(original, messageURL)
	published := telegramPostDate(original)
	var postedAt any
	if published != nil {
		postedAt = published.Format(time.RFC3339Nano)
	}
	externalLinks, originalLink, reason := telegramLinks(original, pageURL)
	media := telegramSourceMedia(original, pageURL)
	imageURL := ""
	for _, item := range media {
		if item["type"] == "image" {
			imageURL, _ = item["url"].(string)
			break
		}
	}
	if imageURL == "" {
		imageURL = telegramVideoCover(original)
	}
	mediaInfo := telegramMediaInfo(original, pageURL)
	hasMedia := imageURL != "" || mediaInfo["video_url"] != nil || mediaInfo["document_url"] != nil || len(media) > 0
	admissionUncertain := telegramAdmissionUncertain(original, messageURL)
	for _, selector := range []string{
		".tgme_widget_message_forwarded_from", ".tgme_widget_message_reply", ".tgme_widget_message_footer",
		".tgme_widget_message_info", ".tgme_widget_message_date", ".tgme_widget_message_views",
		".tgme_widget_message_service", ".tgme_widget_message_keyboard", telegramNonBody,
	} {
		msg.Find(selector).Remove()
	}
	content := ""
	for _, selector := range []string{
		".tgme_widget_message_text", ".message-text", ".text", `div[dir="ltr"]`,
		".tgme_widget_message_text_wrapper", ".message_text", ".post-content",
	} {
		if sel := msg.Find(selector).First(); sel.Length() > 0 {
			content = telegramText(sel)
			if content != "" {
				break
			}
		}
	}
	if content == "" {
		content = telegramText(msg)
	}
	if runeLen(content) < 20 {
		for _, selector := range []string{`meta[property="og:description"]`, `meta[name="description"]`, `meta[name="twitter:description"]`} {
			if meta := msg.Find(selector).First().AttrOr("content", ""); runeLen(strings.TrimSpace(meta)) > runeLen(content) {
				content = strings.TrimSpace(meta)
				break
			}
		}
	}
	content = cleanTelegramContent(content)
	if runeLen(content) < 10 && !hasMedia && originalLink == nil {
		return TelegramArticle{}, false, nil
	}
	if runeLen(content) > telegramSourceMaxChars {
		return TelegramArticle{}, false, ErrTelegramTextLimit
	}
	finalURL := messageURL
	if originalLink != nil {
		finalURL = *originalLink
		published = nil
	}
	var imagePtr *string
	if imageURL != "" {
		imagePtr = &imageURL
	}
	return TelegramArticle{
		Title:       telegramPythonTitle(content),
		URL:         finalURL,
		Content:     content,
		Summary:     nil,
		PublishedAt: published,
		SourceType:  "telegram",
		SourceName:  sourceName,
		ImageURL:    imagePtr,
		MediaFiles:  media,
		RawData: map[string]any{
			"posted_at": postedAt, "channel": channel, "access_method": pageURL, "content_length": runeLen(content),
			"media_info": mediaInfo, "has_media": hasMedia,
			"media_count": len(media), "external_links": externalLinks, "hashtags": telegramHashtags(content),
			"admission_uncertain": admissionUncertain,
			"choice_reason":       reason, "original_link": originalLink, "forwarded_from": forwarded, "message_id": messageID, "telegram_url": messageURL,
		},
	}, true, nil
}

// telegramAdmissionUncertain is deliberately separate from link enrichment:
// admission must fail open when a meaningful href or attachment wrapper was
// omitted by the narrower historical metadata extraction.
func telegramAdmissionUncertain(msg *goquery.Selection, messageURL string) bool {
	const channelChrome = ".tgme_widget_message_user,.tgme_widget_message_user_photo,.tgme_widget_message_owner_photo,.tgme_widget_message_owner_name,.tgme_widget_message_author,.message_author_photo"
	const editorial = ".tgme_widget_message_text,.message-text,.tgme_widget_message_text_wrapper,.tgme_widget_message_link_preview,.link_preview,.tgme_widget_message_document,.tgme_widget_message_photo,.tgme_widget_message_video,.tgme_widget_message_forwarded_from"
	if msg.Find("a[href]").FilterFunction(func(_ int, anchor *goquery.Selection) bool {
		if anchor.Closest(channelChrome).Length() > 0 && anchor.Closest(editorial).Length() == 0 {
			return false
		}
		href := strings.TrimSpace(anchor.AttrOr("href", ""))
		if href == "" {
			return false
		}
		parsed, err := url.Parse(href)
		if err != nil {
			return true
		}
		if !parsed.IsAbs() {
			base, baseErr := url.Parse(messageURL)
			if baseErr != nil {
				return true
			}
			parsed = base.ResolveReference(parsed)
		}
		parsed.Fragment = ""
		current, currentErr := url.Parse(messageURL)
		if currentErr == nil {
			current.Fragment = ""
			if parsed.String() == current.String() {
				return false
			}
		}
		return true
	}).Length() > 0 {
		return true
	}
	for _, selector := range []string{
		".tgme_widget_message_video", ".tgme_widget_message_document", ".tgme_widget_message_photo",
		".message_media_video", ".message_media_document", ".document_wrap", ".video_note", ".round_video",
	} {
		found := false
		msg.Find(selector).EachWithBreak(func(_ int, wrapper *goquery.Selection) bool {
			found = wrapper.Find("video[src],source[src],audio[src],a[href],img[src],[data-src],[data-video],[data-url]").Length() == 0
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

func optionalTelegramText(s *goquery.Selection) any {
	if s == nil || s.Length() == 0 {
		return nil
	}
	var value strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			value.WriteString(strings.TrimSpace(node.Data))
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	for _, node := range s.Nodes {
		walk(node)
	}
	return strings.TrimSpace(value.String())
}

func telegramPostURL(msg *goquery.Selection, channel string) string {
	if href := msg.Find("a.tgme_widget_message_date").First().AttrOr("href", ""); href != "" {
		if strings.HasPrefix(href, "http") {
			return href
		}
		if strings.HasPrefix(href, "/") {
			return resolve("https://t.me", href)
		}
	}
	if post := msg.AttrOr("data-post", ""); post != "" {
		return "https://t.me/" + post
	}
	var result string
	msg.Find("a[href]").EachWithBreak(func(_ int, a *goquery.Selection) bool {
		href := a.AttrOr("href", "")
		if u, err := url.Parse(href); err == nil && articlelink.Telegram(u.Hostname()) {
			if strings.HasPrefix(href, "http") {
				result = href
			} else if strings.HasPrefix(href, "/") {
				result = "https://t.me" + href
			}
			return result == ""
		}
		return true
	})
	if result != "" {
		return result
	}
	return "https://t.me/s/" + channel
}

func telegramPostID(msg *goquery.Selection, permalink string) any {
	if post := msg.AttrOr("data-post", ""); strings.Contains(post, "/") {
		parts := strings.Split(post, "/")
		return parts[len(parts)-1]
	}
	parts := strings.Split(strings.TrimRight(permalink, "/"), "/")
	if len(parts) > 0 {
		last := parts[len(parts)-1]
		if last != "" && strings.IndexFunc(last, func(r rune) bool { return !unicode.IsDigit(r) }) == -1 {
			return last
		}
	}
	return nil
}

func telegramPostDate(msg *goquery.Selection) *time.Time {
	for _, selector := range []string{"a.tgme_widget_message_date time[datetime]", "time[datetime]", ".datetime", ".date", "[data-time]"} {
		el := msg.Find(selector).First()
		if el.Length() == 0 {
			continue
		}
		if raw := el.AttrOr("datetime", ""); raw != "" {
			if t, ok := publicationTime(raw, ""); ok {
				return &t
			}
		}
		if raw := el.AttrOr("data-time", ""); raw != "" {
			if seconds, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) {
				if seconds >= 631152000 && seconds < 253402300800 {
					t := time.Unix(int64(seconds), int64((seconds-math.Trunc(seconds))*1e9)).UTC().Round(time.Microsecond)
					return &t
				}
			}
		}
	}
	return nil
}

const telegramNonBody = ".tgme_widget_message_grouped_wrap,.tgme_widget_message_grouped,.tgme_widget_message_grouped_layer,.tgme_widget_message_link_preview,.link_preview,.tgme_widget_message_video_wrap,.tgme_widget_message_inline_keyboard,.tgme_widget_message_inline_button,.url_button,.message_media_not_supported,.message_media_not_supported_label,.media_not_supported_cont,.tgme_widget_message_error,.tgme_widget_message_unavailable,.tgme_widget_message_author,.tgme_widget_message_owner_name,.tgme_widget_message_reactions,.tgme_widget_message_user,.tgme_widget_message_video_player"

var telegramHrefEntity = regexp.MustCompile(`&(?:amp|lt|gt|quot|#[0-9]+|#[xX][0-9a-fA-F]+);`)

func telegramLinks(msg *goquery.Selection, base string) ([]string, *string, string) {
	const (
		body    = 1
		preview = 2
		button  = 4
	)
	places := map[string]int{}
	links := []string{}
	msg.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		if a.Closest(".tgme_widget_message_forwarded_from,.tgme_widget_message_reply,.tgme_widget_message_reply_text,.js-message_reply_text,.tgme_widget_message_author,.tgme_widget_message_user,.tgme_widget_message_date").Length() > 0 {
			return
		}
		var place int
		switch {
		case a.Closest(".tgme_widget_message_link_preview,.link_preview").Length() > 0:
			place = preview
		case a.Closest(".tgme_widget_message_inline_button,.url_button,.tgme_widget_message_inline_keyboard,.tgme_widget_message_keyboard").Length() > 0:
			place = button
		case a.Closest(".tgme_widget_message_text,.js-message_text,.message-text,.text,.tgme_widget_message_text_wrapper,.message_text,.post-content,.tgme_widget_message_poll_question,.poll_question,div[dir=ltr]").Length() > 0:
			place = body
		default:
			return
		}
		href := telegramHrefEntity.ReplaceAllStringFunc(strings.TrimSpace(a.AttrOr("href", "")), stdhtml.UnescapeString)
		raw := safeRSSHTTPURL(href, base)
		u, err := url.Parse(raw)
		if raw == "" || err != nil || articlelink.Telegram(u.Hostname()) {
			return
		}
		u.RawQuery = telegramCleanQuery(u.RawQuery)
		u.Fragment = ""
		cleaned := u.String()
		if places[cleaned] == 0 {
			links = append(links, cleaned)
		}
		places[cleaned] |= place
	})
	best, reason := 0, ""
	var selected *string
	for _, link := range links {
		if !articlelink.Eligible(link) {
			continue
		}
		u, _ := url.Parse(link)
		rank, why := 1, "button"
		switch flags := places[link]; {
		case flags&(body|preview) == body|preview:
			rank, why = 5, "text_and_preview"
		case flags&preview != 0:
			rank, why = 4, "preview"
		case flags&body != 0:
			rank, why = 2, "text"
			host := strings.ToLower(u.Hostname())
			for _, hint := range []string{"news", "press", "journal", "times", "daily", "media", "gazeta", "report", "blog", "novosti", "reuters", "ovdix", "theinformation"} {
				if strings.Contains(host, hint) {
					rank, why = 3, "editorial_text"
					break
				}
			}
		}
		if rank > best {
			best, reason, selected = rank, why, &link
		}
	}
	return links, selected, reason
}

func telegramCleanQuery(raw string) string {
	tracking := map[string]bool{"utm_source": true, "utm_medium": true, "utm_campaign": true, "utm_content": true, "utm_term": true, "fbclid": true, "gclid": true, "_ga": true, "mc_cid": true, "mc_eid": true}
	values, err := url.ParseQuery(strings.ReplaceAll(raw, ";", "%3B"))
	if err != nil {
		return ""
	}
	var keys []string
	seen := map[string]bool{}
	for _, pair := range strings.Split(raw, "&") {
		key, pairValue, hasValue := strings.Cut(pair, "=")
		decoded, decodeErr := url.QueryUnescape(strings.ReplaceAll(key, ";", "%3B"))
		if decodeErr != nil || decoded == "" || tracking[decoded] || !hasValue || pairValue == "" || seen[decoded] {
			continue
		}
		keys = append(keys, decoded)
		seen[decoded] = true
	}
	var out []string
	for _, key := range keys {
		for _, value := range values[key] {
			if value == "" {
				continue
			}
			out = append(out, url.QueryEscape(key)+"="+url.QueryEscape(value))
		}
	}
	return strings.Join(out, "&")
}

func telegramText(s *goquery.Selection) string {
	if s == nil || s.Length() == 0 {
		return ""
	}
	var parts []string
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			if value := strings.TrimSpace(node.Data); value != "" {
				parts = append(parts, value)
			}
		}
		if node.Type == html.ElementNode && (node.Data == "script" || node.Data == "style") {
			return
		}
		// Keep <br> line structure so cleanTelegramContent can drop chrome
		// lines such as "Forwarded from …"; inline whitespace is normalized per line.
		if node.Type == html.ElementNode && (node.Data == "br" || node.Data == "p" || node.Data == "div") {
			parts = append(parts, "\n")
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	for _, node := range s.Nodes {
		walk(node)
	}
	return strings.Join(parts, " ")
}

var (
	telegramForwardedHeaderLine = regexp.MustCompile(`(?i)^\s*Forwarded from\b`)
	telegramOpenInLine          = regexp.MustCompile(`(?i)^\s*(?:View|Open) in Telegram\s*$`)
)

// cleanTelegramContent drops identifiable chrome lines and normalizes
// whitespace. Only a leading "Forwarded from …" line and a trailing line that
// is exactly "View/Open in Telegram" are removed, and only when other text
// remains. Arrow-prefixed lines are kept: they are usually author bullets, and
// Telegram renders reply/forward chrome in separate elements outside the text.
// Line filtering runs before whitespace is collapsed.
func cleanTelegramContent(content string) string {
	lines := make([]string, 0, 4)
	for _, line := range strings.Split(content, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" && (len(lines) == 0 || lines[len(lines)-1] == "") {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > 1 && telegramForwardedHeaderLine.MatchString(lines[0]) {
		lines = lines[1:]
	}
	if len(lines) > 1 && telegramOpenInLine.MatchString(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	content = strings.Join(lines, "\n")
	if strings.EqualFold(strings.TrimSpace(content), "Please open Telegram to view this post") {
		return ""
	}
	content = strings.Map(func(r rune) rune {
		if r <= 0x08 || r >= 0x0b && r <= 0x0c || r >= 0x0e && r <= 0x1f || r >= 0x7f && r <= 0x9f {
			return -1
		}
		return r
	}, content)
	return strings.TrimSpace(content)
}

func telegramPythonTitle(content string) string {
	lines := strings.Split(content, "\n")
	title := ""
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			title = strings.TrimSpace(line)
			break
		}
	}
	if title == "" {
		return "Telegram Post"
	}
	for _, prefix := range []*regexp.Regexp{regexp.MustCompile(`(?i)^(Forwarded from|Reply to|@[\p{L}\p{N}_]+:?\s*)`), regexp.MustCompile(`^\s*[🔗📎📷🎥📄]\s*`)} {
		title = prefix.ReplaceAllString(title, "")
	}
	if len([]rune(title)) <= 120 {
		return title
	}
	r := []rune(title)
	cut := string(r[:120])
	for _, ending := range []string{". ", "! ", "? ", ": ", " - ", " – ", " — "} {
		if p := strings.LastIndex(cut, ending); p >= 0 && runeLen(cut[:p]) > 60 {
			return strings.TrimSpace(cut[:p+1])
		}
	}
	words := strings.Fields(cut)
	if len(words) > 1 {
		return strings.Join(words[:len(words)-1], " ") + "..."
	}
	return string(r[:117]) + "..."
}

func telegramHashtags(content string) []string {
	tags := []string{}
	seen := map[string]bool{}
	for _, loc := range regexp.MustCompile(`(?:^|\s)#([\p{L}\p{N}_]+)`).FindAllStringSubmatch(content, -1) {
		if len(loc) < 2 {
			continue
		}
		tag := strings.ToLower(strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
				return r
			}
			return -1
		}, loc[1]))
		if tag != "" && !seen[tag] {
			seen[tag] = true
			tags = append(tags, tag)
			if len(tags) == 20 {
				break
			}
		}
	}
	return tags
}

func telegramVideoCover(msg *goquery.Selection) string {
	var image string
	msg.Find("video[poster],.tgme_widget_message_video_thumb,.video-thumb img").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if s.Closest(".tgme_widget_message_reply,.tgme_widget_message_forwarded_from").Length() > 0 {
			return true
		}
		raw := s.AttrOr("poster", s.AttrOr("src", ""))
		if m := backgroundURL.FindStringSubmatch(s.AttrOr("style", "")); len(m) > 1 {
			raw = m[1]
		}
		image = safeRSSHTTPURL(raw, "https://t.me")
		return image == ""
	})
	return image
}

func telegramMediaInfo(msg *goquery.Selection, pageURL string) map[string]any {
	info := map[string]any{"video_url": nil, "document_url": nil, "audio_url": nil, "sticker_url": nil, "poll_data": nil, "location_data": nil, "media_type": nil, "duration": nil, "file_size": nil, "file_name": nil}
	for _, sel := range []string{"video[src]", ".video-message video", ".media-video video", "source[src]"} {
		if el := msg.Find(sel).First(); el.Length() > 0 && el.AttrOr("src", "") != "" {
			if normalized := telegramNormalizeURL(el.AttrOr("src", ""), pageURL); normalized != "" {
				info["video_url"] = normalized
			}
			info["media_type"] = "video"
			if d := el.AttrOr("duration", ""); d != "" {
				info["duration"] = d
			}
			break
		}
	}
	for _, sel := range []string{`a[href*="/file/"]`, ".document a[href]", ".attachment a[href]", ".file-download a[href]"} {
		if el := msg.Find(sel).First(); el.Length() > 0 {
			href := el.AttrOr("href", "")
			if href == "" {
				continue
			}
			if normalized := telegramNormalizeURL(href, pageURL); normalized != "" {
				info["document_url"] = normalized
			}
			info["media_type"] = "document"
			if name := strings.TrimSpace(el.Find(".file-name,.document-name").First().Text()); name != "" {
				info["file_name"] = name
			}
			if size := strings.TrimSpace(msg.Find(".file-size,.document-size").First().Text()); size != "" {
				info["file_size"] = size
			}
			break
		}
	}
	for _, sel := range []string{"audio[src]", ".audio-message audio", ".voice-message audio"} {
		if el := msg.Find(sel).First(); el.Length() > 0 && el.AttrOr("src", "") != "" {
			if normalized := telegramNormalizeURL(el.AttrOr("src", ""), pageURL); normalized != "" {
				info["audio_url"] = normalized
			}
			info["media_type"] = "audio"
			if d := el.AttrOr("duration", ""); d != "" {
				info["duration"] = d
			}
			break
		}
	}
	if el := msg.Find(".sticker img,.animated-sticker img").First(); el.Length() > 0 && el.AttrOr("src", "") != "" {
		if normalized := telegramNormalizeURL(el.AttrOr("src", ""), pageURL); normalized != "" {
			info["sticker_url"] = normalized
		}
		info["media_type"] = "sticker"
	}
	if poll := msg.Find(".poll,.quiz").First(); poll.Length() > 0 {
		if question := poll.Find(".poll-question,.quiz-question").First(); question.Length() > 0 {
			options := []string{}
			poll.Find(".poll-option,.quiz-option").Each(func(_ int, option *goquery.Selection) { options = append(options, strings.TrimSpace(option.Text())) })
			kind := "poll"
			if poll.Is(".quiz") {
				kind = "quiz"
			}
			info["poll_data"] = map[string]any{"question": strings.TrimSpace(question.Text()), "options": options, "type": kind}
			info["media_type"] = "poll"
		}
	}
	if location := msg.Find(".location,.venue").First(); location.Length() > 0 {
		var locationURL any
		if href := location.Find(`a[href*="maps.google.com"],a[href*="openstreetmap.org"]`).First().AttrOr("href", ""); href != "" {
			locationURL = href
		}
		info["location_data"] = map[string]any{"text": strings.TrimSpace(location.Text()), "url": locationURL}
		info["media_type"] = "location"
	}
	return info
}

func telegramNormalizeURL(raw, pageURL string) string {
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		return "https:" + raw
	}
	if strings.HasPrefix(raw, "/") {
		return "https://t.me" + raw
	}
	if u, err := url.Parse(raw); err == nil && articlelink.HostIs(u.Hostname(), "t.me") {
		if match := regexp.MustCompile(`cdn\d*\.t\.me/file/(.*)`).FindStringSubmatch(raw); len(match) > 1 {
			return "https://t.me/file/" + match[1]
		}
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	return ""
}

func telegramSourceMedia(msg *goquery.Selection, pageURL string) []map[string]any {
	mediaMsg := msg.Clone()
	mediaMsg.Find("img").Each(func(_ int, image *goquery.Selection) {
		if image.AttrOr("src", "") == "" {
			source := image.AttrOr("data-src", "")
			if source == "" {
				source = image.AttrOr("data-lazy-src", "")
			}
			if source != "" {
				image.SetAttr("src", source)
			}
		}
	})
	media := telegramMedia(mediaMsg)
	backgroundImages := telegramBackgroundImageURLs(msg, pageURL)
	seen := map[string]bool{}
	out := make([]map[string]any, 0, len(media))
	for _, item := range media {
		u := telegramNormalizeURL(item.URL, pageURL)
		if u == "" && (item.Type == "poll" || item.Type == "location" || item.Type == "contact") && strings.HasPrefix(item.URL, "#"+item.Type+"_") {
			u = item.URL
		}
		nullDirectVideoURL := u == "" && item.Type == "video" && item.Source == "direct_video"
		nullDirectAudioURL := u == "" && item.Type == "audio" && item.Source == "direct_audio"
		if (u == "" && !nullDirectVideoURL && !nullDirectAudioURL) || seen[u] {
			continue
		}
		seen[u] = true
		var mediaURL any = u
		if nullDirectVideoURL || nullDirectAudioURL {
			mediaURL = nil
		}
		m := map[string]any{"url": mediaURL, "type": item.Type}
		switch item.Type {
		case "image":
			m["thumbnail"] = u
		case "video":
			m["thumbnail"] = nil
			if item.Thumbnail != "" {
				if thumbnail := telegramNormalizeURL(item.Thumbnail, pageURL); thumbnail != "" {
					m["thumbnail"] = thumbnail
				}
			}
			m["duration"] = nil
			if item.Duration != "" {
				m["duration"] = item.Duration
			}
			m["source"] = item.Source
			if duration := telegramMediaDuration(msg, item.URL, pageURL, "video[src],.video-message video,.media-video video,source[src]"); duration != nil {
				m["duration"] = duration
			}
		case "audio":
			m["duration"] = nil
			if item.Duration != "" {
				m["duration"] = item.Duration
			}
			m["source"] = item.Source
			if duration := telegramMediaDuration(msg, item.URL, pageURL, "audio[src],.audio-message audio,.voice-message audio"); duration != nil {
				m["source"] = "direct_audio"
				m["duration"] = duration
			}
		case "document":
			m["thumbnail"] = nil
			if item.Thumbnail != "" {
				if thumbnail := telegramNormalizeURL(item.Thumbnail, pageURL); thumbnail != "" {
					m["thumbnail"] = thumbnail
				}
			}
			if item.Type == "document" && m["thumbnail"] == nil {
				continue
			}
		case "gif", "sticker", "animated_sticker":
			m["thumbnail"] = nil
			if item.Thumbnail != "" {
				if thumbnail := telegramNormalizeURL(item.Thumbnail, pageURL); thumbnail != "" {
					m["thumbnail"] = thumbnail
				}
			}
			m["source"] = item.Source
		case "poll":
			m["source"] = item.Source
			m["poll_data"] = item.PollData
		case "location":
			m["source"] = item.Source
			locationData := map[string]any{"text": item.LocationData["text"], "url": nil}
			if value, ok := item.LocationData["url"].(string); ok && value != "" {
				locationData["url"] = value
			}
			m["location_data"] = locationData
		case "contact":
			m["source"] = item.Source
			m["contact_data"] = item.ContactData
		}
		out = append(out, m)
	}
	rank := map[string]int{"image": 0, "video": 1, "audio": 2, "sticker": 3, "animated_sticker": 3, "gif": 4, "document": 5, "poll": 6, "location": 7, "contact": 8}
	sort.SliceStable(out, func(i, j int) bool {
		a, _ := out[i]["type"].(string)
		b, _ := out[j]["type"].(string)
		aRank, bRank := rank[a], rank[b]
		if a == "image" && backgroundImages[out[i]["url"].(string)] {
			aRank = 9
		}
		if b == "image" && backgroundImages[out[j]["url"].(string)] {
			bRank = 9
		}
		return aRank < bRank
	})
	return out
}

func telegramBackgroundImageURLs(msg *goquery.Selection, pageURL string) map[string]bool {
	excluded := map[string]bool{
		"tg-emoji": true, "emoji": true, "tg-emoji-wrap": true,
		"tgme_widget_message_user_photo": true, "tgme_widget_message_owner_photo": true,
		"message_author_photo": true, "avatar": true, "channel_photo": true,
		"bgcolor0": true, "bgcolor1": true, "bgcolor2": true, "bgcolor3": true,
		"bgcolor4": true, "bgcolor5": true, "bgcolor6": true, "bgcolor7": true,
	}
	backgrounds := map[string]bool{}
	msg.Find("[style*='background-image']").Each(func(_ int, el *goquery.Selection) {
		classNames, _ := el.Attr("class")
		for _, className := range strings.Fields(classNames) {
			if excluded[className] {
				return
			}
		}
		style := el.AttrOr("style", "")
		for _, match := range backgroundURL.FindAllStringSubmatch(style, -1) {
			if len(match) > 1 {
				if normalized := telegramNormalizeURL(strings.TrimSpace(match[1]), pageURL); normalized != "" {
					backgrounds[normalized] = true
				}
			}
		}
	})
	return backgrounds
}

func telegramMediaDuration(msg *goquery.Selection, mediaURL, pageURL, selector string) any {
	var duration any
	msg.Find(selector).EachWithBreak(func(_ int, el *goquery.Selection) bool {
		raw := el.AttrOr("src", "")
		if raw == "" {
			raw = el.AttrOr("data-src", "")
		}
		if raw == "" || telegramNormalizeURL(raw, pageURL) != telegramNormalizeURL(mediaURL, pageURL) {
			return true
		}
		duration = telegramDuration(el)
		return false
	})
	return duration
}

func telegramDuration(el *goquery.Selection) any {
	if value := el.AttrOr("duration", ""); value != "" {
		return value
	}
	if value := el.AttrOr("data-duration", ""); value != "" {
		return value
	}
	if value := el.AttrOr("data-time", ""); value != "" {
		return value
	}
	if match := regexp.MustCompile(`(\d{1,2}:\d{2})`).FindStringSubmatch(el.Text()); len(match) > 1 {
		return match[1]
	}
	return nil
}
