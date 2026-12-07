package httpui

import (
	"net/http"
	"regexp"
	"strconv"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/repositories"
)

var mediaNameRE = regexp.MustCompile(`^([0-9a-f]{64})\.(jpg|png|webp|gif)$`)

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
	asset, found, err := reader.MediaAsset(r.Context(), match[1])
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
	if r.Header.Get("If-None-Match") == etag {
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
