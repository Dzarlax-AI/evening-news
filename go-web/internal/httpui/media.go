package httpui

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
)

var mediaNameRE = regexp.MustCompile(`^([0-9a-f]{64})\.(jpg|png|webp|gif)$`)

// mediaReadTimeout bounds the database read; a timeout uses the 503 path.
const mediaReadTimeout = 5 * time.Second

var mediaExtensionType = map[string]string{"jpg": "image/jpeg", "png": "image/png", "webp": "image/webp", "gif": "image/gif"}

// media serves immutable copies of expiring source images. The name is the
// SHA-256 of the bytes, so responses can be cached forever by browsers and CDN.
func (h *Handler) media(w http.ResponseWriter, r *http.Request) {
	match := mediaNameRE.FindStringSubmatch(r.PathValue("name"))
	reader, ok := h.cfg.Reader.(repositories.MediaAssetReader)
	if match == nil || !ok {
		http.NotFound(w, r)
		return
	}
	etag := `"` + match[1] + `"`
	ctx, cancel := context.WithTimeout(r.Context(), mediaReadTimeout)
	defer cancel()
	asset, found, err := reader.MediaAsset(ctx, match[1])
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Media is temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if !found || asset.ContentType != mediaExtensionType[match[2]] {
		w.Header().Set("Cache-Control", "public, max-age=300")
		http.NotFound(w, r)
		return
	}
	header := w.Header()
	header.Set("Cache-Control", "public, max-age=31536000, immutable")
	header.Set("ETag", etag)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	header.Set("Cross-Origin-Resource-Policy", "cross-origin")
	if etagMatches(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Type", asset.ContentType)
	header.Set("Content-Length", strconv.Itoa(len(asset.Bytes)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(asset.Bytes)
	}
}

// etagMatches applies the weak comparison of RFC 9110 §13.1.2: "*" matches
// any current representation, and each list member is compared without W/.
func etagMatches(values []string, etag string) bool {
	for _, value := range values {
		for _, tag := range strings.Split(value, ",") {
			tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
			if tag == "*" || tag == etag {
				return true
			}
		}
	}
	return false
}
