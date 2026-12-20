package httpui

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/auth"
)

func adminTestService() *auth.Service {
	return auth.New(auth.Config{Username: "admin", Password: "secret", JWTSecret: "admin-test-jwt-secret", Development: true})
}

func adminBasicHeader() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:secret"))
}

func adminMux(t *testing.T, service *auth.Service) *http.ServeMux {
	t.Helper()
	renderer := New(Config{TemplatesDir: "../../templates"})
	mux := http.NewServeMux()
	RegisterAdmin(mux, service, renderer)
	return mux
}

func TestAdminRoutesRenderExistingPagesAndSetCookie(t *testing.T) {
	service := adminTestService()
	mux := adminMux(t, service)
	tests := []struct {
		path, title, marker, activeHref string
	}{
		{"/admin/", "Обзор", "usage-period", "/admin/"},
		{"/admin/sources", "Источники", "source-search", "/admin/sources"},
		{"/admin/topics", "Сюжеты", "topics-list", "/admin/topics"},
		{"/admin/related-feedback", "Отзывы по связям", "related-feedback-table", "/admin/topics"},
		{"/admin/summaries", "Выпуски", "send-digest-button", "/admin/summaries"},
		{"/admin/categories", "Категории", "serbian_display_name", "/admin/categories"},
		{"/admin/settings", "Настройки", "tg-chat-id", "/admin/settings"},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			request.Header.Set("Authorization", adminBasicHeader())
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if !strings.Contains(response.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("content type=%q", response.Header().Get("Content-Type"))
			}
			if !strings.Contains(response.Body.String(), "<title>"+tc.title+" — Evening News</title>") {
				t.Fatalf("page title not preserved: %s", response.Body.String()[:min(response.Body.Len(), 160)])
			}
			if !strings.Contains(response.Body.String(), tc.marker) {
				t.Fatalf("missing %q marker", tc.marker)
			}
			cookie := response.Header().Get("Set-Cookie")
			for _, attr := range []string{"admin_token=", "HttpOnly", "SameSite=Lax", "Path=/"} {
				if !strings.Contains(cookie, attr) {
					t.Fatalf("cookie missing %q: %s", attr, cookie)
				}
			}
			body := response.Body.String()
			if !strings.Contains(body, `href="`+tc.activeHref+`" aria-current="page"`) ||
				strings.Count(body, `aria-current="page"`) != 1 {
				t.Fatalf("expected exactly one current admin link for %s", tc.activeHref)
			}
			_, menu, found := strings.Cut(body, `class="nav-menu admin-sections">`)
			if !found {
				t.Fatal("missing admin section navigation")
			}
			menu, _, _ = strings.Cut(menu, "</div>")
			links := regexp.MustCompile(`href="([^"]+)"`).FindAllStringSubmatch(menu, -1)
			var targets []string
			for _, link := range links {
				targets = append(targets, link[1])
			}
			if strings.Join(targets, " ") != "/admin/ /admin/topics /admin/summaries /admin/sources /admin/categories /admin/settings" {
				t.Errorf("unexpected section navigation %v", targets)
			}
			if strings.Contains(body, "<style") || strings.Contains(body, " style=") || strings.Contains(body, " onclick=") {
				t.Error("admin markup should use shared CSS and event listeners")
			}
			if strings.Count(body, `id="admin-theme-toggle"`) != 1 || !strings.Contains(body, "prefers-color-scheme: dark") {
				t.Fatal("expected one shared theme control")
			}
		})
	}
}

func TestAdminCookieAndTrustedForwardAuthPagePaths(t *testing.T) {
	service := adminTestService()
	token, err := service.Mint("cookie-admin", auth.LevelAdmin)
	if err != nil {
		t.Fatal(err)
	}
	mux := adminMux(t, service)
	request := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	request.AddCookie(&http.Cookie{Name: auth.AdminCookie, Value: token})
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Basic" {
		t.Fatalf("admin page must retain Basic auth boundary, status=%d headers=%v", response.Code, response.Header())
	}

	forwarded := auth.New(auth.Config{TrustForwardAuth: true, JWTSecret: "forward-jwt-secret"})
	forwardMux := adminMux(t, forwarded)
	forwardRequest := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	forwardRequest.Header.Set("X-authentik-username", "proxy-admin")
	forwardResponse := httptest.NewRecorder()
	forwardMux.ServeHTTP(forwardResponse, forwardRequest)
	if forwardResponse.Code != 200 || !strings.Contains(forwardResponse.Header().Get("Set-Cookie"), "admin_token=") {
		t.Fatalf("forward auth status=%d headers=%v", forwardResponse.Code, forwardResponse.Header())
	}
}

