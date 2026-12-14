package storylibrary

import (
	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"slices"
	"testing"
)

func TestPreviewChange(t *testing.T) {
	var c Card
	c.ID = 5
	c.Events = []storypilot.Article{{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}}
	c.Links = []Link{{ArticleID: 1}, {ArticleID: 2}, {ArticleID: 3, Parent: 2, Revived: true}, {ArticleID: 4}}
	c.Versions = []storypilot.Version{{Keys: []int64{1, 3}}}
	r := Recommendation{Action: "split", Reason: "Separate processes with a shared source", Evidence: []int64{1, 2}, Move: []int64{2}, Shared: []int64{1}}
	p, e := PreviewChange(c, nil, r)
	if e != nil || !slices.Equal(p.Dependent, []int64{3}) || !slices.Equal(p.Keys, []int64{1, 3}) || len(c.Events) != 4 {
		t.Fatal(p, e)
	}
	reject := func(x Recommendation) {
		t.Helper()
		if _, e := PreviewChange(c, nil, x); e == nil {
			t.Fatal(x)
		}
	}
	bad := r
	bad.Evidence = []int64{1, 2, 99}
	reject(bad)
	bad = r
	bad.Shared = []int64{2}
	reject(bad)
	bad = r
	bad.Action = "move"
	bad.Target = 7
	reject(bad)
	c.Links[1].Parent = 3
	reject(r)
	c.Links[1].Parent = 0
	c.Links[2].Confirmed = true
	reject(r)
	c.Links[2].Confirmed = false
	c.ReceiptChanged = true
	reject(r)
}
