package db

import (
	"context"
	"fmt"
	"time"
)

// orphanMediaFilter matches media rows that no live feature references. Keep
// the three NOT EXISTS checks in sync with every foreign key to media: a new
// referencing column must be added here before its rows may be cleaned.
const orphanMediaFilter = `
	NOT EXISTS (SELECT 1 FROM profile_photos pp WHERE pp.media_id = m.id)
	AND NOT EXISTS (SELECT 1 FROM activities a WHERE a.poster_media_id = m.id)
	AND NOT EXISTS (SELECT 1 FROM broadcasts b WHERE b.media_id = m.id)`

// ListOrphanMedia returns unreferenced media rows created before olderThan,
// oldest first. limit <= 0 means no limit. It is read-only.
func (d *DB) ListOrphanMedia(ctx context.Context, olderThan time.Time, limit int) ([]Media, error) {
	query := "SELECT " + mediaColumns + ` FROM media m
		 WHERE m.created_at < $1 AND ` + orphanMediaFilter + `
		 ORDER BY m.created_at, m.id`
	args := []any{olderThan}
	if limit > 0 {
		query += " LIMIT $2"
		args = append(args, limit)
	}
	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("db: list orphan media: %w", err)
	}
	defer rows.Close()

	var out []Media
	for rows.Next() {
		var m Media
		if err := rows.Scan(&m.ID, &m.UserID, &m.OriginalName, &m.ObjectKey, &m.ThumbKey,
			&m.ContentType, &m.ByteSize, &m.ThumbSize, &m.Width, &m.Height, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("db: scan orphan media: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: iterate orphan media: %w", err)
	}
	return out, nil
}

// CountOrphanMedia counts unreferenced media rows created before olderThan.
func (d *DB) CountOrphanMedia(ctx context.Context, olderThan time.Time) (int, error) {
	var count int
	err := d.pool.QueryRow(ctx,
		`SELECT count(*) FROM media m WHERE m.created_at < $1 AND `+orphanMediaFilter,
		olderThan).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("db: count orphan media: %w", err)
	}
	return count, nil
}

// DeleteOrphanMedia deletes one media row only if it is still unreferenced.
// The reported bool is the DELETE row count, so a row that gained a reference
// (or was already removed) returns false without an error. Object keys belong
// to the caller and must be removed separately.
func (d *DB) DeleteOrphanMedia(ctx context.Context, mediaID string) (bool, error) {
	tag, err := d.pool.Exec(ctx,
		`DELETE FROM media m WHERE m.id = $1 AND `+orphanMediaFilter, mediaID)
	if err != nil {
		return false, fmt.Errorf("db: delete orphan media: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
