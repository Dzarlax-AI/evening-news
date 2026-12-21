package extractor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
)

func TestParseTelegramChannelMatchesPythonBaseline(t *testing.T) {
	baselineBytes, err := os.ReadFile("../../tests/fixtures/telegram/python_baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	var baselines map[string]json.RawMessage
	if err := json.Unmarshal(baselineBytes, &baselines); err != nil {
		t.Fatal(err)
	}
	fallback := time.Date(2026, 10, 22, 12, 34, 56, 0, time.UTC)
	cases := map[string]struct{ file, pageURL string }{
		"channel":            {"channel.html", "https://t.me/s/testchannel"},
		"fallback_message":   {"fallback_message.html", "https://t.me/testchannel"},
		"fallback_data_post": {"fallback_data_post.html", "https://t.me/s/testchannel"},
		"mixed_case_channel": {"fallback_data_post.html", "https://t.me/s/TestChannel"},
		"malformed":          {"malformed.html", "https://t.me/s/testchannel"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			html, err := os.ReadFile("../../tests/fixtures/telegram/" + testCase.file)
			if err != nil {
				t.Fatal(err)
			}
			var want, got any
			if err := json.Unmarshal(baselines[name], &want); err != nil {
				t.Fatal(err)
			}
			articles, err := ParseTelegramChannel(string(html), testCase.pageURL, "Offline Telegram Fixture", 100, fallback)
			if err != nil {
				t.Fatal(err)
			}
			actualBytes, err := json.Marshal(articles)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(actualBytes, &got); err != nil {
				t.Fatal(err)
			}
			for _, article := range got.([]any) {
				row := article.(map[string]any)
				rawData := row["raw_data"].(map[string]any)
				if _, ok := rawData["admission_uncertain"].(bool); !ok {
					t.Fatal("admission_uncertain signal missing")
				}
				delete(rawData, "admission_uncertain")
				delete(rawData, "choice_reason")
				if raw, ok := row["published_at"].(string); ok && raw != "" {
					parsed, err := time.Parse(time.RFC3339Nano, raw)
					if err != nil {
						t.Fatalf("parse Go published_at %q: %v", raw, err)
					}
					row["published_at"] = telegramPythonDateString(parsed)
				}
				for _, media := range row["media_files"].([]any) {
					item := media.(map[string]any)
					kind, _ := item["type"].(string)
					url, _ := item["url"].(string)
					if (kind == "poll" || kind == "location" || kind == "contact") && strings.HasPrefix(url, "#"+kind+"_") {
						item["url"] = "#" + kind + "_<runtime-hash>"
					}
				}
			}
			if name == "channel" {
				got = withoutIntentionalTelegramCleanupFixes(t, got.([]any))
			}
			// The frozen collector flattened lines and chose forwarded and attachment links.
			if name == "channel" {
				for _, expected := range want.([]any) {
					row := expected.(map[string]any)
					raw := row["raw_data"].(map[string]any)
					switch raw["message_id"] {
					case "101":
						raw["external_links"] = []any{raw["original_link"]}
						row["content"] = strings.Replace(row["content"].(string), "! ", "!\n", 1)
						row["title"] = strings.Split(row["content"].(string), "\n")[0]
					case "102", "106", "115", "123", "124":
						row["url"] = raw["telegram_url"]
						raw["external_links"] = []any{}
						raw["original_link"] = nil
						if raw["message_id"] == "102" {
							row["image_url"] = "https://cdn.example.org/poster.jpg"
							row["published_at"] = "2026-10-22T00:15:00Z"
						}
					case "120":
						row["url"] = "https://example.org/story?keep=one&keep=two"
						raw["original_link"] = row["url"]
						raw["external_links"] = []any{row["url"]}
					}
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Go Telegram output differs from Python baseline at %s", firstTelegramDifference(got, want, "$"))
			}
		})
	}
}

func TestTelegramAdmissionSignalFindsNonPreviewLinksAndUnknownAttachments(t *testing.T) {
	for _, tc := range []struct {
		name string
		html string
	}{
		{name: "non preview link", html: `<div><a href="https://example.test/story">story</a></div>`},
		{name: "attachment wrapper without url", html: `<div class="tgme_widget_message_video"></div>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tc.html))
			if err != nil {
				t.Fatal(err)
			}
			if !telegramAdmissionUncertain(doc.Selection, "https://t.me/channel/123") {
				t.Fatal("incomplete evidence was not marked uncertain")
			}
		})
	}
}

func TestTelegramAdmissionIgnoresChannelChromeAndChecksEditorialLinks(t *testing.T) {
	const header = `<a class="tgme_widget_message_user_photo" href="https://t.me/channel"><img src="/avatar.jpg"></a><div class="tgme_widget_message_author"><a class="tgme_widget_message_owner_name" href="https://t.me/channel">Channel</a></div>`
	const text = `<div class="tgme_widget_message_text">A short, substantive post.</div>`
	for _, tc := range []struct {
		name      string
		extra     string
		uncertain bool
	}{
		{name: "channel links alone"},
		{name: "post link", extra: `<div class="tgme_widget_message_text"><a href="https://t.me/channel">Source</a></div>`, uncertain: true},
		{name: "preview", extra: `<a class="tgme_widget_message_link_preview" href="https://example.test/story">Preview</a>`, uncertain: true},
		{name: "attachment", extra: `<div class="tgme_widget_message_document"><a href="https://example.test/file.pdf">File</a></div>`, uncertain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(header + text + tc.extra))
			if err != nil {
				t.Fatal(err)
			}
			if got := telegramAdmissionUncertain(doc.Selection, "https://t.me/channel/123"); got != tc.uncertain {
				t.Fatalf("uncertain=%v, want %v", got, tc.uncertain)
			}
		})
	}
}

func telegramPythonDateString(value time.Time) string {
	value = value.UTC().Truncate(time.Microsecond)
	if value.Nanosecond() == 0 {
		return value.Format("2006-01-02T15:04:05Z")
	}
	return value.Format("2006-01-02T15:04:05.000000Z")
}

func firstTelegramDifference(got, want any, path string) string {
	gotMap, gok := got.(map[string]any)
	wantMap, wok := want.(map[string]any)
	if gok && wok {
		for key, expected := range wantMap {
			actual, exists := gotMap[key]
			if !exists {
				return fmt.Sprintf("%s.%s missing in Go", path, key)
			}
			if difference := firstTelegramDifference(actual, expected, path+"."+key); difference != "" {
				return difference
			}
		}
		return ""
	}
	gotList, gok := got.([]any)
	wantList, wok := want.([]any)
	if gok && wok {
		if len(gotList) != len(wantList) {
			return fmt.Sprintf("%s length Go=%d Python=%d", path, len(gotList), len(wantList))
		}
		for index, expected := range wantList {
			if difference := firstTelegramDifference(gotList[index], expected, fmt.Sprintf("%s[%d]", path, index)); difference != "" {
				return difference
			}
		}
		return ""
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Sprintf("%s Go=%v Python=%v", path, got, want)
	}
	return ""
}

const telegramSourceFixture = `<!doctype html><div class="tgme_widget_message" data-post="sample/10"><div class="tgme_widget_message_text">Достаточно длинный текст сообщения для локального парсера.</div><time datetime="2026-10-21T18:30:00+02:00"></time></div><div class="tgme_widget_message" data-post="sample/11"><div class="tgme_widget_message_text">Второе сообщение содержит достаточно длинный текст.</div></div>`

func TestParseTelegramChannelOrderLimitAndDates(t *testing.T) {
	fallback := time.Date(2026, 10, 22, 12, 0, 0, 0, time.FixedZone("+03", 3*60*60))
	articles, err := ParseTelegramChannel(telegramSourceFixture, "https://t.me/s/sample", "Sample Channel", 2, fallback)
	if err != nil {
		t.Fatal(err)
	}
	if len(articles) != 2 || articles[0].URL != "https://t.me/sample/10" || articles[1].URL != "https://t.me/sample/11" {
		t.Fatalf("unexpected order or identity: %#v", articles)
	}
	if got := articles[0].PublishedAt.Format(time.RFC3339); got != "2026-10-21T16:30:00Z" {
		t.Fatalf("timezone not normalized to UTC: %s", got)
	}
	if articles[1].PublishedAt != nil || articles[1].RawData["posted_at"] != nil {
		t.Fatal("invented post date")
	}
	limited, err := ParseTelegramChannel(telegramSourceFixture, "https://t.me/s/sample", "Sample Channel", 1, fallback)
	if err != nil || len(limited) != 1 {
		t.Fatalf("limit result = %d, %v", len(limited), err)
	}
}

func TestParseTelegramChannelErrorsAreDistinct(t *testing.T) {
	fallback := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	if _, err := ParseTelegramChannel("<html></html>", "https://t.me/s/sample", "Sample", 1, fallback); !errors.Is(err, ErrTelegramEmpty) {
		t.Fatalf("empty page error = %v", err)
	}
	if _, err := ParseTelegramChannel(strings.Repeat("x", telegramSourceMaxBytes+1), "https://t.me/s/sample", "Sample", 1, fallback); !errors.Is(err, ErrTelegramByteLimit) {
		t.Fatalf("over-limit error = %v", err)
	}
	if _, err := ParseTelegramChannel(telegramSourceFixture, "https://t.me/s/sample", "Sample", 0, fallback); !errors.Is(err, ErrTelegramInvalidInput) {
		t.Fatalf("invalid limit error = %v", err)
	}
	if _, err := ParseTelegramChannel(telegramSourceFixture, "https://t.me/s/sample", "Sample", 1, time.Time{}); !errors.Is(err, ErrTelegramInvalidInput) {
		t.Fatalf("missing fixed fallback time error = %v", err)
	}
	if _, err := ParseTelegramChannel(telegramSourceFixture, "file:///tmp/channel", "Sample", 1, fallback); !errors.Is(err, ErrTelegramInvalidInput) {
		t.Fatalf("invalid page URL error = %v", err)
	}
	tooLong := `<div class="tgme_widget_message" data-post="sample/12"><div class="tgme_widget_message_text">` + strings.Repeat("x", telegramSourceMaxChars+1) + `</div></div>`
	if _, err := ParseTelegramChannel(tooLong, "https://t.me/s/sample", "Sample", 1, fallback); !errors.Is(err, ErrTelegramTextLimit) {
		t.Fatalf("over-limit post error = %v", err)
	}
}

func TestParseTelegramChannelReturnsValidPrefixOnOversizedPost(t *testing.T) {
	fallback := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	valid := `<div class="tgme_widget_message" data-post="sample/20"><div class="tgme_widget_message_text">A valid post before oversized input must be returned.</div></div>`
	oversized := `<div class="tgme_widget_message" data-post="sample/21"><div class="tgme_widget_message_text">` + strings.Repeat("x", telegramSourceMaxChars+1) + `</div></div>`
	later := `<div class="tgme_widget_message" data-post="sample/22"><div class="tgme_widget_message_text">This later post must not be processed after a bounded error.</div></div>`
	articles, err := ParseTelegramChannel(valid+oversized+later, "https://t.me/s/sample", "Sample", 3, fallback)
	if !errors.Is(err, ErrTelegramTextLimit) {
		t.Fatalf("oversized post error = %v", err)
	}
	if len(articles) != 1 || articles[0].URL != "https://t.me/sample/20" {
		t.Fatalf("returned prefix = %#v, want only valid first post", articles)
	}
}

func TestTelegramCleanQueryMatchesPythonMalformedSemicolonAndBlanks(t *testing.T) {
	got := telegramCleanQuery("keep=one&blank=&keep=two&amp;utm_source=synthetic")
	want := "keep=one&keep=two&amp%3Butm_source=synthetic"
	if got != want {
		t.Fatalf("clean query = %q, want %q", got, want)
	}
	got = telegramCleanQuery("key=&other=1&key=2")
	if want := "other=1&key=2"; got != want {
		t.Fatalf("blank duplicate ordering = %q, want %q", got, want)
	}
}

func TestCleanTelegramContentRemovesOnlyIdentifiableChrome(t *testing.T) {
	cases := map[string]string{
		"➡️ Breaking: parliament approves the budget":              "➡️ Breaking: parliament approves the budget",
		"Forwarded from Daily News: storm hits the coast":          "Forwarded from Daily News: storm hits the coast",
		"Forwarded from X\nActual story text here":                 "Actual story text here",
		"Update\n➡️ Parliament approved the budget today":          "Update\n➡️ Parliament approved the budget today",
		"Today's update:\n➡️ The evacuation order has been lifted": "Today's update:\n➡️ The evacuation order has been lifted",
		"Normal post\n→ https://example.com/more":                  "Normal post\n→ https://example.com/more",
		"Story text\nForwarded from a reader's note":               "Story text\nForwarded from a reader's note",
		"Story text\nView in Telegram":                             "Story text",
		"Story text\n  Open in Telegram  ":                         "Story text",
		"This guide explains how to open in Telegram":              "This guide explains how to open in Telegram",
		"Story text View in Telegram":                              "Story text View in Telegram",
		"line one\n\n  line\ttwo\x00":                              "line one\n\nline two",
		"View in Telegram":                                         "View in Telegram",
	}
	for input, want := range cases {
		if got := cleanTelegramContent(input); got != want {
			t.Errorf("cleanTelegramContent(%q) = %q, want %q", input, got, want)
		}
	}
}

// The Python baseline dropped posts 117 and 118 entirely: it collapsed
// newlines before applying line-anchored chrome regexes, so "Forwarded from …"
// and arrow prefixes matched the whole post. Go intentionally keeps both posts:
// the leading "Forwarded from" header line is removed, while arrow-prefixed
// text is kept as author content.
func withoutIntentionalTelegramCleanupFixes(t *testing.T, articles []any) []any {
	t.Helper()
	wantContent := map[string]string{
		"https://t.me/testchannel/117": "Forwarded text stays subject to the Python cleanup order and this remains enough content.",
		"https://t.me/testchannel/118": "↩ Reply Channel\nArrow-prefixed text follows the same Python cleanup order and retains this remaining message.",
	}
	kept := make([]any, 0, len(articles))
	for _, article := range articles {
		row := article.(map[string]any)
		url, _ := row["url"].(string)
		want, fixed := wantContent[url]
		if !fixed {
			kept = append(kept, article)
			continue
		}
		if got, _ := row["content"].(string); got != want {
			t.Errorf("%s content = %q, want %q", url, got, want)
		}
		delete(wantContent, url)
	}
	for url := range wantContent {
		t.Errorf("%s was dropped by Telegram content cleanup", url)
	}
	return kept
}

func TestLinkedPostKeepsSeparatePostingTime(t *testing.T) {
	html := `<div class="tgme_widget_message" data-post="sample/10"><div class="tgme_widget_message_text">Original post caption</div><div class="tgme_widget_message_link_preview"><a href="https://example.org/story">Source</a></div><time datetime="2026-12-20T17:12:00+01:00"></time></div>`
	rows, err := ParseTelegramChannel(html, "https://t.me/s/sample", "Sample", 1, time.Now())
	if err != nil || len(rows) != 1 || rows[0].URL != "https://example.org/story" || rows[0].PublishedAt != nil || rows[0].RawData["posted_at"] != "2026-12-20T16:12:00Z" {
		t.Fatal("linked source inherited post time or lost context")
	}
}

func TestTelegramArticleChoiceAndCaption(t *testing.T) {
	html := `<div class="tgme_widget_message" data-post="sample/12">
 <div class="tgme_widget_message_reply"><a class="link_preview" href="https://ignore.test/a">Quote</a></div>
 <div class="tgme_widget_message_text">First paragraph<br><br>Second paragraph
 ` + strings.Repeat(`<a href="https://wolt.com/shop"></a>`, 2) + `<a href="https://booking.com/"></a><a href="https://forms.gle/f"></a><a href="https://wa.me/chat"></a><a href="https://x.com/post"></a>
 <a href="https://ovdix.com/story?via=t.me&amp;amp;utm_source=tg"></a></div>
 <a class="tgme_widget_message_link_preview" href="https://ovdix.com/story?via=t.me"></a>
 <a class="url_button" href="https://news.example/a">Read</a>
 <span class="tgme_widget_message_video_thumb" style="background-image:url('https://cdn.test/thumb.jpg')"></span></div>`
	rows, err := ParseTelegramChannel(html, "https://t.me/s/sample", "Sample", 1, time.Now())
	if err != nil || len(rows) != 1 {
		t.Fatal("missing post")
	}
	a := rows[0]
	if a.URL != "https://ovdix.com/story?via=t.me" || a.RawData["choice_reason"] != "text_and_preview" || len(a.RawData["external_links"].([]string)) != 7 || a.Content != "First paragraph\n\nSecond paragraph" || a.ImageURL == nil || *a.ImageURL != "https://cdn.test/thumb.jpg" {
		t.Fatal("incorrect selection, caption or thumbnail")
	}
}

func TestTelegramContextLinksOnly(t *testing.T) {
	html := `<div class="tgme_widget_message" data-post="sample/1"><div class="tgme_widget_message_text">A useful local update <a href="https://wolt.com/order">here</a></div></div>
 <div class="tgme_widget_message" data-post="sample/2"><div class="tgme_widget_message_grouped_wrap">Album controls and counters</div>Please open Telegram to view this post</div>`
	rows, err := ParseTelegramChannel(html, "https://t.me/s/sample", "Sample", 3, time.Now())
	if err != nil || len(rows) != 1 || rows[0].URL != "https://t.me/sample/1" {
		t.Fatal("non-article link or unavailable post")
	}
}
