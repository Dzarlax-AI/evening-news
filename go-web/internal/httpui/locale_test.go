package httpui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestCatalogSubstitutionsPreservePlaceholders(t *testing.T) {
	placeholder := regexp.MustCompile(`\$\{[^}]+\}|%[a-zA-Z]`)
	for ru, sr := range uiCatalog {
		if strings.TrimSpace(ru) == "" || strings.TrimSpace(sr) == "" {
			t.Fatal("empty catalog entry")
		}
		a, b := placeholder.FindAllString(ru, -1), placeholder.FindAllString(sr, -1)
		if strings.Join(a, "\x00") != strings.Join(b, "\x00") {
			t.Errorf("placeholder mismatch for %q", ru)
		}
	}
}
func TestSerbianOnboardingSourceInventory(t *testing.T) {
	cyrillic := regexp.MustCompile(`[А-Яа-яЁё]`)
	for _, path := range []string{"../../templates/admin/login.html", "../../templates/admin/setup.html", "../../../web/static/js/onboarding.js"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if cyrillic.MatchString(translateUISource(string(b), "sr-Latn")) {
			t.Errorf("untranslated onboarding source: %s", path)
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/login?locale=sr-Latn", nil)
	serveLocalizedSetup(w, r, "../../templates/admin/login.html")
	if !strings.Contains(w.Body.String(), `lang="sr-Latn"`) || !strings.Contains(w.Body.String(), "Dobro došli nazad") || !strings.Contains(w.Body.String(), "onboarding.js?locale=sr-Latn") {
		t.Fatalf("localized login missing expected output: %s", w.Body.String())
	}
}

func TestSourceTranslationDoesNotChangeRenderedUserData(t *testing.T) {
	reader := &localizedFakeReader{&fakeReader{article: map[string]any{"title": "Категории", "summary": "Новости", "is_advertisement": false}}}
	mux := http.NewServeMux()
	testHandler(reader).Register(mux)
	w := request(mux, "GET", "/sr/article/1")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Категории") {
		t.Fatalf("user data changed: status=%d body=%s", w.Code, w.Body.String())
	}
}
func TestLocalizedETagAndCanonical(t *testing.T) {
	reader := &localizedFakeReader{&fakeReader{}}
	mux := http.NewServeMux()
	testHandler(reader).Register(mux)
	ru := request(mux, "GET", "/search?q=cloud&locale=ru")
	sr := request(mux, "GET", "/sr/search?q=cloud")
	if ru.Header().Get("ETag") == "" || sr.Header().Get("ETag") == "" || ru.Header().Get("ETag") == sr.Header().Get("ETag") {
		t.Fatal("locale variants share an ETag")
	}
	if !strings.Contains(sr.Body.String(), `hreflang="sr-Latn"`) || !strings.Contains(sr.Body.String(), `rel="canonical"`) {
		t.Fatal("locale metadata missing")
	}
	r := httptest.NewRequest("GET", "/sr/search?q=cloud", nil)
	r.Header.Set("If-None-Match", sr.Header().Get("ETag"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified {
		t.Fatalf("conditional request status=%d", w.Code)
	}
}

func TestSerbianAdminCatalogInventory(t *testing.T) {
	b, err := os.ReadFile("../../../web/static/js/main.js")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`[А-Яа-яЁё]`).MatchString(translateUISource(string(b), "sr-Latn")) {
		t.Error("untranslated shared script")
	}
	cyrillic := regexp.MustCompile(`[А-Яа-яЁё]+`)
	for _, name := range []string{"admin_base.html", "topics.html", "categories.html", "sources.html", "summaries.html", "settings.html", "related_feedback.html", "dashboard.html"} {
		path := "../../templates/admin/" + name
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := translateUISource(string(b), "sr-Latn")
		if matches := cyrillic.FindAllString(text, -1); len(matches) > 0 {
			t.Errorf("%s has untranslated source: %v", name, matches)
		}
	}
}

func TestSerbianAdminContextLabels(t *testing.T) {
	for page, want := range map[string]string{
		"sources":  `data-filter="all">Svi `,
		"topics":   `value="active">Aktivne<`,
		"settings": "Resetuj provajdera i modele",
	} {
		source, err := os.ReadFile("../../templates/admin/" + page + ".html")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(translateUISource(string(source), "sr-Latn"), want) {
			t.Errorf("%s lacks %q", page, want)
		}
	}
	if translateUISource("Все категории", "sr-Latn") != "Sve kategorije" {
		t.Error("source filter must not change category gender")
	}
}

func TestLocaleClientBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	for _, tc := range []struct {
		name     string
		args     []string
		timezone string
	}{
		{"admin records", []string{"--test", "../../test/admin_records.test.cjs"}, ""},
		{"dashboard", []string{"--test", "../../test/dashboard.test.cjs"}, ""},
		{"schedules", []string{"--test", "../../test/schedules.test.cjs"}, ""},
		{"locale behavior", []string{"../../test/locale_behavior.cjs"}, ""},
		{"summaries date", []string{"--test", "../../test/summaries_date.test.cjs"}, "Pacific/Kiritimati"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(node, tc.args...)
			if tc.timezone != "" {
				cmd.Env = append(os.Environ(), "TZ="+tc.timezone)
			}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", tc.name, err, output)
			}
		})
	}
}

func TestSerbianReaderLabelsOriginalText(t *testing.T) {
	b, err := os.ReadFile("../../templates/public/fragments/article_reader.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`Prikaži izvorni tekst`, `lang="und"`, `Izvorni tekst`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("reader missing %q", want)
		}
	}
}
