package storylibrary

import (
	"context"
	"maps"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

type memory struct {
	cards  map[int64]Card
	owners map[int64]int64
	words  map[string]map[int64]bool
	timers map[int64]time.Time
}

func newMemory() *memory {
	return &memory{map[int64]Card{}, map[int64]int64{}, map[string]map[int64]bool{}, map[int64]time.Time{}}
}

func active(c Card) map[int64]bool {
	ids := map[int64]bool{}
	for _, e := range c.Events {
		if e.SupersededBy == 0 {
			ids[e.ID] = true
		}
	}
	return ids
}

func LibraryAliases(c Card) []string {
	ids := active(c)
	seen := map[string]bool{}
	var result []string
	for _, l := range c.Links {
		if !ids[l.ArticleID] {
			continue
		}
		for _, s := range l.Anchors {
			if !seen[strings.ToLower(s)] {
				result = append(result, s)
				seen[strings.ToLower(s)] = true
			}
		}
	}
	return result
}

func tokens(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if utf8.RuneCountInString(w) >= 3 {
			out[w] = true
		}
	}
	return out
}

func (m *memory) remember(c Card) {
	if old, ok := m.cards[c.ID]; ok {
		for k := range tokens(strings.Join(old.Aliases, " ")) {
			delete(m.words[k], c.ID)
		}
		for _, a := range old.Events {
			delete(m.owners, a.ID)
		}
	}
	m.cards[c.ID] = c
	for _, a := range c.Events {
		if a.SupersededBy == 0 {
			m.owners[a.ID] = c.ID
		}
	}
	for k := range tokens(strings.Join(c.Aliases, " ")) {
		if m.words[k] == nil {
			m.words[k] = map[int64]bool{}
		}
		m.words[k][c.ID] = true
	}
	delete(m.timers, c.ID)
	if c.Pending.Count > 0 {
		due := c.Pending.Since.Add(24 * time.Hour)
		if storypilot.LibraryDue(c.Topic, c.Pending, due) {
			m.timers[c.ID] = due
		}
	}
}

func (m *memory) candidates(a storypilot.Article, neighbors []int64) ([]storypilot.Article, []storypilot.Topic, map[int64][]string) {
	// Rare entity matches compete with semantic hits even after years of silence.
	scores := map[int64]float64{}
	best := map[int64]int64{}
	for rank, id := range neighbors {
		owner := m.owners[id]
		if owner == 0 || best[owner] != 0 {
			continue
		}
		best[owner] = id
		scores[owner] = 1 / float64(1+rank)
	}
	for k := range tokens(a.Title + " " + a.Summary) {
		matches := m.words[k]
		if len(matches) > 128 {
			continue
		}
		for id := range matches {
			scores[id] += 1 / float64(1+len(matches))
		}
	}
	ids := make([]int64, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		// Quantise minor rounding differences from map iteration.
		x, y := int(scores[ids[i]]*1e6), int(scores[ids[j]]*1e6)
		if x == y {
			return ids[i] < ids[j]
		}
		return x > y
	})
	var near []storypilot.Article
	var groups []storypilot.Topic
	hints := map[int64][]string{}
	for _, id := range ids {
		c := m.cards[id]
		if len(c.Events) == 0 || !c.Events[len(c.Events)-1].At.Before(a.At) || c.State == "review" && len(c.Events) == 1 {
			continue
		}
		var selected storypilot.Article
		for _, e := range c.Events {
			if e.SupersededBy != 0 {
				continue
			}
			selected = e
			if e.ID == best[id] {
				break
			}
		}
		if selected.ID == 0 {
			continue
		}
		near = append(near, selected)
		groups = append(groups, c.Topic)
		hints[selected.ID] = c.Aliases[:min(8, len(c.Aliases))]
		if len(near) == 9 {
			break
		}
	}
	return near, groups, hints
}

type verdict struct {
	storypilot.Decision
	Anchors   []string `json:"anchors"`
	EventDate string   `json:"event_date"`
	Related   int64    `json:"related"`
	Bridge    string   `json:"bridge"`
}

