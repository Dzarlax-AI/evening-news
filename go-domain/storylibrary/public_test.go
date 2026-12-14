package storylibrary

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

func readerFixture() Card {
	return Card{Topic: storypilot.Topic{ID: 1592, State: "active", Reason: "private assessment", Title: "private draft",
		Events: []storypilot.Article{
			{ID: 1592, Kind: "development", Fact: "Первый факт", Summary: "private text"},
			{ID: 2605, Kind: "development", Fact: "Следующий факт", Title: "private draft"},
		},
		Versions: []storypilot.Version{{Title: "Платежи", Intro: "Условия <SEPA>", Status: "Изменения действуют", Keys: []int64{1592, 2605}, Reason: "private reasoning"}},
	}, Links: []Link{{ArticleID: 2605, Parent: 1592, Reason: "private link", Evidence: "private evidence"}}, Aliases: []string{"private alias"}}
}

func TestPublicEditionVisibility(t *testing.T) {
	end := time.Date(2026, 3, 30, 0, 0, 0, 0, time.UTC)
	for name, mutate := range map[string]func(*Card){
		"under review":                 func(c *Card) { c.State = "review" },
		"candidate":                    func(c *Card) { c.State = "candidate" },
		"merged":                       func(c *Card) { c.MergedInto = 8 },
		"changed receipt":              func(c *Card) { c.ReceiptChanged = true },
		"future event":                 func(c *Card) { c.Events[0].At = end },
		"future edition":               func(c *Card) { c.Versions[0].At = end },
		"superseded source":            func(c *Card) { c.Events[0].SupersededBy = 2605 },
		"invalid key":                  func(c *Card) { c.Versions[0].Keys = []int64{1} },
		"missing issue":                func(c *Card) { c.Versions[0].Issues = []storypilot.Issue{{Source: 555}} },
		"intro includes reason":        func(c *Card) { c.Versions[0].Intro += ". PRIVATE REASONING." },
		"status includes reason":       func(c *Card) { c.Versions[0].Status += ". private assessment." },
		"status includes private link": func(c *Card) { c.Versions[0].Status += ". private link." },
		"disputed linkage":             func(c *Card) { c.Events = append(c.Events, storypilot.Article{ID: 4836, Kind: "context"}) },
	} {
		t.Run(name, func(t *testing.T) {
			c := readerFixture()
			mutate(&c)
			if _, ok := readerStory(c, "2026-03-29", end); ok {
				t.Fatal("unsafe public story")
			}
		})
	}
}

func TestPublicEditionPostgres(t *testing.T) {
	pool := reportDB(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("fixture failed %T", err)
		}
	}
	read := func(date string) publicEdition {
		t.Helper()
		raw, err := PublicEdition(ctx, pool, date)
		if err != nil {
			t.Fatalf("edition failed %T: missing=%t", err, errors.Is(err, ErrMissing))
		}
		var edition publicEdition
		if json.Unmarshal(raw, &edition) != nil || edition.Version != "1" || edition.Items == nil || edition.Cards == nil || !strings.Contains(string(raw), `"links":[]`) {
			t.Fatal("invalid envelope")
		}
		for _, s := range []string{"private", "reason", "evidence", "disputed", "future", "summary", "aliases", "<SEPA>", "revision", "candidate", "prompt", "review", "processed", "confidence", "active"} {
			if strings.Contains(string(raw), s) {
				t.Errorf("unexpected public field or text: %s", s)
			}
		}
		return edition
	}
	missing := func(d string) {
		t.Helper()
		if _, err := PublicEdition(ctx, pool, d); !errors.Is(err, ErrMissing) {
			t.Fatal("missing date not rejected")
		}
	}
	missing("")
	exec(`INSERT INTO story_library_runs(started_at,ends_at,through_at,total,processed,approximate)
		VALUES ('2026-03-26','2026-04-20','2026-03-29 22:05Z',7,6,0)`)
	exec(`INSERT INTO story_library_items(run_id,seq,article_id,ready_at,approximate,title,summary) VALUES
		(1,1,7,'2026-03-27 10:00Z',false,'private','private'),
		(1,2,1592,'2026-03-28 10:00Z',false,'private','private'),
		(1,3,2605,'2026-03-28 22:59Z',false,'private','private'),
		(1,4,4836,'2026-03-28 23:00Z',false,'private','private'),
		(1,5,4837,'2026-03-29 21:59Z',false,'private','private'),
		(1,6,4838,'2026-03-29 22:00Z',false,'private','private'),
		(1,7,4839,'2026-03-29 22:06Z',false,'private','private')`)
	c := readerFixture()
	insert := func(at string) {
		c.Revision++
		exec(`INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) VALUES (1,$1,$2,$3,$4)`, c.ID, c.Revision, at, c)
	}
	insert("2026-03-28 22:59Z")
	c.Events = append(c.Events, storypilot.Article{ID: 4836, Kind: "development", Fact: "disputed"})
	c.Versions = append(c.Versions, storypilot.Version{Title: "disputed", Intro: "disputed", Status: "disputed", Keys: []int64{4836}})
	insert("2026-03-29 01:00Z")
	c = readerFixture()
	c.ID = 7
	insert("2026-03-29 01:00Z")
	c.State = "review"
	insert("2026-03-29 01:10Z")
	c.State = "active"
	c.Versions[0].Intro = "future"
	insert("2026-03-29 22:00Z")
	for _, d := range []string{"2026-03-30", "2026-03-26", "2026-02-31", "2026-03-28Z"} {
		missing(d)
	}
	p := read("")
	if p.Run != 1 || p.Day != "2026-03-29" || !slices.Equal(p.Days, []string{"2026-03-27", "2026-03-28", "2026-03-29"}) {
		t.Fatal("wrong completed days")
	}
	if len(p.Cards) != 1 || p.Cards[0].Day != p.Day || p.Cards[0].Title != "Платежи" || len(p.Cards[0].Events) != 2 {
		t.Fatal("unsafe reconstruction")
	}
	if len(p.Items) != 4 || p.Items[0].Number != 2 || p.Items[2].ID != 4836 || p.Items[2].Hour != "00:00" || p.Items[3].Hour != "23:59" {
		t.Fatal("wrong local day or historical references")
	}
	if p := read("2026-03-27"); len(p.Cards) != 0 || len(p.Items) != 1 || p.Items[0].ID != 7 {
		t.Fatal("future membership disclosed")
	}
	if p := read("2026-03-28"); len(p.Cards) != 1 || len(p.Items) != 2 {
		t.Fatal("wrong day")
	}
	exec(`UPDATE story_library_runs SET current_run=true WHERE id=1`)
	exec(`INSERT INTO story_library_runs(started_at,ends_at,through_at,total,processed,approximate)
		VALUES ('2026-03-26','2026-04-20','2026-04-05',1,1,0)`)
	if p := read(""); p.Run != 1 {
		t.Fatal("replacement superseded current")
	}
}
