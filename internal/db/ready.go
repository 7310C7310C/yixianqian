package db

import (
	"context"
	"fmt"
)

// LatestMigrationVersion returns the highest version embedded in the binary.
// readyz compares it with the schema_migrations table to detect a binary that
// was started before migrations were applied.
func LatestMigrationVersion() (int64, error) {
	list, err := loadMigrations()
	if err != nil {
		return 0, err
	}
	if len(list) == 0 {
		return 0, nil
	}
	return list[len(list)-1].version, nil
}

// SchemaVersion returns the highest applied migration version. A missing
// schema_migrations table is reported as an error so readyz fails closed.
func (d *DB) SchemaVersion(ctx context.Context) (int64, error) {
	var version int64
	if err := d.pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, fmt.Errorf("db: read schema version: %w", err)
	}
	return version, nil
}
