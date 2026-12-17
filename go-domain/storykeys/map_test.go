package storykeys

import (
	"maps"
	"reflect"
	"testing"
)

func identity(s Stories) map[int64]int64 {
	m := map[int64]int64{}
	for sid := range s {
		m[sid] = sid
	}
	return m
}

func used(s Stories, extra ...int64) map[int64]bool {
	m := map[int64]bool{}
	for sid := range s {
		m[sid] = true
	}
	for _, e := range extra {
		m[e] = true
	}
	return m
}

func TestMap(t *testing.T) {
	old := Stories{1: {1, 2, 3}, 4: {4, 5}, 6: {6}}
	tests := []struct {
		name    string
		in      Input
		keys    map[int64]int64
		aliases map[int64]int64
		report  Report
		wantErr bool
	}{
		{
			name:   "unchanged",
			in:     Input{Old: old, OldKeys: identity(old), New: old, Used: used(old)},
			keys:   map[int64]int64{1: 1, 4: 4, 6: 6},
			report: Report{OldStories: 3, NewStories: 3, Kept: 3},
		},
		{
			name: "merge: bigger predecessor wins, other becomes alias",
			in: Input{Old: old, OldKeys: identity(old), Used: used(old),
				New: Stories{1: {1, 2, 3, 4, 5}, 6: {6}}},
			keys:    map[int64]int64{1: 1, 6: 6},
			aliases: map[int64]int64{4: 1},
			report:  Report{OldStories: 3, NewStories: 2, Kept: 2, Merged: 1, Aliases: 1},
		},
		{
			name: "merge tie: smaller key wins",
			in: Input{Old: Stories{10: {10, 11}, 20: {20, 21}}, OldKeys: map[int64]int64{10: 10, 20: 20},
				New: Stories{20: {20, 21, 10, 11}}, Used: map[int64]bool{10: true, 20: true}},
			keys:    map[int64]int64{20: 10},
			aliases: map[int64]int64{20: 10},
			report:  Report{OldStories: 2, NewStories: 1, Rerooted: 1, Merged: 1, Aliases: 1},
		},
		{
			name: "split: majority keeps key, rest gets own id",
			in: Input{Old: old, OldKeys: identity(old), Used: used(old),
				New: Stories{1: {1, 2}, 3: {3}, 4: {4, 5}, 6: {6}}},
			keys:   map[int64]int64{1: 1, 3: 3, 4: 4, 6: 6},
			report: Report{OldStories: 3, NewStories: 4, Kept: 3, Split: 1, New: 1},
		},
		{
			name: "split: minority part holds the old root, so its id is used and a spare article id is taken",
			in: Input{Old: old, OldKeys: identity(old), Used: used(old),
				New: Stories{1: {1, 10}, 2: {2, 3}, 4: {4, 5}, 6: {6}}},
			keys:   map[int64]int64{1: 10, 2: 1, 4: 4, 6: 6},
			report: Report{OldStories: 3, NewStories: 4, Kept: 2, Rerooted: 1, Split: 1, New: 1, Fallback: 1},
		},
		{
			name: "split tie: part with the old root wins",
			in: Input{Old: Stories{1: {1, 2}}, OldKeys: map[int64]int64{1: 1},
				New: Stories{1: {1}, 2: {2}}, Used: map[int64]bool{1: true}},
			keys:   map[int64]int64{1: 1, 2: 2},
			report: Report{OldStories: 1, NewStories: 2, Kept: 1, Split: 1, New: 1},
		},
		{
			name: "split tie without the root: smaller new story_id",
			in: Input{Old: Stories{1: {1, 2, 3}}, OldKeys: map[int64]int64{1: 1},
				New: Stories{2: {2}, 3: {3}}, Used: map[int64]bool{1: true}},
			keys:   map[int64]int64{2: 1, 3: 3},
			report: Report{OldStories: 1, NewStories: 2, Rerooted: 1, Split: 1, New: 1},
		},
		{
			name: "brand-new story and dropped old story",
			in: Input{Old: old, OldKeys: identity(old), Used: used(old),
				New: Stories{1: {1, 2, 3}, 4: {4, 5}, 9: {9}}},
			keys:   map[int64]int64{1: 1, 4: 4, 9: 9},
			report: Report{OldStories: 3, NewStories: 3, Kept: 2, New: 1, Dropped: 1},
		},
		{
			name: "collision: story_id already used, falls back to smallest unused article",
			in: Input{Old: Stories{1: {1}}, OldKeys: map[int64]int64{1: 1},
				New: Stories{7: {9, 7, 8}}, Used: map[int64]bool{1: true, 7: true, 8: true}},
			keys:   map[int64]int64{7: 9},
			report: Report{OldStories: 1, NewStories: 1, New: 1, Fallback: 1, Dropped: 1},
		},
		{
			name: "collision between two new stories in one run",
			in: Input{Old: Stories{1: {1}}, OldKeys: map[int64]int64{1: 1},
				New: Stories{1: {1}, 5: {5}}, Used: map[int64]bool{1: true}},
			keys:   map[int64]int64{1: 1, 5: 5},
			report: Report{OldStories: 1, NewStories: 2, Kept: 1, New: 1},
		},
		{
			name: "no unused number: error",
			in: Input{Old: Stories{1: {1}}, OldKeys: map[int64]int64{1: 1},
				New: Stories{7: {7, 8}}, Used: map[int64]bool{7: true, 8: true}},
			wantErr: true,
		},
		{
			name: "alias chain compression",
			// 1 and 4 merge into 1; the older alias 40 -> 4 must now lead to 1.
			in: Input{Old: old, OldKeys: identity(old), Used: used(old, 40),
				Aliases: map[int64]int64{40: 4, 60: 6},
				New:     Stories{1: {1, 2, 3, 4, 5}, 6: {6}}},
			keys:    map[int64]int64{1: 1, 6: 6},
			aliases: map[int64]int64{4: 1, 40: 1, 60: 6},
			report:  Report{OldStories: 3, NewStories: 2, Kept: 2, Merged: 1, Aliases: 1, Carried: 1, Relinked: 1},
		},
		{
			name: "unchanged rebuild carries existing aliases into the new edition",
			in: Input{Old: old, OldKeys: identity(old), Used: used(old, 40), New: old,
				Aliases: map[int64]int64{40: 4}},
			keys:    map[int64]int64{1: 1, 4: 4, 6: 6},
			aliases: map[int64]int64{40: 4},
			report:  Report{OldStories: 3, NewStories: 3, Kept: 3, Carried: 1},
		},
		{
			name: "alias whose final key has no live story is dropped",
			in: Input{Old: old, OldKeys: identity(old), Used: used(old, 60),
				Aliases: map[int64]int64{60: 6}, New: Stories{1: {1, 2, 3}, 4: {4, 5}}},
			keys:   map[int64]int64{1: 1, 4: 4},
			report: Report{OldStories: 3, NewStories: 2, Kept: 2, Dropped: 1, DroppedAliases: 1},
		},
		{
			name: "inherited non-identity key stays",
			in: Input{Old: Stories{5: {5, 6}}, OldKeys: map[int64]int64{5: 3},
				New: Stories{5: {5, 6, 7}}, Used: map[int64]bool{3: true, 5: true}},
			keys:   map[int64]int64{5: 3},
			report: Report{OldStories: 1, NewStories: 1, Kept: 1},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Map(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := func(m map[int64]int64) map[int64]int64 {
				if m == nil {
					return map[int64]int64{}
				}
				return m
			}
			if !reflect.DeepEqual(res.Keys, tc.keys) {
				t.Errorf("keys = %v, want %v", res.Keys, tc.keys)
			}
			if !maps.Equal(res.Aliases, want(tc.aliases)) {
				t.Errorf("aliases = %v, want %v", res.Aliases, tc.aliases)
			}
			if res.Report != tc.report {
				t.Errorf("report = %+v, want %+v", res.Report, tc.report)
			}
		})
	}
}

func TestMapRejectsDuplicateArticles(t *testing.T) {
	_, err := Map(Input{Old: Stories{1: {1}}, OldKeys: map[int64]int64{1: 1}, New: Stories{1: {1, 2}, 2: {2}}, Used: map[int64]bool{1: true}})
	if err == nil {
		t.Fatal("expected an error")
	}
}
