// Package storyrouting builds stories from earlier publications only, without network calls.
package storyrouting

import (
	"math"
	"sort"
	"strings"
)

// Document has a one-based arrival position, a UTC day number and an embedding
// from the same 1536-dimensional model as its prefix. Optional legacy pair codes
// and hard exclusions reference earlier article IDs only.
type Document struct {
	Evidence             map[int64]string
	ID                   int64
	Forbidden            []int64
	Seq                  int
	Vec                  []float32
	Title, Summary, Date string
	Anchors              []string
	Day                  int
	Approx               bool
}
type entry struct {
	event               int
	head, identifiers   keys
	excluded, corporate bool
	action              string
	root, day           int
	vec                 []float32
	title, date         string
	terms               map[string]int
	approx              bool
}
type profile struct {
	members []int
	seen    map[string]bool
	freq    map[string]int
}
type index struct {
	all      []entry
	profiles map[int]*profile
	post     map[string][]int
}
type result struct {
	stages
	Old, Vector, Meta, Hybrid, Passport []int
	compact                             []int
}

func check(ok bool) {
	if !ok {
		panic("snapshot mismatch")
	}
}
func encode(d Document) entry {
	norm := 0.
	for _, x := range d.Vec {
		norm += float64(x * x)
	}
	check(norm > 0)
	for j := range d.Vec {
		d.Vec[j] /= float32(math.Sqrt(norm))
	}
	terms := features(d)
	return entry{head: lex(d.Title), identifiers: identifierWords(d.Title), excluded: promotion.MatchString(d.Title), corporate: corp.MatchString(lower(d.Title)), action: actionOf(d.Title), day: d.Day, vec: d.Vec, title: strings.ToLower(strings.Join(strings.Fields(d.Title), " ")), date: d.Date, terms: terms, approx: d.Approx}
}
func (idx *index) add(q entry, parent int) {
	i := len(idx.all)
	q.root = i
	if parent >= 0 {
		check(parent < i)
		q.root = idx.all[parent].root
	}
	p := idx.profiles[q.root]
	if p == nil {
		p = &profile{seen: map[string]bool{}, freq: map[string]int{}}
		idx.profiles[i] = p
	}
	q.event = idx.eventFor(q, p, i)
	p.members = append(p.members, i)
	if !p.seen[q.title] {
		for w := range q.terms {
			p.freq[w]++
		}
		p.seen[q.title] = true
	}
	for w := range q.terms {
		idx.post[w] = append(idx.post[w], i)
	}
	idx.all = append(idx.all, q)
}
func order(ids []int, score []float64) []int {
	sort.Slice(ids, func(a, b int) bool {
		i, j := ids[a], ids[b]
		if score[i] == score[j] {
			return i < j
		}
		return score[i] > score[j]
	})
	return ids
}
func positions(ids []int, n int) []int {
	a := make([]int, n)
	for k, i := range ids {
		a[i] = k + 1
	}
	return a
}

