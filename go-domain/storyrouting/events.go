package storyrouting

import (
	"math"
	"regexp"
	"strings"
)

// These diagnostics identify only prefix-visible candidates, not the final partition.
type stages struct {
	Two, Origin []int
	Stories     []int
	Members     map[int][]int
	Why         map[int]string
	Event       map[int]int
	Inserted    bool
}

var actions = regexp.MustCompile(`(?i)\b(?:announce|release|vote|buy|sell|launch|close|open)|(?:^|[^а-яёa-z])(объяв|представ|запуст|выпуст|подпис|приня|продл|отмен|задерж|осуд|откр|закр|приостан|возобнов|выигр|побед|погиб|эваку|взрыв|пострад|ранен|расслед|обруш|пожар|назнач|отстав|прибыл|планир|подтверд|опроверг|повыс|сниз|продаж|покуп|запрет|прокоммент|предлож|обратил|введ|заверш|подал|явк|постро)`)
var numbers = regexp.MustCompile(`[0-9]+([.,:][0-9]+)?`)

func actionOf(t string) string {
	a := actions.FindStringSubmatch(strings.ToLower(t))
	if a == nil {
		return ""
	}
	if a[1] != "" {
		return a[1]
	}
	return a[0]
}
func similarity(a, b entry) float64 {
	sum := 0.
	for k, x := range a.vec {
		sum += float64(x * b.vec[k])
	}
	return sum
}
func overlap(a, b entry) (int, float64) {
	x, y, m := 0, 0, 0
	for w, v := range a.terms {
		if v >= 3 {
			x++
			if b.terms[w] >= 3 {
				m++
			}
		}
	}
	for _, v := range b.terms {
		if v >= 3 {
			y++
		}
	}
	return m, float64(m) / math.Sqrt(float64(max(1, x*y)))
}
func same(a, b entry) bool {
	if a.date != "" && b.date != "" && a.date != b.date {
		return false
	}
	if a.action != "" && b.action != "" && a.action != b.action {
		return false
	}
	if strings.Join(numbers.FindAllString(a.title, -1), "/") != strings.Join(numbers.FindAllString(b.title, -1), "/") {
		return false
	}
	if a.title != "" && a.title == b.title {
		return true
	}
	if a.date == "" || b.date == "" {
		if math.Abs(float64(a.day-b.day)) > 4 {
			return false
		}
	}
	m, j := overlap(a, b)
	return m >= 3 && j >= .62 && similarity(a, b) >= .81
}
func (idx *index) eventFor(q entry, p *profile, i int) int {
	// Match only stable event anchors. A chain of partial matches cannot join events.
	for _, j := range p.members {
		if idx.all[j].event == j && same(q, idx.all[j]) {
			return j
		}
	}
	return i
}
func (idx *index) hasEvidence(q, x entry, cos float64) bool {
	if q.date != "" && x.date != "" && q.date != x.date {
		return false
	}
	strong := 0
	for w, v := range q.terms {
		if v >= 3 && x.terms[w] >= 3 && len(idx.post[w]) <= max(5, len(idx.all)/50) {
			strong++
		}
	}
	return strong >= 2 || strong >= 1 && cos >= .64
}
func (idx *index) withDepth(depth int, q entry, k int, cos, lex []float64, vp, lp, pp []int) stages {
	out := stages{Members: map[int][]int{}, Why: map[int]string{}, Event: map[int]int{}}
	if k == 0 {
		return out
	}
	n := len(idx.all)
	scores, rank := make([]float64, n), make([]float64, n)
	groups := []int{}
	// Stage one: score every existing profile by its best witness and its own terms.
	for j, x := range idx.all {
		if j == x.root {
			groups = append(groups, j)
		}
		scores[j] = rr(vp[j]) + .40*rr(lp[j]) + .55*cos[j]
		rank[x.root] = max(rank[x.root], scores[j]+.21*rr(pp[x.root]))
	}
	order(groups, rank)
	candidates := []int{}
	for pos, g := range groups {
		if (depth > 0 && pos >= depth) || (depth == 0 && pos >= 2 && len(candidates)+len(out.Two) >= k) {
			break
		}
		out.Stories = append(out.Stories, g)
		members := idx.profiles[g].members
		out.Members[g] = members[:len(members):len(members)]
		reps := map[int]int{}
		for _, j := range members {
			x := idx.all[j]
			out.Event[j] = x.event
			if q.action != "" && x.action != "" {
				if q.action == x.action {
					scores[j] += .19
				} else {
					scores[j] -= .12
				}
			}
			if q.date != "" && x.date != "" {
				if q.date == x.date {
					scores[j] += .16
				} else {
					scores[j] -= .15
				}
			}
			_, s := overlap(q, x)
			scores[j] += .23*s + .012*min(lex[j], 10.)
			if !x.approx && !q.approx && q.day >= x.day {
				scores[j] += .05 / (1 + float64(q.day-x.day)/4)
			}
			h, ok := reps[x.event]
			if !ok || scores[j] > scores[h] {
				reps[x.event] = j
			}
		}
		choices := []int{}
		for _, j := range reps {
			choices = append(choices, j)
		}
		order(choices, scores)
		if pos < 2 && len(out.Two) < k {
			out.Two = append(out.Two, choices[0])
			out.Why[choices[0]] = "lead"
			choices = choices[1:]
		}
		candidates = append(candidates, choices...)
	}
	for _, j := range order(candidates, scores) {
		if len(out.Two) == k {
			break
		}
		out.Two = append(out.Two, j)
		out.Why[j] = "event"
	}
	if len(out.Two) < k {
		rest := []int{}
		for _, g := range out.Stories {
			for _, j := range out.Members[g] {
				if !contains(out.Two, j) {
					rest = append(rest, j)
				}
			}
		}
		for _, j := range order(rest, scores) {
			if len(out.Two) == k {
				break
			}
			out.Two = append(out.Two, j)
			out.Why[j] = "fill"
		}
	}
	check(len(out.Two) == k)
	out.Origin = append([]int(nil), out.Two...)
	g := out.Stories[0]
	if k > 2 && !contains(out.Two, g) && idx.hasEvidence(q, idx.all[g], cos[g]) {
		out.Origin[k-1] = g
		out.Why[g] = "origin"
		out.Inserted = true
	}
	return out
}
