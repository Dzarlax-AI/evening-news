package storyrouting

import (
	"errors"
	"math"
	"sort"
	"strings"
)

// Builder processes one ordered stream. Keep one owner per instance.
type Builder struct {
	idx       index
	ids       []int64
	positions map[int64]int
}
type Assignment struct {
	ArticleID, StoryID, EventID int64
	Seq                         int
	Reason                      string
	Approx                      bool
}

func NewBuilder() *Builder {
	return &Builder{idx: index{profiles: map[int]*profile{}, post: map[string][]int{}}, positions: map[int64]int{}}
}

func (b *Builder) prepare(d Document) (entry, map[int]bool, error) {
	_, exists := b.positions[d.ID]
	if exists || d.ID <= 0 || d.Seq != len(b.ids)+1 || len(d.Vec) != 1536 {
		return entry{}, nil, errors.New("invalid document or sequence")
	}
	var norm float64
	for _, v := range d.Vec {
		norm += float64(v * v)
	}
	if !(norm > 0) || math.IsInf(norm, 0) {
		return entry{}, nil, errors.New("invalid embedding")
	}
	blocked := map[int]bool{}
	for _, id := range d.Forbidden {
		j, ok := b.positions[id]
		if !ok {
			return entry{}, nil, errors.New("unknown conflict endpoint")
		}
		blocked[b.idx.all[j].root] = true
	}
	d.Vec = append([]float32(nil), d.Vec...)
	return encode(d), blocked, nil
}
func (b *Builder) commit(d Document, q entry, root, event int) {
	i := len(b.ids)
	b.idx.add(q, root)
	if event >= 0 {
		b.idx.all[i].event = event
	}
	b.positions[d.ID] = i
	b.ids = append(b.ids, d.ID)
}

// Restore reconstructs the prefix from immutable, previously checked assignments.
func (b *Builder) Restore(d Document, a Assignment) error {
	q, blocked, err := b.prepare(d)
	if err != nil {
		return err
	}
	if d.Seq != a.Seq || d.ID != a.ArticleID || a.Approx != d.Approx {
		return errors.New("unaligned assignment")
	}
	root, event := -1, -1
	if a.StoryID != d.ID {
		j, ok := b.positions[a.StoryID]
		if !ok || b.idx.all[j].root != j || blocked[j] {
			return errors.New("invalid story root")
		}
		root = j
	}
	if a.EventID != d.ID {
		j, ok := b.positions[a.EventID]
		if !ok || b.idx.all[j].root != root || b.idx.all[j].event != j {
			return errors.New("invalid event root")
		}
		event = j
	}
	// A restored explicit event root takes precedence over a fresh similarity match.
	if event < 0 {
		event = len(b.ids)
	}
	b.commit(d, q, root, event)
	return nil
}

// Append chooses a story from earlier witnesses, then places the event within that story.
func (b *Builder) Append(d Document) (Assignment, error) {
	q, blocked, err := b.prepare(d)
	if err != nil {
		return Assignment{}, err
	}
	root, event, reason := -1, -1, "standalone"
	if len(b.ids) > 0 && q.title != "" && !q.excluded {
		r := b.idx.searchDepth(q, 30)
		root, event, reason = b.choose(q, selectFinal(r), blocked, d.Evidence)
	}
	b.commit(d, q, root, event)
	x := b.idx.all[len(b.ids)-1]
	if x.event != len(b.ids)-1 {
		reason = "same_event"
	}
	return Assignment{d.ID, b.ids[x.root], b.ids[x.event], d.Seq, reason, d.Approx}, nil
}

// Select a limited number of witnesses without assigning the story.
func selectFinal(r result) []int {
	wide, c := r.Origin, r.compact
	k := len(wide)
	out := []int{}
	seen := map[int]bool{}
	add := func(j int, force bool) bool {
		e, ok := r.Event[j]
		if len(out) >= k || !ok || contains(out, j) {
			return false
		}
		if seen[e] && !force && !(contains(c, j) && contains(wide, j) && contains(r.Vector[:k], j)) {
			return false
		}
		seen[e] = true
		out = append(out, j)
		return true
	}
	parent := map[int]int{}
	for _, g := range r.Stories {
		for _, j := range r.Members[g] {
			parent[j] = g
		}
	}
	for n, j := range wide {
		if len(out) >= k-2 {
			break
		}
		if contains(r.Vector[:min(3, len(r.Vector))], j) && contains(r.Meta[:k], j) || contains(c, j) && (n < 2 || contains(r.Meta[:k], j) || contains(r.Vector[:k], j)) {
			add(j, false)
		}
	}
	leaders := r.Stories[:min(2, len(r.Stories))]
	for _, j := range c {
		if g := parent[j]; g != j && contains(leaders, g) && add(j, false) {
			break
		}
	}
	support := map[int]int{}
	for _, j := range r.Meta {
		if g, ok := parent[j]; ok && contains(r.Hybrid, j) {
			support[g]++
		}
	}
	groups := append([]int{}, r.Stories...)
	sort.SliceStable(groups, func(i, j int) bool { return support[groups[i]] > support[groups[j]] })
	for _, g := range groups {
		if support[g] < 2 {
			break
		}
		if len(r.Members[g]) > 1 && (contains(leaders, g) || support[g] >= 3) && (contains(out, g) || add(g, false)) {
			break
		}
	}
	for _, j := range wide {
		if !contains(c, j) && contains(r.Hybrid[:k], j) && add(j, false) {
			break
		}
	}
	for _, ids := range [][]int{c, wide, r.Meta, r.Hybrid} {
		for _, j := range ids {
			add(j, false)
		}
	}
	for _, g := range r.Stories {
		for _, j := range r.Members[g] {
			add(j, false)
		}
	}
	for _, j := range wide {
		add(j, true)
	}
	return out
}

