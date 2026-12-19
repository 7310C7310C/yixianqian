package db

import "testing"

func TestLatestMigrationVersionPositive(t *testing.T) {
	version, err := LatestMigrationVersion()
	if err != nil {
		t.Fatalf("LatestMigrationVersion: %v", err)
	}
	if version <= 0 {
		t.Fatalf("LatestMigrationVersion = %d, want > 0", version)
	}
	if err := VerifyMigrationFiles(); err != nil {
		t.Fatalf("VerifyMigrationFiles: %v", err)
	}
}
