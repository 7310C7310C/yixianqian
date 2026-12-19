package db

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// newMigrationTestDB creates a throwaway database on the same server as
// TEST_DATABASE_URL so migration upgrades can start from a known baseline
// without touching the shared integration database.
func newMigrationTestDB(t *testing.T) (context.Context, string) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme == "" || parsed.Path == "" {
		t.Fatalf("TEST_DATABASE_URL must be a URL: %q", dsn)
	}
	adminURL := *parsed
	adminURL.Path = "/postgres"
	adminDSN := adminURL.String()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin database: %v", err)
	}
	defer func() { _ = admin.Close(ctx) }()

	name := "yxq_mig_" + randomDigits(t, 10)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			t.Skip("test database user cannot create databases")
		}
		t.Fatalf("create migration test database: %v", err)
	}

	testURL := *parsed
	testURL.Path = "/" + name
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, adminDSN)
		if err != nil {
			t.Logf("drop migration test database %s: %v", name, err)
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx,
			"DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Logf("drop migration test database %s: %v", name, err)
		}
	})
	return ctx, testURL.String()
}

// applyMigrationsThrough replays the embedded files up to last (inclusive) and
// records them exactly like the runner, producing a database that looks like
// it stopped at that version.
func applyMigrationsThrough(t *testing.T, ctx context.Context, database *DB, last int64) {
	t.Helper()
	list, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := database.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire migration baseline connection: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version bigint PRIMARY KEY,
		name text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatalf("create schema_migrations baseline: %v", err)
	}
	for _, m := range list {
		if m.version > last {
			break
		}
		if _, err := conn.Conn().PgConn().Exec(ctx, m.body).ReadAll(); err != nil {
			t.Fatalf("apply baseline migration %04d_%s: %v", m.version, m.name, err)
		}
		if _, err := conn.Exec(ctx,
			`INSERT INTO schema_migrations (version, name) VALUES ($1, $2)`, m.version, m.name); err != nil {
			t.Fatalf("record baseline migration %04d_%s: %v", m.version, m.name, err)
		}
	}
}

func migrationRecordName(t *testing.T, ctx context.Context, database *DB, version int64) string {
	t.Helper()
	var name string
	if err := database.pool.QueryRow(ctx,
		`SELECT name FROM schema_migrations WHERE version = $1`, version).Scan(&name); err != nil {
		t.Fatalf("read applied migration %d: %v", version, err)
	}
	return name
}

func migrationColumnNullable(t *testing.T, ctx context.Context, database *DB, table, column string) (exists, nullable bool) {
	t.Helper()
	var isNullable string
	err := database.pool.QueryRow(ctx,
		`SELECT is_nullable FROM information_schema.columns
		  WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2`,
		table, column).Scan(&isNullable)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read column %s.%s: %v", table, column, err)
	}
	return true, isNullable == "YES"
}

func migrationIndexMeta(t *testing.T, ctx context.Context, database *DB, name string) (exists, unique bool) {
	t.Helper()
	var isUnique bool
	err := database.pool.QueryRow(ctx, `
		SELECT i.indisunique
		  FROM pg_class c
		  JOIN pg_index i ON i.indexrelid = c.oid
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'public' AND c.relname = $1`, name).Scan(&isUnique)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read index %s: %v", name, err)
	}
	return true, isUnique
}