func (idx *index) searchDepth(q entry, depth int) result {
	n := len(idx.all)
	cos, lex, ps := make([]float64, n), make([]float64, n), make([]float64, n)
	all := make([]int, n)
	for j, x := range idx.all {
		all[j] = j
		var a, b, c, f float32
		for k := 0; k < len(q.vec); k += 4 {
			a += x.vec[k] * q.vec[k]
			b += x.vec[k+1] * q.vec[k+1]
			c += x.vec[k+2] * q.vec[k+2]
			f += x.vec[k+3] * q.vec[k+3]
		}
		cos[j] = float64(a + b + c + f)
	}
	order(all, cos)
	vector := all[:min(n, 80)]
	vpos := positions(vector, n)
	old := append([]int{}, vector[:min(5, n)]...)
	for _, j := range vector[:min(3, n)] {
		group := idx.profiles[idx.all[j].root].members
		for _, k := range []int{group[0], group[len(group)-1]} {
			if len(old) < 9 && !contains(old, k) {
				old = append(old, k)
			}
		}
	}
	// Sort query terms to keep floating-point accumulation reproducible.
	words := []string{}
	for w := range q.terms {
		words = append(words, w)
	}
	sort.Strings(words)
	for _, w := range words {
		posting := idx.post[w]
		if len(posting) > max(120, n/9) {
			continue
		}
		idf := math.Log(1 + float64(n+1)/float64(len(posting)+1))
		visited := map[int]bool{}
		for _, j := range posting {
			x := idx.all[j]
			g := x.root
			lex[j] += idf * math.Sqrt(float64(q.terms[w]*x.terms[w]))
			if !visited[g] {
				freq := idx.profiles[g].freq[w]
				ps[g] += idf * math.Sqrt(float64(q.terms[w])) * (1 + .22*float64(min(freq, 3)-1))
				visited[g] = true
			}
		}
	}
	text, roots := []int{}, []int{}
	for j, x := range idx.all {
		if lex[j] > 0 {
			lex[j] /= math.Sqrt(float64(12 + len(x.terms)))
			if x.date != "" && q.date == x.date {
				lex[j] *= 1.28
			}
			text = append(text, j)
		}
		if x.root == j && ps[j] > 0 {
			ps[j] /= math.Sqrt(1 + .08*float64(len(idx.profiles[j].seen)))
			roots = append(roots, j)
		}
	}
	order(text, lex)
	text = text[:min(len(text), 80)]
	lpos := positions(text, n)
	order(roots, ps)
	pass := []int{}
	for _, g := range roots[:min(80, len(roots))] {
		best := g
		for _, j := range idx.profiles[g].members {
			if cos[j]+.04*lex[j] > cos[best]+.04*lex[best] {
				best = j
			}
		}
		pass = append(pass, best)
	}
	ppos := positions(pass, n)
	fuse := func(usePass bool) []int {
		pool := []int{}
		scores := make([]float64, n)
		for j, x := range idx.all {
			if vpos[j]+lpos[j] == 0 && (!usePass || ppos[j] == 0) {
				continue
			}
			scores[j] = rr(vpos[j]) + .54*rr(lpos[j]) + .32*cos[j]
			if usePass {
				scores[j] += .34 * rr(ppos[j])
			}
			if !q.approx && !x.approx && q.day >= x.day {
				scores[j] += .06 / (1 + float64(q.day-x.day)/5)
			}
			pool = append(pool, j)
		}
		order(pool, scores)
		selected := []int{}
		counts := map[int]int{}
		titles := map[string]bool{}
		for len(pool) > 0 && len(selected) < 15 {
			best := -1
			value := math.Inf(-1)
			for p, j := range pool {
				x := idx.all[j]
				v := scores[j]
				if usePass {
					v -= .045 * float64(min(4, counts[x.root]))
					if titles[x.title] && x.title != "" {
						v -= .14
					}
				}
				if v > value {
					best = p
					value = v
				}
			}
			j := pool[best]
			selected = append(selected, j)
			counts[idx.all[j].root]++
			titles[idx.all[j].title] = true
			pool = append(pool[:best], pool[best+1:]...)
		}
		return selected
	}
	z := result{Old: old, Vector: vector[:min(15, n)], Meta: fuse(false), Hybrid: fuse(true), Passport: pass[:min(15, len(pass))]}
	pp := positions(roots, n)
	z.stages = idx.withDepth(depth, q, len(old), cos, lex, vpos, lpos, pp)
	z.compact = idx.withDepth(0, q, len(old), cos, lex, vpos, lpos, pp).Origin
	return z
}
func contains(a []int, v int) bool {
	for _, i := range a {
		if i == v {
			return true
		}
	}
	return false
}
func rr(pos int) float64 {
	if pos == 0 {
		return 0
	}
	return 9 / float64(8+pos)
}
