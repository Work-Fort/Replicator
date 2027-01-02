// SPDX-License-Identifier: Apache-2.0

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// AddArtifactBlob begins a blob.
func (s *Store) AddArtifactBlob(ctx context.Context, area, version string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO artifact_blobs (version, area, created_us) VALUES ($1, $2, $3)`, version, area, now.UnixMicro())
	if err != nil {
		return fmt.Errorf("add blob %s: %w", version, err)
	}
	return nil
}

// AppendArtifactBlob stores a chunk of a blob.
func (s *Store) AppendArtifactBlob(ctx context.Context, version string, at int64, chunk []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO artifact_blob_chunks (version, start_byte, data) VALUES ($1, $2, $3)`, version, at, chunk)
	if err != nil {
		return fmt.Errorf("add to blob %s: %w", version, err)
	}
	return nil
}

// CommitArtifactBlob makes an added blob readable, or fails with domain.ErrNotFound.
func (s *Store) CommitArtifactBlob(ctx context.Context, version string, size int64, sha256 string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE artifact_blobs SET committed = TRUE, size_bytes = $1, sha256 = $2 WHERE version = $3 AND NOT committed`, size, sha256, version)
	if err != nil {
		return fmt.Errorf("commit blob %s: %w", version, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return fmt.Errorf("commit blob %s: %w", version, errors.Join(err, domain.ErrNotFound))
	}
	return nil
}

// ArtifactBlobSize is the length of a committed blob, or fails with domain.ErrNotFound.
func (s *Store) ArtifactBlobSize(ctx context.Context, area, version string) (int64, error) {
	var size int64
	err := s.db.QueryRowContext(ctx, `SELECT size_bytes FROM artifact_blobs WHERE version = $1 AND area = $2 AND committed`, version, area).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("get blob %s: %w", version, err)
	}
	return size, nil
}

// ArtifactBlobChunk returns the last chunk that begins at the byte at or before it, or
// fails with domain.ErrNotFound.
func (s *Store) ArtifactBlobChunk(ctx context.Context, version string, at int64) ([]byte, int64, error) {
	var chunk []byte
	var start int64
	err := s.db.QueryRowContext(ctx,
		`SELECT data, start_byte FROM artifact_blob_chunks WHERE version = $1 AND start_byte <= $2 ORDER BY start_byte DESC LIMIT 1`, version, at).Scan(&chunk, &start)
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ErrNotFound
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read blob %s: %w", version, err)
	}
	return chunk, start, nil
}

// RemoveArtifactBlob removes a blob, and its chunks with it.
func (s *Store) RemoveArtifactBlob(ctx context.Context, area, version string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM artifact_blobs WHERE version = $1 AND area = $2`, version, area); err != nil {
		return fmt.Errorf("remove blob %s: %w", version, err)
	}
	return nil
}

// RemoveUnfinishedArtifactBlobs removes the blobs of before a time that were never
// committed.
func (s *Store) RemoveUnfinishedArtifactBlobs(ctx context.Context, before time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM artifact_blobs WHERE NOT committed AND created_us < $1`, before.UnixMicro()); err != nil {
		return fmt.Errorf("remove unfinished blobs: %w", err)
	}
	return nil
}

// ArtifactLinkKey returns the key of the download links, which is fresh the first time.
// Of two daemons that start at once both get the same.
func (s *Store) ArtifactLinkKey(ctx context.Context, fresh []byte) ([]byte, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO artifact_link_keys (id, secret, created_us) VALUES (1, $1, $2) ON CONFLICT (id) DO NOTHING`, fresh, time.Now().UnixMicro()); err != nil {
		return nil, fmt.Errorf("keep the key of the download links: %w", err) // the drivers put no values in their messages
	}
	var key []byte
	if err := s.db.QueryRowContext(ctx, `SELECT secret FROM artifact_link_keys WHERE id = 1`).Scan(&key); err != nil {
		return nil, fmt.Errorf("get the key of the download links: %w", err)
	}
	return key, nil
}
