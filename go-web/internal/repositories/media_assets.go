package repositories

import (
	"context"
	"errors"
	"regexp"

	"github.com/jackc/pgx/v5"
)

var mediaAssetSHARE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// MediaAsset is one immutable, content-addressed media copy.
type MediaAsset struct {
	ContentType string
	Bytes       []byte
}

// MediaAssetReader serves durable media copies made by the domain service.
type MediaAssetReader interface {
	MediaAsset(context.Context, string) (MediaAsset, bool, error)
}

func (p *Postgres) MediaAsset(ctx context.Context, sha string) (MediaAsset, bool, error) {
	if !mediaAssetSHARE.MatchString(sha) {
		return MediaAsset{}, false, nil
	}
	var asset MediaAsset
	err := p.pool.QueryRow(ctx, `SELECT content_type, bytes FROM media_assets WHERE sha256=$1`, sha).Scan(&asset.ContentType, &asset.Bytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return MediaAsset{}, false, nil
	}
	if err != nil {
		return MediaAsset{}, false, err
	}
	return asset, true, nil
}
