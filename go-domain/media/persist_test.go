package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
)

func pngFixture(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: shade, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func cdnPersister(responses map[string]func() *http.Response) (*Persister, *[]string) {
	var seen []string
	p := NewPersister("https://news.example.test", nil)
	p.HTTP = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r.URL.String())
		if fn, ok := responses[r.URL.String()]; ok {
			return fn(), nil
		}
		return nil, errors.New("unexpected request " + r.URL.String())
	})}
	return p, &seen
}

func ok(body []byte) func() *http.Response {
	return func() *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/octet-stream"}}, Body: io.NopCloser(bytes.NewReader(body))}
	}
}

func status(code int) func() *http.Response {
	return func() *http.Response {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("gone"))}
	}
}

func TestTelegramCDNURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://cdn4.telesco.pe/file/abc.jpg":       true,
		"https://CDN1.telesco.pe/file/abc":           true,
		"http://cdn4.telesco.pe/file/abc.jpg":        false,
		"https://cdn4.telesco.pe.evil.test/file/abc": false,
		"https://evil.test/cdn4.telesco.pe/file/abc": false,
		"https://cdn4.telesco.pe:8443/file/abc":      false,
		"https://u@cdn4.telesco.pe/file/abc":         false,
		"https://cdn4.telesco.pe/other/abc":          false,
		"https://telesco.pe/file/abc":                false,
	} {
		if got := TelegramCDNURL(raw); got != want {
			t.Errorf("%s = %v", raw, got)
		}
	}
}

func TestPublicBase(t *testing.T) {
	for raw, want := range map[string]string{
		"https://news.example.test/":  "https://news.example.test",
		"http://localhost:8000":       "http://localhost:8000",
		"http://127.0.0.1:8000":       "http://127.0.0.1:8000",
		"http://news.example.test":    "",
		"https://news.example.test/x": "",
		"":                            "",
		"ftp://news.example.test":     "",
	} {
		got, ok := PublicBase(raw)
		if got != want || ok != (want != "") {
			t.Errorf("%q = %q %v", raw, got, ok)
		}
	}
}

func TestDownloadRewritesImagesAndKeepsOtherMedia(t *testing.T) {
	first, second := pngFixture(t, 10), pngFixture(t, 20)
	p, seen := cdnPersister(map[string]func() *http.Response{
		"https://cdn4.telesco.pe/file/a.jpg": ok(first),
		"https://cdn5.telesco.pe/file/b.jpg": ok(second),
	})
	media := []map[string]any{
		{"type": "image", "url": "https://cdn4.telesco.pe/file/a.jpg", "thumbnail": "https://cdn4.telesco.pe/file/a.jpg"},
		{"type": "video", "url": "https://cdn4.telesco.pe/file/v.mp4", "thumbnail": "https://cdn5.telesco.pe/file/b.jpg"},
		{"type": "image", "url": "https://example.test/keep.jpg"},
	}
	plan, gone, err := p.download(context.Background(), "https://news.example.test", "https://cdn4.telesco.pe/file/a.jpg", media)
	if err != nil || gone {
		t.Fatalf("download: %v %v", err, gone)
	}
	if len(*seen) != 2 {
		t.Fatalf("duplicate URL fetched again: %v", *seen)
	}
	if len(plan.assets) != 2 || plan.remaining != 0 {
		t.Fatalf("plan = %+v", plan)
	}
	if !strings.HasPrefix(plan.imageURL, "https://news.example.test/media/") || !strings.HasSuffix(plan.imageURL, ".png") {
		t.Fatalf("cover = %s", plan.imageURL)
	}
	if plan.media[0]["url"] != plan.imageURL || plan.media[0]["thumbnail"] != plan.imageURL || plan.media[0]["origin_url"] != "https://cdn4.telesco.pe/file/a.jpg" {
		t.Fatalf("image entry = %#v", plan.media[0])
	}
	if plan.media[1]["url"] != "https://cdn4.telesco.pe/file/v.mp4" || !strings.Contains(plan.media[1]["thumbnail"].(string), "/media/") || plan.media[1]["origin_url"] != nil {
		t.Fatalf("video entry = %#v", plan.media[1])
	}
	if plan.media[2]["url"] != "https://example.test/keep.jpg" {
		t.Fatalf("foreign entry changed: %#v", plan.media[2])
	}
	if media[0]["url"] != "https://cdn4.telesco.pe/file/a.jpg" {
		t.Fatal("input media mutated")
	}
}

func TestDownloadClassifiesFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		resp      func() *http.Response
		gone, err bool
	}{
		"expired":     {status(404), true, false},
		"forbidden":   {status(403), true, false},
		"server":      {status(502), false, true},
		"redirect":    {status(302), false, true},
		"not image":   {ok([]byte("<html>not an image</html>")), false, true},
		"empty":       {ok(nil), false, true},
		"too large":   {ok(bytes.Repeat([]byte{0xff, 0xd8, 0xff}, 400)), false, true},
		"valid image": {ok(pngFixture(t, 1)), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := cdnPersister(map[string]func() *http.Response{"https://cdn4.telesco.pe/file/a.jpg": tc.resp})
			p.MaxImageBytes = 1000
			plan, gone, err := p.download(context.Background(), "https://news.example.test", "https://cdn4.telesco.pe/file/a.jpg", nil)
			if gone != tc.gone || (err != nil) != tc.err {
				t.Fatalf("gone=%v err=%v", gone, err)
			}
			if !tc.gone && !tc.err && plan.remaining != 0 {
				t.Fatalf("plan = %+v", plan)
			}
			if (tc.gone || tc.err) && (plan.remaining != 1 || plan.imageURL != "https://cdn4.telesco.pe/file/a.jpg") {
				t.Fatalf("failed link rewritten: %+v", plan)
			}
		})
	}
}

func TestDownloadBoundsImagesPerArticle(t *testing.T) {
	responses := map[string]func() *http.Response{}
	var media []map[string]any
	for i := 0; i < 4; i++ {
		u := "https://cdn4.telesco.pe/file/" + string(rune('a'+i)) + ".jpg"
		responses[u] = ok(pngFixture(t, uint8(i)))
		media = append(media, map[string]any{"type": "image", "url": u})
	}
	p, seen := cdnPersister(responses)
	p.MaxPerArticle = 2
	plan, _, err := p.download(context.Background(), "https://news.example.test", "", media)
	if err != nil || len(*seen) != 2 || plan.remaining != 2 {
		t.Fatalf("err=%v seen=%v plan=%+v", err, *seen, plan)
	}
}

func TestRefreshRecoversExpiredLinkFromPostPage(t *testing.T) {
	fresh := pngFixture(t, 99)
	page := `<div class="tgme_widget_message" data-post="fixture/42"><a class="tgme_widget_message_photo_wrap" style="background-image:url('https://cdn4.telesco.pe/file/fresh.jpg')"></a></div>`
	pages := New()
	pages.HTTP = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://t.me/s/fixture/42" {
			return nil, errors.New("unexpected page " + r.URL.String())
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(page))}, nil
	})}
	p, _ := cdnPersister(map[string]func() *http.Response{
		"https://cdn4.telesco.pe/file/stale.jpg": status(404),
		"https://cdn4.telesco.pe/file/fresh.jpg": ok(fresh),
	})
	p.Pages = pages
	// The article URL is an external link; the permalink comes from context.
	c := candidate{articleURL: "https://example.test/story", sourceURL: "https://t.me/s/fixture", telegramURL: "https://t.me/fixture/42", imageURL: "https://cdn4.telesco.pe/file/stale.jpg"}
	files, found, err := p.refreshed(context.Background(), c)
	if err != nil || !found || firstImage(files) != "https://cdn4.telesco.pe/file/fresh.jpg" {
		t.Fatalf("refresh: %v %v %#v", err, found, files)
	}
	old := []map[string]any{
		{"type": "image", "url": "https://example.test/keep.jpg"},
		{"type": "image", "url": "https://cdn4.telesco.pe/file/stale.jpg"},
	}
	merged := mergeFresh(old, files)
	if len(merged) != 2 || merged[0]["url"] != "https://example.test/keep.jpg" || merged[1]["url"] != "https://cdn4.telesco.pe/file/fresh.jpg" {
		t.Fatalf("merged = %#v", merged)
	}
	plan, gone, err := p.download(context.Background(), "https://news.example.test", firstImage(files), merged)
	if err != nil || gone || plan.remaining != 0 || !strings.Contains(plan.imageURL, "/media/") {
		t.Fatalf("download after refresh: %v %v %+v", err, gone, plan)
	}

	if _, found, _ = p.refreshed(context.Background(), candidate{articleURL: "https://example.test/story", sourceURL: "https://t.me/s/fixture"}); found {
		t.Fatal("unaddressable post reported as found")
	}
}