func migrationTableExists(t *testing.T, ctx context.Context, database *DB, table string) bool {
	t.Helper()
	var exists bool
	if err := database.pool.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM information_schema.tables
		    WHERE table_schema = 'public' AND table_name = $1
		 )`, table).Scan(&exists); err != nil {
		t.Fatalf("read table %s: %v", table, err)
	}
	return exists
}

func migrationConstraintValidated(t *testing.T, ctx context.Context, database *DB, table, name string) (exists, validated bool) {
	t.Helper()
	var isValidated bool
	err := database.pool.QueryRow(ctx, `
		SELECT c.convalidated
		  FROM pg_constraint c
		  JOIN pg_class t ON t.oid = c.conrelid
		  JOIN pg_namespace n ON n.oid = t.relnamespace
		 WHERE n.nspname = 'public' AND t.relname = $1 AND c.conname = $2`,
		table, name).Scan(&isValidated)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read constraint %s.%s: %v", table, name, err)
	}
	return true, isValidated
}

// TestIntegrationMigrationUpgradeFromV5 covers the release path: a database at
// schema version 5 must apply 0006 and 0007 and end with the weekly list table
// and the ID-card hash column.
func TestIntegrationMigrationUpgradeFromV5(t *testing.T) {
	ctx, dsn := newMigrationTestDB(t)
	database, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open migration test database: %v", err)
	}
	t.Cleanup(database.Close)
	applyMigrationsThrough(t, ctx, database, 5)

	// 0017 的清理逻辑：v5 已有 notifications.payload；预置同用户重复 event_key、
	// 无 event_key 行以及另一用户的同 key 行，迁移后只保留最早一条重复项。
	var dupUser, otherUser int64
	if err := database.pool.QueryRow(ctx,
		`INSERT INTO users (phone, name) VALUES ($1, '迁移重复通知用户') RETURNING id`,
		"1"+randomDigits(t, 10)).Scan(&dupUser); err != nil {
		t.Fatalf("seed duplicate notification user: %v", err)
	}
	if err := database.pool.QueryRow(ctx,
		`INSERT INTO users (phone, name) VALUES ($1, '迁移另一通知用户') RETURNING id`,
		"1"+randomDigits(t, 10)).Scan(&otherUser); err != nil {
		t.Fatalf("seed other notification user: %v", err)
	}
	if _, err := database.pool.Exec(ctx, `
		INSERT INTO notifications (user_id, kind, title, payload) VALUES
		  ($1, 'like', '最早重复项', '{"event_key":"dup:1"}'::jsonb),
		  ($1, 'like', '较晚重复项', '{"event_key":"dup:1"}'::jsonb),
		  ($1, 'like', '无key行一', '{}'::jsonb),
		  ($1, 'like', '无key行二', '{}'::jsonb),
		  ($2, 'like', '另一用户同key', '{"event_key":"dup:1"}'::jsonb)`,
		dupUser, otherUser); err != nil {
		t.Fatalf("seed duplicate notifications: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := database.Migrate(ctx, logger); err != nil {
		t.Fatalf("migrate v5 database: %v", err)
	}
	if got := migrationRecordName(t, ctx, database, 6); got != "weekly_recommendations_list" {
		t.Fatalf("migration 6 name = %q", got)
	}
	if got := migrationRecordName(t, ctx, database, 7); got != "id_card_hash" {
		t.Fatalf("migration 7 name = %q", got)
	}
	if got := migrationRecordName(t, ctx, database, 17); got != "data_consistency_guards" {
		t.Fatalf("migration 17 name = %q", got)
	}
	if got := migrationRecordName(t, ctx, database, 18); got != "recommendation_retention_vacuum" {
		t.Fatalf("migration 18 name = %q", got)
	}
	if got := migrationRecordName(t, ctx, database, 19); got != "weekly_recommendations_archive_owner" {
		t.Fatalf("migration 19 name = %q", got)
	}
	var archiveExists bool
	if err := database.pool.QueryRow(ctx,
		`SELECT to_regclass('public.weekly_recommendations_archive') IS NOT NULL`).Scan(&archiveExists); err != nil || !archiveExists {
		t.Fatalf("weekly_recommendations_archive exists=%v err=%v", archiveExists, err)
	}
	for _, name := range []string{
		"notifications_user_created_idx", "notifications_user_unread_idx", "likes_initiator_month_idx",
	} {
		var exists bool
		if err := database.pool.QueryRow(ctx,
			`SELECT to_regclass('public.' || $1) IS NOT NULL`, name).Scan(&exists); err != nil || exists {
			t.Fatalf("dropped index %s exists=%v err=%v", name, exists, err)
		}
	}
	for _, table := range []string{"profile_photos", "notifications", "sessions", "pii_rotation"} {
		var opts string
		if err := database.pool.QueryRow(ctx,
			`SELECT COALESCE(array_to_string(reloptions, ','), '') FROM pg_class WHERE relname = $1`, table).Scan(&opts); err != nil {
			t.Fatalf("read reloptions %s: %v", table, err)
		}
		if !strings.Contains(opts, "autovacuum_vacuum_scale_factor=0.05") ||
			!strings.Contains(opts, "autovacuum_vacuum_threshold=50") {
			t.Fatalf("%s reloptions = %q, want autovacuum 0.05/50", table, opts)
		}
	}

	exists, nullable := migrationColumnNullable(t, ctx, database,
		"weekly_recommendations", "target_user_id")
	if !exists || nullable {
		t.Fatalf("weekly_recommendations.target_user_id exists=%v nullable=%v", exists, nullable)
	}
	exists, _ = migrationColumnNullable(t, ctx, database, "users", "id_card_hash")
	if !exists {
		t.Fatal("users.id_card_hash missing after upgrade")
	}
	var uniqueIndexes int
	if err := database.pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_indexes
		  WHERE schemaname = 'public' AND tablename = 'weekly_recommendations'
		    AND indexname = 'weekly_recommendations_week_user_target_uidx'`).Scan(&uniqueIndexes); err != nil {
		t.Fatal(err)
	}
	if uniqueIndexes != 1 {
		t.Fatalf("weekly unique index count = %d", uniqueIndexes)
	}
	var primaryKey string
	if err := database.pool.QueryRow(ctx, `
		SELECT string_agg(a.attname, ',' ORDER BY k.ord)
		  FROM pg_constraint c
		  JOIN unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord) ON true
		  JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
		 WHERE c.conrelid = 'weekly_recommendations'::regclass AND c.contype = 'p'`).Scan(&primaryKey); err != nil {
		t.Fatal(err)
	}
	if primaryKey != "week,user_id,position" {
		t.Fatalf("weekly_recommendations primary key = %q", primaryKey)
	}

	// 0007: id_card_hash 唯一部分索引。
	if exists, unique := migrationIndexMeta(t, ctx, database, "users_id_card_hash_uidx"); !exists || !unique {
		t.Fatalf("users_id_card_hash_uidx exists=%v unique=%v", exists, unique)
	}

	// 0008–0010: 性能索引。
	for _, name := range []string{
		"likes_initiator_status_idx", "notifications_unread_idx", "users_card_pool_idx",
		"praises_active_initiator_idx", "praises_active_target_week_idx",
		"messages_target_active_idx", "signups_user_activity_idx",
		"notifications_user_created_id_idx",
		"profile_photos_media_idx", "likes_target_initiator_idx",
		"signups_activity_user_idx", "messages_author_target_idx",
	} {
		if exists, _ := migrationIndexMeta(t, ctx, database, name); !exists {
			t.Fatalf("migration 0008-0010 index %s missing", name)
		}
	}

	// 0011: 照片每日配额表。
	if !migrationTableExists(t, ctx, database, "photo_upload_daily") {
		t.Fatal("photo_upload_daily missing after upgrade")
	}
	for _, col := range []string{"user_id", "day", "used"} {
		if exists, _ := migrationColumnNullable(t, ctx, database, "photo_upload_daily", col); !exists {
			t.Fatalf("photo_upload_daily.%s missing", col)
		}
	}

	// 0012: 站点公开资产表。
	if !migrationTableExists(t, ctx, database, "site_assets") {
		t.Fatal("site_assets missing after upgrade")
	}
	for _, col := range []string{"key", "content_type", "byte_size", "data", "etag"} {
		if exists, _ := migrationColumnNullable(t, ctx, database, "site_assets", col); !exists {
			t.Fatalf("site_assets.%s missing", col)
		}
	}

	// 0013: 消息中心/广播表、列与索引。
	if exists, _ := migrationColumnNullable(t, ctx, database, "notifications", "cleared_at"); !exists {
		t.Fatal("notifications.cleared_at missing after upgrade")
	}
	for _, table := range []string{"message_reads", "broadcasts"} {
		if !migrationTableExists(t, ctx, database, table) {
			t.Fatalf("%s missing after upgrade", table)
		}
	}
	for _, col := range []string{"user_id", "message_id", "read_at"} {
		if exists, _ := migrationColumnNullable(t, ctx, database, "message_reads", col); !exists {
			t.Fatalf("message_reads.%s missing", col)
		}
	}
	for _, name := range []string{
		"notifications_user_feed_idx", "message_reads_message_idx",
		"messages_reply_to_idx", "broadcasts_media_idx", "broadcasts_created_idx",
	} {
		if exists, _ := migrationIndexMeta(t, ctx, database, name); !exists {
			t.Fatalf("migration 0013 index %s missing", name)
		}
	}

	// 0014: 隐私同意列。
	for _, col := range []string{"privacy_consent_at", "privacy_consent_version"} {
		if exists, _ := migrationColumnNullable(t, ctx, database, "users", col); !exists {
			t.Fatalf("users.%s missing after upgrade", col)
		}
	}

	// 0015: PII 轮换标记表。
	if !migrationTableExists(t, ctx, database, "pii_rotation") {
		t.Fatal("pii_rotation missing after upgrade")
	}

	// 0016: 人脸裁切边距列。
	for _, col := range []string{
		"face_margin_top", "face_margin_bottom", "face_margin_left", "face_margin_right",
	} {
		if exists, _ := migrationColumnNullable(t, ctx, database, "profile_photos", col); !exists {
			t.Fatalf("profile_photos.%s missing after upgrade", col)
		}
	}

	// 0017: event_key 去重清理 + 唯一索引；活动容量 NOT VALID CHECK。
	var dupCount int
	var dupTitle string
	if err := database.pool.QueryRow(ctx,
		`SELECT count(*), COALESCE(min(title), '') FROM notifications
		  WHERE user_id = $1 AND payload->>'event_key' = 'dup:1'`, dupUser).
		Scan(&dupCount, &dupTitle); err != nil {
		t.Fatal(err)
	}
	if dupCount != 1 || dupTitle != "最早重复项" {
		t.Fatalf("duplicate event_key cleanup count=%d title=%q, want 1/最早重复项", dupCount, dupTitle)
	}
	var noKeyCount int
	if err := database.pool.QueryRow(ctx,
		`SELECT count(*) FROM notifications
		  WHERE user_id = $1 AND NOT (payload ? 'event_key')`, dupUser).Scan(&noKeyCount); err != nil {
		t.Fatal(err)
	}
	if noKeyCount != 2 {
		t.Fatalf("notifications without event_key = %d, want 2", noKeyCount)
	}
	if exists, unique := migrationIndexMeta(t, ctx, database, "notifications_user_event_key_uidx"); !exists || !unique {
		t.Fatalf("notifications_user_event_key_uidx exists=%v unique=%v", exists, unique)
	}
	var eventKeyIndexDef string
	if err := database.pool.QueryRow(ctx,
		`SELECT indexdef FROM pg_indexes
		  WHERE schemaname = 'public' AND indexname = 'notifications_user_event_key_uidx'`).
		Scan(&eventKeyIndexDef); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(eventKeyIndexDef, "event_key") || !strings.Contains(eventKeyIndexDef, "UNIQUE") {
		t.Fatalf("unexpected event_key index definition: %s", eventKeyIndexDef)
	}
	if _, err := database.pool.Exec(ctx,
		`INSERT INTO notifications (user_id, kind, title, payload)
		 VALUES ($1, 'like', '迁移后重复', '{"event_key":"dup:1"}'::jsonb)`, dupUser); err == nil {
		t.Fatal("duplicate event_key insert succeeded after unique index")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			t.Fatalf("duplicate event_key insert err = %v, want 23505", err)
		}
	}
	if exists, validated := migrationConstraintValidated(t, ctx, database,
		"activities", "activities_signup_capacity_check"); !exists || validated {
		t.Fatalf("activities_signup_capacity_check exists=%v validated=%v, want exists/NOT VALID", exists, validated)
	}
	if _, err := database.pool.Exec(ctx,
		`INSERT INTO activities (activity_no, name, max_signup, current_signup)
		 VALUES ($1, '容量约束测试', 1, 2)`, "A-CHK-"+randomDigits(t, 8)); err == nil {
		t.Fatal("activities capacity constraint accepted current_signup > max_signup")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("activities capacity constraint err = %v, want 23514", err)
		}
	}

	// A second run is a no-op and must not rewrite history.
	if err := database.Migrate(ctx, logger); err != nil {
		t.Fatalf("rerun migrate: %v", err)
	}
}

