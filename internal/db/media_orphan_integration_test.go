package db

import (
	"context"
	"testing"
	"time"
)

// TestIntegrationMediaOrphans covers the offline cleanup queries: only rows
// without profile, activity-poster or broadcast references are listed, counted
// and deleted, and every DELETE re-checks those references.
func TestIntegrationMediaOrphans(t *testing.T) {
	database, ctx := openActivitiesTestDB(t)
	user := profileTestUser(t, ctx, database, "U-ORPHAN")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = database.pool.Exec(cleanupCtx, `DELETE FROM users WHERE id = $1`, user.ID)
	})

	orphanOld := profileTestMedia(t, ctx, database, user.ID)
	orphanYoung := profileTestMedia(t, ctx, database, user.ID)
	photoRef := profileTestMedia(t, ctx, database, user.ID)
	posterRef := profileTestMedia(t, ctx, database, user.ID)
	broadcastRef := profileTestMedia(t, ctx, database, user.ID)

	if _, err := database.pool.Exec(ctx,
		`INSERT INTO profile_photos (user_id, media_id, sort_order)
		 VALUES ($1, $2, 0)`, user.ID, photoRef.ID); err != nil {
		t.Fatalf("attach photo reference: %v", err)
	}

	activityNo := "A-ORPHAN-" + randomDigits(t, 10)
	var activityID int64
	if err := database.pool.QueryRow(ctx,
		`INSERT INTO activities (activity_no, name, poster_media_id)
		 VALUES ($1, '孤儿媒体测试', $2) RETURNING id`,
		activityNo, posterRef.ID).Scan(&activityID); err != nil {
		t.Fatalf("create activity reference: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = database.pool.Exec(cleanupCtx, `DELETE FROM activities WHERE id = $1`, activityID)
	})
	var broadcastID int64
	if err := database.pool.QueryRow(ctx,
		`INSERT INTO broadcasts (title, media_id) VALUES ($1, $2) RETURNING id`,
		"孤儿媒体测试", broadcastRef.ID).Scan(&broadcastID); err != nil {
		t.Fatalf("create broadcast reference: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = database.pool.Exec(cleanupCtx, `DELETE FROM broadcasts WHERE id = $1`, broadcastID)
	})

	old := time.Now().Add(-48 * time.Hour)
	for _, id := range []string{orphanOld.ID, photoRef.ID, posterRef.ID, broadcastRef.ID} {
		if _, err := database.pool.Exec(ctx,
			`UPDATE media SET created_at = $2 WHERE id = $1`, id, old); err != nil {
			t.Fatalf("age media %s: %v", id, err)
		}
	}

	cutoff := time.Now().Add(-24 * time.Hour)
	list, err := database.ListOrphanMedia(ctx, cutoff, 0)
	if err != nil {
		t.Fatalf("list orphans: %v", err)
	}
	got := make(map[string]bool, len(list))
	for i, m := range list {
		got[m.ID] = true
		if i == 0 {
			continue
		}
		prev := list[i-1]
		if m.CreatedAt.Before(prev.CreatedAt) ||
			(m.CreatedAt.Equal(prev.CreatedAt) && m.ID < prev.ID) {
			t.Fatalf("orphan list not ordered at %d: %+v then %+v", i, prev, m)
		}
	}
	if !got[orphanOld.ID] {
		t.Fatalf("old orphan %s missing from list", orphanOld.ID)
	}
	for _, id := range []string{orphanYoung.ID, photoRef.ID, posterRef.ID, broadcastRef.ID} {
		if got[id] {
			t.Fatalf("media %s must not be listed as orphan", id)
		}
	}

	count, err := database.CountOrphanMedia(ctx, cutoff)
	if err != nil {
		t.Fatalf("count orphans: %v", err)
	}
	if count != len(list) {
		t.Fatalf("CountOrphanMedia = %d, list length = %d", count, len(list))
	}

	limited, err := database.ListOrphanMedia(ctx, cutoff, 1)
	if err != nil {
		t.Fatalf("list orphans with limit: %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("limit=1 returned %d rows", len(limited))
	}

	removed, err := database.DeleteOrphanMedia(ctx, orphanOld.ID)
	if err != nil || !removed {
		t.Fatalf("delete orphan = removed %v err %v", removed, err)
	}
	if removed, err := database.DeleteOrphanMedia(ctx, orphanOld.ID); err != nil || removed {
		t.Fatalf("delete missing orphan = removed %v err %v", removed, err)
	}

	// A row that gained a reference after listing must survive DELETE. Exercise
	// each of the three reference tables, then remove the reference and retry.
	guardCases := []struct {
		name string
		ref  func(mediaID string) (cleanup func())
	}{
		{
			name: "profile",
			ref: func(mediaID string) func() {
				if _, err := database.pool.Exec(ctx,
					`INSERT INTO profile_photos (user_id, media_id, sort_order)
					 VALUES ($1, $2, 1)`, user.ID, mediaID); err != nil {
					t.Fatalf("guard profile reference: %v", err)
				}
				return func() {
					if _, err := database.pool.Exec(ctx,
						`DELETE FROM profile_photos WHERE user_id = $1 AND media_id = $2`,
						user.ID, mediaID); err != nil {
						t.Fatalf("remove guard profile reference: %v", err)
					}
				}
			},
		},
		{
			name: "activity",
			ref: func(mediaID string) func() {
				var id int64
				if err := database.pool.QueryRow(ctx,
					`INSERT INTO activities (activity_no, name, poster_media_id)
					 VALUES ($1, '孤儿媒体守卫', $2) RETURNING id`,
					"A-ORPHAN-GUARD-"+randomDigits(t, 10), mediaID).Scan(&id); err != nil {
					t.Fatalf("guard activity reference: %v", err)
				}
				return func() {
					if _, err := database.pool.Exec(ctx,
						`DELETE FROM activities WHERE id = $1`, id); err != nil {
						t.Fatalf("remove guard activity reference: %v", err)
					}
				}
			},
		},
		{
			name: "broadcast",
			ref: func(mediaID string) func() {
				var id int64
				if err := database.pool.QueryRow(ctx,
					`INSERT INTO broadcasts (title, media_id) VALUES ($1, $2) RETURNING id`,
					"孤儿媒体守卫", mediaID).Scan(&id); err != nil {
					t.Fatalf("guard broadcast reference: %v", err)
				}
				return func() {
					if _, err := database.pool.Exec(ctx,
						`DELETE FROM broadcasts WHERE id = $1`, id); err != nil {
						t.Fatalf("remove guard broadcast reference: %v", err)
					}
				}
			},
		},
	}
	for _, tc := range guardCases {
		guarded := profileTestMedia(t, ctx, database, user.ID)
		cleanup := tc.ref(guarded.ID)
		if removed, err := database.DeleteOrphanMedia(ctx, guarded.ID); err != nil || removed {
			t.Fatalf("%s guard: delete = removed %v err %v", tc.name, removed, err)
		}
		cleanup()
		removed, err := database.DeleteOrphanMedia(ctx, guarded.ID)
		if err != nil || !removed {
			t.Fatalf("%s guard: retry delete = removed %v err %v", tc.name, removed, err)
		}
	}

	var rows int
	if err := database.pool.QueryRow(ctx,
		`SELECT count(*) FROM media WHERE id = $1`, orphanOld.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("deleted orphan row still present: %d", rows)
	}
}
