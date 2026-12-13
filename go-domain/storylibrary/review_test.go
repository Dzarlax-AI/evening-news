package storylibrary

import (
	"errors"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

func TestLibraryReviewDependencies(t *testing.T) {
	req := ReviewRequest{RunID: 1, ArticleID: 2, Revision: 4, Action: "detach"}
	for name, alter := range map[string]func(*Card){
		"parent of another article":    func(c *Card) { c.Links = append(c.Links, Link{ArticleID: 3, Parent: 2}) },
		"corrected by another article": func(c *Card) { c.Events[1].SupersededBy = 3 },
		"corrects another article":     func(c *Card) { c.Events[0].SupersededBy = 2 },
		"missing parent":               func(c *Card) { c.Links[1].Parent = 3 },
		"stale":                        func(c *Card) { c.Revision++ },
		"merged":                       func(c *Card) { c.MergedInto = 3 },
		"receipt changed":              func(c *Card) { c.ReceiptChanged = true },
	} {
		t.Run(name, func(t *testing.T) {
			c := Card{Topic: storypilot.Topic{ID: 1, Events: []storypilot.Article{{ID: 1}, {ID: 2}}}, Revision: 4, Links: []Link{{ArticleID: 1}, {ArticleID: 2, Parent: 1}}}
			alter(&c)
			rev := c.Revision
			if _, err := applyReview(&c, req); !errors.Is(err, ErrConflict) || c.Revision != rev || len(c.Events) != 2 {
				t.Fatal("unsafe detach accepted")
			}
		})
	}
}

func TestLibraryReviewRelatedStory(t *testing.T) {
	c := Card{Topic: storypilot.Topic{ID: 7, Reason: "ambiguous", Events: []storypilot.Article{{ID: 7}}}, Revision: 1, Links: []Link{{ArticleID: 7, Related: 9, Reason: "ambiguous"}}}
	req := ReviewRequest{RunID: 1, ArticleID: 7, Revision: 1, Action: "confirm"}
	if _, err := applyReview(&c, req); !errors.Is(err, ErrConflict) {
		t.Fatal("confirmed an unrelated story")
	}
	req.Action = "detach"
	if split, err := applyReview(&c, req); err != nil || split != nil || c.Links[0].Related != 0 || len(c.Events) != 1 || c.Reason != "" || c.Revision != 2 {
		t.Fatal("related link removal changed membership")
	}
}