// TestIntegrationMigrationDetectsRenamedVersion reproduces the historical
// numbering bug: an environment recorded version 6 as id_card_hash before
// 0006 was reused for the weekly list. The runner used to skip the new file
// silently and leave the schema without target_user_id; it must now fail loudly
// and point at the fix.
func TestIntegrationMigrationDetectsRenamedVersion(t *testing.T) {
	ctx, dsn := newMigrationTestDB(t)
	database, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open migration test database: %v", err)
	}
	t.Cleanup(database.Close)
	applyMigrationsThrough(t, ctx, database, 5)

	// The old numbering applied id_card_hash as both 0006 and 0007.
	if _, err := database.pool.Exec(ctx,
		`INSERT INTO schema_migrations (version, name) VALUES (6, 'id_card_hash'), (7, 'id_card_hash')`); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err = database.Migrate(ctx, logger)
	if err == nil {
		t.Fatal("migrate accepted version 6 recorded under a different name")
	}
	message := err.Error()
	for _, want := range []string{"id_card_hash", "weekly_recommendations_list", "dropdb"} {
		if !strings.Contains(message, want) {
			t.Fatalf("migration error %q does not mention %q", message, want)
		}
	}
	if exists, _ := migrationColumnNullable(t, ctx, database,
		"weekly_recommendations", "target_user_id"); exists {
		t.Fatal("mismatched migration still applied 0006")
	}
}