func TestAdminRedirectsAndUnknownPaths(t *testing.T) {
	mux := adminMux(t, adminTestService())
	request := httptest.NewRequest(http.MethodGet, "/admin", nil)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusTemporaryRedirect || response.Header().Get("Location") != "/admin/" {
		t.Fatalf("admin redirect=%d %v", response.Code, response.Header())
	}
	request = httptest.NewRequest(http.MethodGet, "/admin/unknown", nil)
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown admin status=%d", response.Code)
	}
	for from, target := range map[string]string{
		"/admin/backup":                  "/admin/settings",
		"/admin/backup?locale=sr-Latn":   "/admin/settings?locale=sr-Latn",
		"/admin/stats":                   "/admin/#costs",
		"/admin/telegram":                "/admin/settings#telegram",
		"/admin/schedule":                "/admin/settings#schedule",
		"/admin/stats?locale=sr-Latn":    "/admin/?locale=sr-Latn#costs",
		"/admin/schedule?locale=sr-Latn": "/admin/settings?locale=sr-Latn#schedule",
		"/admin/telegram?locale=sr-Latn": "/admin/settings?locale=sr-Latn#telegram",
	} {
		request = httptest.NewRequest(http.MethodGet, from, nil)
		response = httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Errorf("%s bypassed admin authentication", from)
		}
		request.Header.Set("Authorization", adminBasicHeader())
		response = httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != http.StatusFound || response.Header().Get("Location") != target {
			t.Errorf("%s redirect=%d %v", from, response.Code, response.Header())
		}
	}
}

func TestAdminTemplateEscapesDynamicPageTitle(t *testing.T) {
	renderer := New(Config{TemplatesDir: "../../templates"})
	r := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	w := httptest.NewRecorder()
	payload := `"><script>alert(1)</script>`
	if err := renderer.RenderTemplate(w, r, "admin/dashboard.html", map[string]any{"Title": payload, "ActiveMenu": "dashboard"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), payload) || !strings.Contains(w.Body.String(), "&lt;script&gt;") {
		t.Fatalf("template did not escape dynamic title: %s", w.Body.String()[:min(w.Body.Len(), 240)])
	}
}

