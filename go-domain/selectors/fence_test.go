package selectors

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFenceLookupErrorSeparatesStaleFromUnavailable(t *testing.T) {
	if err := fenceLookupError(pgx.ErrNoRows); !errors.Is(err, authority.ErrStale) || errors.Is(err, ErrFenceUnavailable) {
		t.Fatalf("missing fence row must be stale, got %v", err)
	}
	denied := fmt.Errorf("query: %w", &pgconn.PgError{Code: "42501", Message: "permission denied for table article_ingestion_runs"})
	err := fenceLookupError(denied)
	if !errors.Is(err, ErrFenceUnavailable) || errors.Is(err, authority.ErrStale) {
		t.Fatalf("permission failure must be unavailable, not stale: %v", err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("SQLSTATE must survive wrapping: %v", err)
	}
}
