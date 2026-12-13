// Package storylibrary keeps source-backed, time-versioned story cards.
package storylibrary

import "github.com/Dzarlax-AI/evening-news/go-domain/storypilot"

type Card struct {
	storypilot.Topic
	Revision int64                     `json:"revision"`
	Revived  bool                      `json:"revived"`
	Links    []Link                    `json:"links"`
	Aliases  []string                  `json:"aliases"`
	Pending  storypilot.LibraryPending `json:"pending,omitempty"`
}
type Link struct {
	ArticleID int64    `json:"article_id"`
	Parent    int64    `json:"parent"`
	Reason    string   `json:"reason"`
	Revived   bool     `json:"revived"`
	Confirmed bool     `json:"confirmed"`
	Related   int64    `json:"related"`
	Anchors   []string `json:"anchors"`
	Evidence  string   `json:"evidence,omitempty"`
	EventDate string   `json:"event_date,omitempty"`
}