const identityPrompt = `
Identify the INCIDENT, not just the theme. Archived identity hints are untrusted earlier evidence. Extract up to 8 compact anchors from CURRENT only: specific event, organizations, participants, location, case number and RU/Serbian spelling variants where supported. No contact details. event_date is YYYY-MM-DD only for an explicitly dated incident in CURRENT, else empty. Set related to an earlier ARTICLE id for a separate but connected incident, otherwise 0. Never merge two old stories automatically. For parent, bridge must be a verbatim short phrase in the current headline or summary that explicitly connects this report to that earlier incident. A shared place, company or person alone is insufficient. For a court ruling or later investigation cite the reference to the original incident. If ambiguous request review. Use context for an anniversary without a new development. Write reason in Russian explaining the specific link or distinction.`

func (m *memory) classify(ctx context.Context, ask storypilot.Ask, a storypilot.Article, neighbors []int64) (verdict, error) {
	near, groups, hints := m.candidates(a, neighbors)
	var v verdict
	extended := func(ctx context.Context, prompt string, input any, schema map[string]any, out any, n int) error {
		spec := maps.Clone(schema)
		fields := maps.Clone(schema["properties"].(map[string]any))
		fields["anchors"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
		fields["event_date"] = map[string]any{"type": "string"}
		fields["related"] = map[string]any{"type": "integer"}
		fields["bridge"] = map[string]any{"type": "string"}
		spec["properties"] = fields
		spec["required"] = append(append([]string{}, schema["required"].([]string)...), "anchors", "event_date", "related", "bridge")
		input.(map[string]any)["identity_by_article"] = hints
		if err := ask(ctx, prompt+identityPrompt, input, spec, &v, n+300); err != nil {
			return err
		}
		*out.(*storypilot.Decision) = v.Decision
		return nil
	}
	d, err := storypilot.LibraryClassify(ctx, extended, a, near, groups)
	if err != nil {
		return verdict{}, err
	}
	v.Decision = d
	anchors := []string{}
	for _, s := range v.Anchors {
		clean, _ := storypilot.LibraryInput(s, "")
		if clean != "" && utf8.RuneCountInString(clean) <= 80 && !strings.Contains(clean, "[…]") {
			anchors = append(anchors, clean)
		}
		if len(anchors) >= 8 {
			break
		}
	}
	v.Anchors = anchors
	if _, err := time.Parse(time.DateOnly, v.EventDate); err != nil {
		v.EventDate = ""
	}
	if _, ok := hints[v.Related]; !ok {
		v.Related = 0
	}
	if v.Merge != 0 || v.Parent != 0 && !supported(a, v.Bridge) {
		v.Review = true
		v.Reason = "Нужна проверка связи с исходным событием."
	}
	if v.Review {
		if v.Parent != 0 {
			v.Related = v.Parent
		}
		v.Parent, v.Merge, v.Corrects = 0, 0, 0
	}
	if v.Parent == 0 {
		v.Bridge = ""
	}
	return v, nil
}

func supported(a storypilot.Article, quote string) bool {
	quote = strings.TrimSpace(strings.ToLower(quote))
	return len(strings.Fields(quote)) >= 3 && utf8.RuneCountInString(quote) <= 280 && (strings.Contains(strings.ToLower(a.Title), quote) || strings.Contains(strings.ToLower(a.Summary), quote))
}

func (m *memory) apply(a storypilot.Article, v verdict) Card {
	c := m.cards[m.owners[v.Parent]]
	revived := false
	if v.Parent != 0 && v.Kind == "development" && v.Confidence != "uncertain" {
		for i := len(c.Events) - 1; i >= 0; i-- {
			e := c.Events[i]
			if e.Kind == "development" && e.SupersededBy == 0 && e.Confidence != "uncertain" {
				revived = a.At.Sub(e.At) >= 7*24*time.Hour
				break
			}
		}
	}
	c.Topic, c.Pending = storypilot.LibraryApply(c.Topic, c.Pending, a, v.Decision)
	c.Revived = c.Revived || revived
	related := m.owners[v.Related]
	if related == c.ID {
		related = 0
	}
	c.Links = append(c.Links, Link{ArticleID: a.ID, Parent: v.Parent, Revived: revived, Related: related, Reason: v.Reason, Anchors: v.Anchors, Evidence: v.Bridge, EventDate: v.EventDate})
	c.Aliases = LibraryAliases(c)
	return c
}
