// Render the actual localized admin base and page for browser fixtures.
package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"

	"github.com/Dzarlax-AI/evening-news/go-web/internal/httpui"
)

func main() {
	page, locale := os.Args[1], os.Args[2]
	w := httptest.NewRecorder()
	if page == "main.js" || page == "onboarding.js" {
		mux := http.NewServeMux()
		httpui.New(httpui.Config{}).Register(mux)
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/static/js/"+page+"?locale="+locale, nil))
		if w.Code != http.StatusOK {
			panic(w.Code)
		}
		if _, err := w.Body.WriteTo(os.Stdout); err != nil {
			panic(err)
		}
		return
	}
	r := httptest.NewRequest("GET", "/admin/"+page+"?locale="+locale, nil)
	err := httpui.New(httpui.Config{}).RenderTemplate(w, r, "admin/"+page+".html", map[string]any{
		"Title": page, "Managed": len(os.Args) < 4 || os.Args[3] != "manual",
		"ActiveMenu": strings.ReplaceAll(page, "_", "-"),
	})
	if err != nil {
		panic(err)
	}
	if _, err := w.Body.WriteTo(os.Stdout); err != nil {
		panic(err)
	}
}
