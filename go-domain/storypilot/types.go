// Package storypilot reads historical timeline snapshots and shares provider support with story naming.
package storypilot

import "time"

type Article struct {
	ID           int64     `json:"id"`
	At           time.Time `json:"at"`
	Title        string    `json:"title"`
	Summary      string    `json:"summary,omitempty"`
	Fact         string    `json:"fact"`
	Kind         string    `json:"kind"`
	Metric       string    `json:"metric,omitempty"`
	Confidence   string    `json:"confidence,omitempty"`
	Protected    bool      `json:"protected"`
	SupersededBy int64     `json:"superseded_by,omitempty"`
}
type Topic struct {
	ID             int64     `json:"id"`
	Title          string    `json:"title"`
	State          string    `json:"state"`
	Reason         string    `json:"reason"`
	ReceiptChanged bool      `json:"receipt_changed,omitempty"`
	Inherited      []Issue   `json:"inherited,omitempty"`
	MergedInto     int64     `json:"merged_into,omitempty"`
	Events         []Article `json:"events"`
	Versions       []Version `json:"versions"`
}
type Version struct {
	Members []int64   `json:"members,omitempty"`
	At      time.Time `json:"at"`
	Title   string    `json:"title"`
	Intro   string    `json:"intro"`
	Status  string    `json:"status"`
	Reason  string    `json:"reason"`
	Keys    []int64   `json:"keys"`
	Issues  []Issue   `json:"issues"`
}
type Issue struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Source int64  `json:"source"`
}
