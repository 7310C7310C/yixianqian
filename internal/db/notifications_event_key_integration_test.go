package db

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func insertNotificationTestRow(t *testing.T, d *DB, ctx context.Context,
	userID int64, kind, eventKey string, payload map[string]any) error {
	t.Helper()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := insertNotificationTx(ctx, tx, userID, kind, "通知标题", "通知正文", "/app", payload, eventKey); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func TestIntegrationNotificationEventKeyUnique(t *testing.T) {
	d, ctx := openSocialTestDB(t)
	user := createSocialFixtureUser(t, d, ctx, socialFixtureOpts{})
	other := createSocialFixtureUser(t, d, ctx, socialFixtureOpts{})
	key := "evt-" + randomDigits(t, 10)

	// 调用方没把 event_key 写进 payload 时也必须落库（唯一索引依赖它）。
	if err := insertNotificationTestRow(t, d, ctx, user, "like", key,
		map[string]any{"marker": "auto"}); err != nil {
		t.Fatalf("insert first event notification: %v", err)
	}
	var storedKey, marker string
	if err := d.pool.QueryRow(ctx,
		`SELECT COALESCE(payload->>'event_key', ''), COALESCE(payload->>'marker', '')
		   FROM notifications WHERE user_id = $1 AND kind = 'like'`, user).
		Scan(&storedKey, &marker); err != nil {
		t.Fatal(err)
	}
	if storedKey != key || marker != "auto" {
		t.Fatalf("stored payload event_key=%q marker=%q, want %q/auto", storedKey, marker, key)
	}

	// 同一事务内重复插入同 key 只保留第一行。
	if err := insertNotificationTestRow(t, d, ctx, user, "like", key,
		map[string]any{"marker": "second"}); err != nil {
		t.Fatalf("duplicate insert should be ignored, err=%v", err)
	}
	countForKey := func(userID int64) int {
		t.Helper()
		var n int
		if err := d.pool.QueryRow(ctx,
			`SELECT count(*) FROM notifications
			  WHERE user_id = $1 AND payload->>'event_key' = $2`, userID, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := countForKey(user); n != 1 {
		t.Fatalf("rows for key = %d, want 1", n)
	}

	// 并发插入同 user + event_key：唯一索引 + ON CONFLICT 只留 1 行。
	concurrentKey := "evt-concurrent-" + randomDigits(t, 10)
	const workers = 8
	start := make(chan struct{})
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errCh <- insertNotificationTestRow(t, d, context.Background(), user,
				"like", concurrentKey, map[string]any{"concurrent": true})
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent notification insert: %v", err)
		}
	}
	var concurrentCount int
	if err := d.pool.QueryRow(ctx,
		`SELECT count(*) FROM notifications
		  WHERE user_id = $1 AND payload->>'event_key' = $2`, user, concurrentKey).
		Scan(&concurrentCount); err != nil {
		t.Fatal(err)
	}
	if concurrentCount != 1 {
		t.Fatalf("concurrent event_key rows = %d, want 1", concurrentCount)
	}

	// 唯一性是 per-user：另一用户同 key 可以插入。
	if err := insertNotificationTestRow(t, d, ctx, other, "like", key, nil); err != nil {
		t.Fatalf("other user same event_key: %v", err)
	}
	if n := countForKey(other); n != 1 {
		t.Fatalf("other user key rows = %d, want 1", n)
	}

	// 没有 event_key（NULL）的通知允许多行。
	for i := 0; i < 2; i++ {
		if err := insertNotificationTestRow(t, d, ctx, user, "plain", "",
			map[string]any{"plain": i}); err != nil {
			t.Fatalf("null event_key insert %d: %v", i, err)
		}
	}
	var nullCount int
	if err := d.pool.QueryRow(ctx,
		`SELECT count(*) FROM notifications
		  WHERE user_id = $1 AND kind = 'plain' AND payload->>'event_key' IS NULL`, user).
		Scan(&nullCount); err != nil {
		t.Fatal(err)
	}
	if nullCount != 2 {
		t.Fatalf("null event_key rows = %d, want 2", nullCount)
	}

	// 直接对唯一约束做冲突探测：重复 key 插入（不带 ON CONFLICT）应报 23505。
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx,
		`INSERT INTO notifications (user_id, kind, title, body, payload)
		 VALUES ($1, 'like', '直接冲突', '', jsonb_build_object('event_key', $2::text))`,
		user, key)
	if err == nil {
		t.Fatal("direct duplicate event_key insert succeeded")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("direct duplicate event_key err = %v, want 23505", err)
	}
}
