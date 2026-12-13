// Package storypilot runs a single bounded, operator-only timeline experiment.
package storypilot

import (
	"context"
	"errors"
	"time"
)

var ErrHold = errors.New("pilot: insufficient evidence")

type Ask func(ctx context.Context, instruction string, input any, schema map[string]any, output any, maxTokens int) error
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
type Decision struct {
	Parent     int64   `json:"parent"`
	Merge      int64   `json:"merge"`
	Corrects   int64   `json:"corrects"`
	Evidence   []int64 `json:"evidence"`
	Reason     string  `json:"reason"`
	Fact       string  `json:"fact"`
	Kind       string  `json:"kind"`
	Metric     string  `json:"metric"`
	Confidence string  `json:"confidence"`
	Protected  bool    `json:"protected"`
	Review     bool    `json:"review"`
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
