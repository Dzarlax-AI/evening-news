package storypilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func renderArchive(t *testing.T, topics []Topic, q ArchiveQuery) archivePage {
	t.Helper()
	body, err := (archivePage{State: "running", Total: 5094}).render(topics, q)
	var p archivePage
	if err != nil || json.Unmarshal(body, &p) != nil || p.Topics == nil || p.Links == nil || p.Total != 5094 || p.LimitUSD != 20 {
		t.Fatalf("invalid archive page: %T", err)
	}
	return p
}

func TestArchiveGroupsAndSearch(t *testing.T) {
	a := []Topic{
		{ID: 1, State: "review", Versions: []Version{{Title: "Проверка"}}},
		{ID: 2, State: "candidate", Events: []Article{{ID: 5, Title: "Данные", Fact: "Обновлены", Summary: "private"}}},
		{ID: 3, State: "review", MergedInto: 4, Versions: []Version{{Title: "Первый выпуск"}}},
		{ID: 4, State: "active", Versions: []Version{{Title: "Предыдущая версия", Intro: "Ранние сведения", Status: "В пути"}, {Title: "Текущая версия"}}},
		{ID: 6, State: "candidate", Title: "Новый сюжет", Events: []Article{{ID: 6}, {ID: 7}}},
	}
	page := renderArchive(t, a, ArchiveQuery{})
	if page.Group != "ready" || !maps.Equal(page.Counts, map[string]int{"review": 1, "merged": 1, "ready": 1, "single": 1, "forming": 1}) || len(page.Topics) != 1 || page.Topics[0].ID != 4 || len(page.Links) != 1 || page.Links[0].ID != 3 {
		t.Fatal("incorrect groups, defaults or child link")
	}
	for query, group := range map[string]string{"ПРОВЕРКА": "review", "данные обНОвлены": "single", "  в Пути ": "ready", "первый": "merged", "новый сюжет": "forming", "#2": "single", "предыдущая версия ранние сведения": "ready"} {
		got := renderArchive(t, a, ArchiveQuery{Search: query})
		if got.Group != group || len(got.Topics) != 1 || len(got.Counts) != 5 || got.Counts[group] != 1 {
			t.Errorf("unexpected result for %q", query)
		}
	}
	empty := renderArchive(t, a[:2], ArchiveQuery{})
	if empty.Group != "ready" || len(empty.Topics) != 0 || empty.Counts["single"] != 1 {
		t.Fatal("empty ready group required without search")
	}
	if got := renderArchive(t, a[4:], ArchiveQuery{}); got.Group != "forming" {
		t.Fatal("expected automatic forming group")
	}
	if got := renderArchive(t, a, ArchiveQuery{Group: "single", Search: "проверка"}); got.Group != "single" || got.Counts["review"] != 1 || len(got.Topics) != 0 {
		t.Fatal("an explicit empty group must not fall back")
	}
	single := renderArchive(t, a, ArchiveQuery{Group: "single"})
	if single.Topics[0].Events[0].Summary != "" || a[1].Events[0].Summary != "private" {
		t.Fatal("summary leaked or input mutated")
	}
	jump := renderArchive(t, a, ArchiveQuery{Search: "not found", Group: "review", ID: 3, Offset: 25})
	if jump.Group != "merged" || jump.Counts["ready"] != 1 || len(jump.Links) != 1 || jump.Links[0].Title != "Текущая версия" || jump.Links[0].ID != 4 {
		t.Fatal("invalid parent jump")
	}
}

func TestArchivePageOrderAndBounds(t *testing.T) {
	// Sort stably by whichever is newer, the last event or the last edition.
	stories := make([]Topic, 28)
	for i := range stories {
		stories[i] = Topic{ID: int64(i + 1), Events: []Article{{At: time.Unix(int64(i/2+1), 0)}}, Versions: []Version{{}}}
	}
	stories[5].Versions[0].At = time.Unix(40, 0)
	first := renderArchive(t, stories, ArchiveQuery{Offset: 1 << 62})
	if first.Offset != 0 || len(first.Topics) != 25 || first.Topics[0].ID != 6 || first.Topics[1].ID != 27 || first.Topics[2].ID != 28 {
		t.Fatal("unexpected first page or tie order")
	}
	for _, q := range []ArchiveQuery{{Offset: 25}, {ID: 1, Search: "absent", Group: "single"}} {
		second := renderArchive(t, stories, q)
		if second.Offset != 25 || len(second.Topics) != 3 || second.Topics[1].ID != 1 || second.Counts["ready"] != 28 {
			t.Fatal("wrong target page")
		}
	}
	if _, err := (archivePage{}).render(stories, ArchiveQuery{ID: 999}); !errors.Is(err, ErrArchiveTopicNotFound) {
		t.Fatal("missing topic not reported")
	}
	stories[5].Title = strings.Repeat("x", archiveResponseLimit)
	if raw, err := (archivePage{}).render(stories, ArchiveQuery{}); err == nil || len(raw) != 0 {
		t.Fatal("oversized page accepted")
	}
}

func TestArchiveReportPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated loopback PostgreSQL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1" {
		t.Fatal("loopback required")
	}
	ctx := t.Context()
	schema := fmt.Sprintf("story_archive_report_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("unable to initialize test pool")
	}
	defer pool.Close()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("test fixture failed: %T", err)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer exec("DROP SCHEMA " + schema + " CASCADE")
	migration, err := os.ReadFile("../migration/sql/033.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(string(migration), "__SCHEMA_Q__", schema))
	report := func(want string) archivePage {
		t.Helper()
		data, err := ArchiveReport(ctx, pool, ArchiveQuery{})
		var p archivePage
		if err != nil || json.Unmarshal(data, &p) != nil || p.State != want || p.LimitUSD != 20 || p.Topics == nil || p.Links == nil || len(p.Counts) != 5 {
			t.Fatalf("invalid report for %s: %T", want, err)
		}
		return p
	}
	report("off")
	exec(`INSERT INTO story_archive(started_at,ends_at,total,approximate,processed,snapshot)
	VALUES (now()-interval '100 days',now()-interval '10 days',8,7,2,'{"topics":[{"id":1,"versions":[{"title":"Test"}]}]}')`)
	exec(`INSERT INTO story_archive_calls(operation,kind,nano) VALUES ('a','responses',100000000),('b','responses',50000000)`)
	p := report("running")
	if p.Total != 8 || p.Approximate != 7 || p.Processed != 2 || p.Calls != 2 || p.CostUSD != 0.15 || p.Through != nil || p.Counts["ready"] != 1 {
		t.Fatal("archive progress or spend mismatch")
	}
	exec("UPDATE story_archive SET reason='checkpoint', through_at=started_at")
	if p = report("paused"); p.Through == nil || p.Reason != "checkpoint" {
		t.Fatal("missing checkpoint details")
	}
	exec("UPDATE story_archive SET finished=true")
	report("finished")
	exec("UPDATE story_archive SET stopped=true")
	report("stopped")
}