func TestRequireAPIAdminCSRFAndNativeCredentials(t *testing.T) {
	service := adminTestService()
	adminToken, _ := service.Mint("admin", auth.LevelAdmin)
	readerToken, _ := service.Mint("reader", auth.LevelAPIRead)
	mutated := 0
	protected := RequireAPIAdmin(service, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mutated++
		w.WriteHeader(http.StatusNoContent)
	}))
	tests := []struct {
		name, origin, fetchSite, authorization, cookie string
		status                                         int
	}{
		{"cookie hostile origin", "https://evil.example", "", "", adminToken, 403},
		{"cookie cross-site metadata", "", "cross-site", "", adminToken, 403},
		{"cookie with invalid bearer", "https://evil.example", "cross-site", "Bearer invalid", adminToken, 403},
		{"cookie same origin", "https://news.example", "same-origin", "", adminToken, 204},
		{"bearer native client", "https://evil.example", "cross-site", "Bearer " + adminToken, adminToken, 204},
		{"basic native client", "https://evil.example", "cross-site", adminBasicHeader(), adminToken, 204},
		{"reader token", "", "", "Bearer " + readerToken, "", 403},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "https://news.example/api/v1/schedule/settings", nil)
			r.Host = "news.example"
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				r.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			if tc.authorization != "" {
				r.Header.Set("Authorization", tc.authorization)
			}
			if tc.cookie != "" {
				r.AddCookie(&http.Cookie{Name: auth.AdminCookie, Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			protected.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
	if mutated != 3 {
		t.Fatalf("mutation handler calls=%d, want 3", mutated)
	}
}

func TestCSRFOriginParserRejectsMalformedOriginAndAllowsAbsentOrigin(t *testing.T) {
	for _, tc := range []struct {
		origin string
		want   bool
	}{{"", false}, {"null", true}, {"javascript://news.example", true}, {"https://evil.example", true}, {"https://news.example", false}} {
		r := httptest.NewRequest(http.MethodPost, "https://news.example/x", nil)
		r.Host = "news.example"
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if got := hasCrossSiteOrigin(r); got != tc.want {
			t.Fatalf("Origin=%q got %v want %v", tc.origin, got, tc.want)
		}
	}
}

func TestViberEditorRequiresManagedCredentials(t *testing.T) {
	renderer := New(Config{TemplatesDir: "../../templates"})
	for _, managed := range []bool{false, true} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/admin/settings?locale=sr-Latn", nil)
		if err := renderer.RenderTemplate(w, req, "admin/settings.html", map[string]any{
			"Managed": managed, "ActiveMenu": "settings",
		}); err != nil {
			t.Fatal(err)
		}
		body := w.Body.String()
		if !strings.Contains(body, `id="settings-tab-viber"`) ||
			strings.Contains(body, `id="viber-settings"`) != managed ||
			strings.Contains(body, "js/viber-settings.js") != managed ||
			strings.Contains(body, "samo u upravljanoj instalaciji") == managed {
			t.Errorf("incorrect Viber availability for managed=%t", managed)
		}
	}
}

func TestSerbianAdminPagesRenderLocalizedCopy(t *testing.T) {
	mux := adminMux(t, adminTestService())
	for _, path := range []string{"/admin/", "/admin/sources", "/admin/summaries", "/admin/topics", "/admin/related-feedback", "/admin/categories", "/admin/settings"} {
		req := httptest.NewRequest(http.MethodGet, path+"?locale=sr-Latn", nil)
		req.Header.Set("Authorization", adminBasicHeader())
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `lang="sr-Latn"`) {
			t.Fatalf("%s status=%d", path, w.Code)
		}
		if strings.ContainsAny(w.Body.String(), "АБВГДЕЖЗИЙКЛМНОПРСТУФХЦЧШЩЪЫЬЭЮЯабвгдежзийклмнопрстуфхцчшщъыьэюяЁё") {
			t.Errorf("untranslated Cyrillic in %s", path)
		}
	}
}

func TestSerbianAdminInlineScriptsParse(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	scripts := regexp.MustCompile(`(?s)<script(?:\s[^>]*)?>(.*?)</script>`)
	mux := adminMux(t, adminTestService())
	for _, path := range []string{"/admin/", "/admin/sources", "/admin/summaries", "/admin/topics", "/admin/related-feedback", "/admin/categories", "/admin/settings"} {
		req := httptest.NewRequest(http.MethodGet, path+"?locale=sr-Latn", nil)
		req.Header.Set("Authorization", adminBasicHeader())
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		for i, match := range scripts.FindAllStringSubmatch(w.Body.String(), -1) {
			if strings.TrimSpace(match[1]) == "" {
				continue
			}
			cmd := exec.Command(node, "--check")
			cmd.Stdin = strings.NewReader(match[1])
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("%s script %d: %s", path, i, out)
			}
		}
	}
}

func TestTopicsRoutesRequireAdmin(t *testing.T) {
	service := adminTestService()
	page := httptest.NewRecorder()
	adminMux(t, service).ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/admin/topics", nil))
	if page.Code != http.StatusUnauthorized {
		t.Fatalf("page status=%d", page.Code)
	}
	api := http.NewServeMux()
	RegisterBackend(api, service, &fakeBackendOps{})
	response := httptest.NewRecorder()
	api.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/topics", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("API status=%d", response.Code)
	}
}

