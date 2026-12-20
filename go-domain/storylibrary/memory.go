package storylibrary

import (
	"strings"
)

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
