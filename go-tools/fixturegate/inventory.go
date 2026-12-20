package fixturegate

import (
	"errors"
	"strings"
)

type imageCheck struct{ target, command, user, entrypoint string }

var checks = []imageCheck{
	{"web", `test -x /news-web && test -s /app/go-web/contracts/openapi.json && test -d /app/go-web/templates && test -d /app/web/static && test ! -e /news-background && test ! -e /usr/local/bin/news-domain && test ! -e /usr/local/bin/news-migrate && test ! -e /usr/local/bin/news-editorial && test ! -e /usr/local/bin/news-ai-runtime && test ! -e /usr/local/bin/news-article-analysis && ! command -v python >/dev/null 2>&1 && ! command -v python3 >/dev/null 2>&1 && ! command -v pip >/dev/null 2>&1 && ! command -v go >/dev/null 2>&1`, "65532:65532", `["/news-web"]`},
	{"background", `test -x /news-background && test -s /usr/share/zoneinfo/Europe/Belgrade && test ! -e /news-web && test ! -d /app && test ! -e /usr/local/bin/news-domain && test ! -e /usr/local/bin/news-migrate && test ! -e /usr/local/bin/news-editorial && test ! -e /usr/local/bin/news-ai-runtime && test ! -e /usr/local/bin/news-article-analysis && ! command -v python >/dev/null 2>&1 && ! command -v python3 >/dev/null 2>&1 && ! command -v pip >/dev/null 2>&1 && ! command -v go >/dev/null 2>&1`, "65532:65532", `["/news-background"]`},
	{"executor", `test -x /usr/local/bin/news-domain && test -x /usr/local/bin/news-migrate && command -v pg_dump >/dev/null && command -v psql >/dev/null && test -x /usr/libexec/postgresql17/pg_dump && test -x /usr/libexec/postgresql18/pg_dump && test -x /usr/libexec/postgresql17/psql && test -x /usr/libexec/postgresql18/psql && test ! -d /app/news_aggregator && test ! -e /usr/local/bin/news-editorial && test ! -e /usr/local/bin/news-ai-runtime && test ! -e /usr/local/bin/news-article-analysis && test ! -d /app/scripts && test ! -d /app/web && test ! -e /news-web && test ! -e /news-background && ! command -v python >/dev/null 2>&1 && ! command -v python3 >/dev/null 2>&1 && ! command -v pip >/dev/null 2>&1 && ! command -v go >/dev/null 2>&1`, "10001:10001", `["/usr/local/bin/news-domain"]`},
}

// CheckInventory checks the exact images captured for this acceptance run.
func CheckInventory(images map[string]Image, run Runner) error {
	for _, c := range checks {
		id := images[c.target].ID
		if !imageID.MatchString(id) {
			return errors.New(c.target + "_image_id_invalid")
		}
		inspected, err := run("image", "inspect", "--format", "{{.Config.User}} {{json .Config.Entrypoint}}", id)
		if err != nil || strings.TrimSpace(inspected) != c.user+" "+c.entrypoint {
			return errors.New(c.target + "_identity_failed")
		}
		if _, err := run("run", "--rm", "--pull", "never", "--network", "none", "--read-only", "--entrypoint", "/bin/sh", id, "-ec", c.command); err != nil {
			return errors.New(c.target + "_inventory_failed")
		}
	}
	return nil
}