func TestStoryPilotIsSeparateLocalizedPanel(t *testing.T) {
	mux := adminMux(t, adminTestService())
	for locale, label := range map[string]string{"ru": "Работа пилота", "sr-Latn": "Rad pilota"} {
		r := httptest.NewRequest(http.MethodGet, "/admin/topics?locale="+locale, nil)
		r.Header.Set("Authorization", adminBasicHeader())
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("unexpected status %d", w.Code)
		}
		archive := map[string]string{"ru": "Архив · 3 месяца", "sr-Latn": "Arhiva · 3 meseca"}[locale]
		library := map[string]string{"ru": "Библиотека", "sr-Latn": "Biblioteka"}[locale]
		for _, marker := range []string{label, `src="/static/js/main.js?locale=` + locale + `"`, library, `href="#library"`, `id="library-date"`, archive, `href="#archive"`, `id="archive-progress" hidden`, `href="#pilot"`, `href="#current"`, `id="topics-current" hidden`, `id="topics-pilot" hidden`, `id="archive-routes"`, `href="/admin/topics#editions"`, `href="/admin/topics#ratings"`, `href="/admin/related-feedback"`, `id="pilot-groups"`, `<details class="pilot-operations">`, `id="pilot-query"`, `id="pilot-detail"`, `id="topics-detail"`} {
			if strings.Count(w.Body.String(), marker) != 1 {
				t.Errorf("missing or duplicated %s for %s", marker, locale)
			}
		}
	}
}

func TestTopicsAssetURLsFollowBundleChanges(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"js", "css"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	render := func(version string) []string {
		t.Helper()
		for _, asset := range []string{"js/main.js", "js/admin-topics.js", "css/admin.css"} {
			if err := os.WriteFile(filepath.Join(root, asset), []byte(version+asset), 0600); err != nil {
				t.Fatal(err)
			}
		}
		mux := http.NewServeMux()
		RegisterAdmin(mux, adminTestService(), New(Config{TemplatesDir: "../../templates", StaticDir: root}))
		r := httptest.NewRequest(http.MethodGet, "/admin/topics", nil)
		r.Header.Set("Authorization", adminBasicHeader())
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		main := regexp.MustCompile(`src="/static/js/main.js\?v=[a-f0-9]{16}&amp;locale=ru"`).FindString(w.Body.String())
		if main == "" {
			t.Fatal("missing version or locale for global script")
		}
		urls := []string{main}
		for _, prefix := range []string{`src="/static/js/admin-topics.js?v=`, `href="/static/css/admin.css?v=`} {
			url := regexp.MustCompile(regexp.QuoteMeta(prefix) + `[a-f0-9]{16}"`).FindString(w.Body.String())
			if url == "" {
				t.Fatalf("missing version for %s", prefix)
			}
			urls = append(urls, url)
		}
		return urls
	}
	a, b, c := render("one"), render("one"), render("two")
	for i := range a {
		if a[i] != b[i] || a[i] == c[i] {
			t.Fatal("asset URL must follow its contents")
		}
	}
}

func TestAdminSmoothScrollLeavesStoryRoutesToBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(`
const ready = [];
let scrolled = 0;
const links = ['#library', '#library/25?as_of=2026-01-31', '#archive', '#current', '#section'].map(hash => ({
  hash, getAttribute() { return hash }, addEventListener(_, fn) { this.click = fn }
}));
global.window = { addEventListener() {} };
global.document = {
  addEventListener(type, fn) { if (type === 'DOMContentLoaded') ready.push(fn) },
  querySelectorAll(query) { return query === 'a[href^="#"]' ? links : [] },
  querySelector() { return null },
  getElementById(id) { return id === 'section' ? { scrollIntoView() { scrolled++ } } : null },
  createElement() { return {} }, body: { appendChild() {} }, head: { appendChild() {} }
};
require('../../../web/static/js/main.js');
ready.forEach(fn => fn());
for (const link of links) {
  let prevented = false;
  link.click({ preventDefault() { prevented = true } });
  if (prevented !== (link.hash === '#section')) throw Error(link.hash);
}
if (scrolled !== 1) throw Error('scroll target');
`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("global script hash navigation: %v: %s", err, out)
	}
}