func (b *Builder) choose(q entry, candidates []int, blocked map[int]bool, codes map[int64]string) (int, int, string) {
	type vote struct {
		strength, exact int
		reason          string
	}
	scores := map[int]vote{}
	for _, j := range candidates {
		x := b.idx.all[j]
		g := x.root
		if blocked[g] || x.excluded || distinctObjects(q.title, x.title) || distinctObjects(q.title, b.idx.all[g].title) {
			continue
		}
		s := scores[g]
		code := codes[b.ids[j]]
		if code == "X" || code == "R" {
			continue
		}
		cos := similarity(q, x)
		m, ratio := overlap(q, x)
		root := b.idx.all[g]
		anchors := 0
		for k, w := range q.terms {
			if w >= 3 && x.terms[k] >= 3 && len(b.idx.post[k]) <= max(12, len(b.ids)/120) {
				anchors++
			}
		}
		days := math.Abs(float64(q.day - x.day))
		head, originHead, identifier := 0, 0, false
		for k := range q.head {
			if x.head[k] {
				head++
			}
			if root.head[k] {
				originHead++
			}
			if q.identifiers[k] && (x.identifiers[k] || root.identifiers[k]) && len(b.idx.post[k]) <= max(16, len(b.ids)/45) {
				identifier = true
			}
		}
		strong := same(q, x) && (head >= 2 || x.title == q.title) && cos >= .80 && days <= 10
		if code == "K" || strong {
			if s.exact == 0 {
				s.exact = x.event + 1
			}
			s.strength += 6
			s.reason = "same_event"
		} else if code == "F" {
			s.strength += 5
			s.reason = "confirmed_update"
		} else {
			incident := incident9.FindString(root.title)
			switch {
			case incident != "" && days <= 4 && identifier && cos >= .40 && (strings.Contains(q.title, incident) || recovery10.MatchString(q.title) || cos >= .54):
				s.strength += 5
				s.reason = "incident_update"
				scores[g] = s
				continue
			case identifier && q.corporate && x.corporate && cos >= .55 && days <= 180 && (originHead >= 1 || similarity(q, root) >= .58):
				s.strength += 4
				s.reason = "corporate_update"
				scores[g] = s
				continue
			case identifier && days <= 90 && cos >= .61 && head >= 1 && originHead >= 1 && anchors > 0:
				s.strength += 4
				s.reason = "named_update"
				scores[g] = s
				continue
			}
			if days > 30 || cos < .54 || anchors == 0 || head == 0 || (originHead == 0 && similarity(q, root) < .68) {
				continue
			}
			// Require continued agreement with the origin to avoid transitive drift.
			if j != g && similarity(q, root) < .51 && !b.idx.hasEvidence(q, root, 0) {
				continue
			}

			if incident != "" && days <= 5 && (strings.Contains(q.title, incident) || recovery10.MatchString(q.title)) && cos >= .61 && m >= 2 {
				s.strength += 4
				s.reason = "incident_update"
			} else if (m >= 3 && ratio >= .31 && cos >= .68 && anchors >= 2) || (m >= 2 && cos >= .79 && anchors >= 1) {
				s.strength += 4
				s.reason = "shared_anchors"
			} else if m >= 2 && cos >= .65 && anchors >= 1 && days <= 10 {
				s.strength += 2
				s.reason = "corroborated"
			}
		}
		scores[g] = s
	}
	best, next, winner := 0, 0, -1
	for g, s := range scores {
		if s.strength > best {
			next, best, winner = best, s.strength, g
		} else {
			next = max(next, s.strength)
		}
	}
	if best < 4 {
		return -1, -1, "standalone"
	}
	if next > 0 && best-next < 2 {
		return -1, -1, "ambiguous"
	}
	s := scores[winner]
	return winner, s.exact - 1, s.reason
}
