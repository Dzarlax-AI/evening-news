// Package storykeys maps the stories of one edition onto the permanent keys of the previous one.
package storykeys

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Input describes one old-to-new edition mapping. Stories are story_id -> article ids.
type Input struct {
	Old Stories
	// OldKeys is the effective key (coalesce(story_keys.key, story_id)) of every old story.
	OldKeys map[int64]int64
	New     Stories
	// Used holds every number that is a key or an alias elsewhere: effective keys of story roots in
	// every edition except the target one, plus every alias and alias target.
	Used map[int64]bool
	// Aliases are the alias -> key rows of the old edition.
	Aliases map[int64]int64
}

type Stories map[int64][]int64

// Report holds counts only. The categories overlap: a merged story can also be a rerooted one.
type Report struct {
	OldStories int // old stories
	NewStories int // new stories
	Kept       int // new stories that inherited a key and kept the same root story_id
	Rerooted   int // new stories that inherited a key but have a different root story_id
	Merged     int // new stories with two or more predecessors
	Split      int // old stories whose articles landed in two or more new stories
	New        int // new stories without predecessors
	Fallback   int // new stories whose own story_id was already used and got another article id
	Dropped    int // old stories without a successor: their keys are not carried over
	Aliases    int // new aliases of this run
	Carried    int // existing aliases copied unchanged into the new edition
	Relinked   int // existing aliases copied with a changed target
	// DroppedAliases counts existing aliases whose final key has no live story.
	DroppedAliases int
}

type Result struct {
	// Keys maps each new story_id to its permanent key.
	Keys map[int64]int64
	// Aliases is the complete alias -> key set of the new edition: existing aliases re-pointed to
	// their final live key, plus this run's new aliases.
	Aliases map[int64]int64
	Report  Report
}

// Map implements the deterministic matching of the story-keys plan.
func Map(in Input) (Result, error) {
	newOf := map[int64]int64{} // article -> new story
	for sid, arts := range in.New {
		for _, a := range arts {
			if _, dup := newOf[a]; dup {
				return Result{}, fmt.Errorf("article %d appears in two new stories", a)
			}
			newOf[a] = sid
		}
	}
	for sid := range in.Old {
		if in.OldKeys[sid] <= 0 {
			return Result{}, fmt.Errorf("old story %d has no key", sid)
		}
	}
	rep := Report{OldStories: len(in.Old), NewStories: len(in.New)}
	type pred struct{ key, shared int64 }
	preds := map[int64][]pred{} // new story -> predecessors
	for _, oid := range sortedKeys(in.Old) {
		counts := map[int64]int64{}
		for _, a := range in.Old[oid] {
			if ns, ok := newOf[a]; ok {
				counts[ns]++
			}
		}
		if len(counts) == 0 {
			rep.Dropped++
			continue
		}
		if len(counts) > 1 {
			rep.Split++
		}
		rootNew, hasRoot := newOf[oid]
		best, bestN := int64(0), int64(0)
		for _, ns := range sortedKeys(counts) { // ascending: the smaller story_id wins the last tie-break
			n := counts[ns]
			switch {
			case n > bestN:
				best, bestN = ns, n
			case n == bestN && hasRoot && ns == rootNew && best != rootNew:
				best = ns
			}
		}
		preds[best] = append(preds[best], pred{key: in.OldKeys[oid], shared: bestN})
	}
	res := Result{Keys: map[int64]int64{}, Aliases: map[int64]int64{}}
	assigned := map[int64]bool{}
	var fresh []int64
	for _, sid := range sortedKeys(in.New) {
		ps := preds[sid]
		if len(ps) == 0 {
			fresh = append(fresh, sid)
			continue
		}
		win := ps[0]
		for _, p := range ps[1:] {
			if p.shared > win.shared || (p.shared == win.shared && p.key < win.key) {
				win = p
			}
		}
		for _, p := range ps {
			if p.key != win.key {
				res.Aliases[p.key] = win.key
			}
		}
		if len(ps) > 1 {
			rep.Merged++
		}
		res.Keys[sid] = win.key
		assigned[win.key] = true
	}
	// Kept: the old story with this very story_id had this key. Otherwise the key moved to a new root.
	for sid, k := range res.Keys {
		if old, ok := in.OldKeys[sid]; ok && old == k {
			rep.Kept++
		} else {
			rep.Rerooted++
		}
	}
	for _, sid := range fresh {
		rep.New++
		key, err := freshKey(sid, in.New[sid], in.Used, assigned)
		if err != nil {
			return Result{}, err
		}
		if key != sid {
			rep.Fallback++
		}
		res.Keys[sid] = key
		assigned[key] = true
	}
	// Carry the existing aliases into the new edition, compressing chains through this run's aliases.
	newAliases := maps.Clone(res.Aliases)
	live := map[int64]bool{}
	for _, k := range res.Keys {
		live[k] = true
	}
	for _, alias := range sortedKeys(in.Aliases) {
		if _, isNew := newAliases[alias]; isNew {
			continue // the new alias row replaces it
		}
		target := in.Aliases[alias]
		final := target
		for i := 0; ; i++ {
			next, ok := newAliases[final]
			if !ok {
				break
			}
			if i > len(newAliases) {
				return Result{}, errors.New("alias cycle")
			}
			final = next
		}
		switch {
		case !live[final]:
			rep.DroppedAliases++
		case final == target:
			res.Aliases[alias] = final
			rep.Carried++
		default:
			res.Aliases[alias] = final
			rep.Relinked++
		}
	}
	rep.Aliases = len(newAliases)
	res.Report = rep
	return res, res.validate(in)
}

func freshKey(root int64, arts []int64, used, assigned map[int64]bool) (int64, error) {
	free := func(n int64) bool { return n > 0 && !used[n] && !assigned[n] }
	if free(root) {
		return root, nil
	}
	sorted := slices.Clone(arts)
	slices.Sort(sorted)
	for _, a := range sorted {
		if free(a) {
			return a, nil
		}
	}
	return 0, fmt.Errorf("story %d has no article id that was never a key or alias", root)
}

func (r Result) validate(in Input) error {
	seen := map[int64]int64{}
	for sid := range in.New {
		k, ok := r.Keys[sid]
		if !ok || k <= 0 {
			return fmt.Errorf("story %d got no key", sid)
		}
		if other, dup := seen[k]; dup {
			return fmt.Errorf("key %d assigned to stories %d and %d", k, other, sid)
		}
		seen[k] = sid
		if _, isAlias := r.Aliases[k]; isAlias {
			return fmt.Errorf("key %d is also a new alias", k)
		}
		if _, isAlias := in.Aliases[k]; isAlias {
			return fmt.Errorf("key %d is an existing alias", k)
		}
	}
	for a, k := range r.Aliases {
		if a == k || seen[k] == 0 {
			return fmt.Errorf("alias %d does not lead to a live key", a)
		}
	}
	return nil
}

func sortedKeys[V any](m map[int64]V) []int64 {
	out := make([]int64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