func pagesReturning(status int, body string) *Service {
	pages := New()
	pages.HTTP = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	return pages
}

func TestRefreshSeparatesTemporaryPageFailures(t *testing.T) {
	c := candidate{articleURL: "https://t.me/fixture/42", sourceURL: "https://t.me/s/fixture"}
	for status, want := range map[int]string{429: "retry", 502: "retry", 503: "retry", 404: "missing", 410: "missing", 302: "missing"} {
		p := NewPersister("https://news.example.test", pagesReturning(status, ""))
		_, found, err := p.refreshed(context.Background(), c)
		got := "missing"
		if err != nil {
			got = "retry"
		}
		if found || got != want {
			t.Errorf("status %d: found=%v outcome=%s", status, found, got)
		}
	}
}

func TestDownloadDropsRefreshedDuplicateOfPersistedImage(t *testing.T) {
	same := pngFixture(t, 7)
	p, _ := cdnPersister(map[string]func() *http.Response{"https://cdn4.telesco.pe/file/fresh-a.jpg": ok(same), "https://cdn4.telesco.pe/file/fresh-b.jpg": ok(pngFixture(t, 8))})
	first, _, err := p.download(context.Background(), "https://news.example.test", "", []map[string]any{{"type": "image", "url": "https://cdn4.telesco.pe/file/fresh-a.jpg"}})
	if err != nil {
		t.Fatal(err)
	}
	durable := first.media[0]["url"].(string)
	// An earlier attempt persisted A; B expired. The refreshed post lists A and B again.
	old := []map[string]any{{"type": "image", "url": durable, "origin_url": "https://cdn4.telesco.pe/file/old-a.jpg"}, {"type": "image", "url": "https://cdn4.telesco.pe/file/old-b.jpg"}}
	fresh := []map[string]any{{"type": "image", "url": "https://cdn4.telesco.pe/file/fresh-a.jpg"}, {"type": "image", "url": "https://cdn4.telesco.pe/file/fresh-b.jpg"}}
	plan, gone, err := p.download(context.Background(), "https://news.example.test", durable, mergeFresh(old, fresh))
	if err != nil || gone || plan.remaining != 0 {
		t.Fatalf("download: %v %v %+v", err, gone, plan)
	}
	if len(plan.media) != 2 || plan.media[0]["url"] != durable || plan.media[1]["url"] == durable {
		t.Fatalf("duplicate durable image kept: %#v", plan.media)
	}
}

func TestPartialDownloadKeepsSuccessfulImages(t *testing.T) {
	p, _ := cdnPersister(map[string]func() *http.Response{
		"https://cdn4.telesco.pe/file/a.jpg": ok(pngFixture(t, 3)),
		"https://cdn4.telesco.pe/file/b.jpg": status(502),
	})
	plan, gone, err := p.download(context.Background(), "https://news.example.test", "https://cdn4.telesco.pe/file/a.jpg", []map[string]any{{"type": "image", "url": "https://cdn4.telesco.pe/file/a.jpg"}, {"type": "image", "url": "https://cdn4.telesco.pe/file/b.jpg"}})
	if err == nil || gone || plan == nil || !plan.changed || len(plan.assets) != 1 || plan.remaining != 1 || !strings.Contains(plan.imageURL, "/media/") {
		t.Fatalf("partial plan lost: err=%v gone=%v plan=%+v", err, gone, plan)
	}
}
