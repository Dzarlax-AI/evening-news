package extractorclient

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type publicationTransport struct{}

func (publicationTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"published_at":null,"published":null,"publication_date":""}`))}, nil
}
func TestUnknownPublicationResponse(t *testing.T) {
	client, err := New("https://fixture.invalid", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport = publicationTransport{}
	var out struct {
		PublishedAt *time.Time `json:"published_at"`
		Published   *time.Time `json:"published"`
		Date        string     `json:"publication_date"`
	}
	if err := client.Post(context.Background(), "/fixture", nil, &out); err != nil || out.PublishedAt != nil || out.Published != nil || out.Date != "" {
		t.Fatal("undated response rejected")
	}
}
