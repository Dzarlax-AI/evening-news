package processing

import (
	"github.com/Dzarlax-AI/evening-news/go-processing/internal/store"
	"testing"
	"time"
)

func TestParseCollectorPublicationDateInUTC(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
	}{
		{"2026-10-14T00:00:00", "2026-10-14 00:00:00"},
		{"2026-10-14T12:34:56.123456789-04:00", "2026-10-14 16:34:56"},
		{"Wed, 14 Oct 2026 12:34:56 -0400", "2026-10-14 16:34:56"},
	} {
		got := parseDate(tc.input)
		if got == nil || got.UTC().Format("2006-01-02 15:04:05") != tc.want {
			t.Errorf("parseDate(%q)=%v want UTC %s", tc.input, got, tc.want)
		}
	}
	if got := parseDate("not a publication date"); got != nil {
		t.Fatalf("malformed date produced a value: %v", got)
	}
}

func TestExtractionQualityRejectsShortConsentAndAcceptsSyntheticArticle(t *testing.T) {
	consent := "Before you continue to Google we use cookies and data to deliver services and improve quality."
	if isGoodExtractionContent(consent, 10000) {
		t.Fatal("short consent page passed extraction quality checks")
	}
	article := "Researchers published a detailed report describing the unusual results of a cooperative quantum experiment. " +
		"The team compared several independent measurements and found that the revised model explained observations more accurately. " +
		"Their analysis also describes remaining uncertainty, practical limitations, and plans for a larger follow-up study."
	if !isGoodExtractionContent(article, 10000) {
		t.Fatal("synthetic article content failed extraction quality checks")
	}
}

func TestScientificTitleFallbackIsLimitedToKnownResearchDomains(t *testing.T) {
	title := "Synthetic study of cooperative quantum systems"
	if !scientificTitleFallback(title, "https://arxiv.org/abs/1234") {
		t.Fatal("scientific paper title fallback was not enabled")
	}
	if scientificTitleFallback(title, "https://ordinary.example/news") {
		t.Fatal("ordinary site unexpectedly received scientific-title fallback")
	}
}

func TestPublicationUpgrade(t *testing.T) {
	for _, tc := range []struct {
		old, next string
		want      bool
	}{
		{"", "2026-12-19T17:39:33-05:00", true},
		{"2018-01-01T10:00:00", "2018-01-01T11:00:00", false},
		{"2026-12-18", "2026-12-18T12:00:00", true},
		{"2026-12-18", "2026-12-17T23:00:00Z", true},
		{"2026-12-18", "2026-12-19", false},
		{"2026-12-18", "2026-12-16T23:00:00Z", false},
		{"", "1989-12-31", false}, {"", time.Now().Add(3 * time.Minute).Format(time.RFC3339), false},
	} {
		for _, source := range []string{"rss", "custom", "telegram"} {
			a := store.Article{SourceType: source, URL: "https://example.org/article", PublishedAt: parseDate(tc.old)}
			d := publicationUpgrade(a, tc.next)
			if (d != nil) != tc.want || tc.want && tc.old == "" && d.Format(time.RFC3339) != "2026-12-19T22:39:33Z" {
				t.Errorf("%s %v: %v", source, tc, d)
			}
		}
	}
	if publicationUpgrade(store.Article{SourceType: "telegram", URL: "https://t.me/sample/1"}, "2026-12-18T08:12:00Z") != nil {
		t.Fatal("plain post changed")
	}
}

func TestTelegramVerificationOutcomes(t *testing.T) {
	retry := Extracted{Error: "native_browser_http_rejected", Retryable: true}
	if telegramFallbackAllowed(retry, 1, 3) || !telegramFallbackAllowed(retry, 3, 3) || telegramFallbackAllowed(Extracted{Error: "busy"}, 3, 3) || !telegramFallbackAllowed(Extracted{Error: "upstream_auth_required", Terminal: true}, 1, 3) {
		t.Fatal("verification retry policy")
	}
	for _, host := range []string{"maps.app.goo.gl", "www.google.com/search", "play.google.com", "apps.apple.com", "wa.me", "forms.gle", "wolt.com", "booking.com", "rent.example", "example.org/promo/a", "bit.ly", "www.x.com", "t.me"} {
		if ExtractableURL("https://" + host) {
			t.Errorf("non-article %s", host)
		}
	}
	if !ExtractableURL("https://ovdix.com/story?via=t.me") || hasExtractionSkipDomain("https://ovdix.com/story?via=t.me") {
		t.Fatal("host boundary")
	}
}
