package db

import (
	"errors"
	"sync"
	"testing"
)

// TestIntegrationGroupSelectLockedAfterResults covers the race/lock fix:
// selections are stored under the activity lock, locked once results exist
// (including RunGrouping output), and concurrent submits leave one coherent row.
func TestIntegrationGroupSelectLockedAfterResults(t *testing.T) {
	database, pool, ctx := setupGroupingDB(t)
	activity := createGroupActivity(t, ctx, pool, false, 1, 1)

	males := make([]User, 0, 7)
	females := make([]User, 0, 7)
	for i := 0; i < 7; i++ {
		male := createGroupUser(t, ctx, database, pool, "GRP-LCK-M"+randomDigits(t, 4), "男性")
		female := createGroupUser(t, ctx, database, pool, "GRP-LCK-F"+randomDigits(t, 4), "女性")
		males = append(males, male)
		females = append(females, female)
		addGroupSignup(t, ctx, pool, activity.ID, male.ID, SignupStatusSigned, AttendanceOnTime)
		addGroupSignup(t, ctx, pool, activity.ID, female.ID, SignupStatusSigned, AttendanceOnTime)
	}
	maleIDs := make([]int64, 0, len(males))
	for _, male := range males {
		maleIDs = append(maleIDs, male.ID)
	}
	femaleIDs := make([]int64, 0, len(females))
	for _, female := range females {
		femaleIDs = append(femaleIDs, female.ID)
	}
	viewer := females[0]
	for _, female := range females[1:] {
		addGroupSelection(t, ctx, pool, activity.ID, female.ID, "女性", maleIDs)
	}
	for _, male := range males {
		addGroupSelection(t, ctx, pool, activity.ID, male.ID, "男性", femaleIDs)
	}

	selection, err := database.SelectGroupChoices(ctx, viewer.ID, activity.ActivityNo, maleIDs)
	if err != nil {
		t.Fatalf("select before run: %v", err)
	}
	if selection.Round != 1 || len(selection.Choices) != 7 {
		t.Fatalf("selection before run = %+v", selection)
	}
	run, err := database.RunGrouping(ctx, activity.ActivityNo, 1, 0, 0)
	if err != nil {
		t.Fatalf("run grouping: %v", err)
	}
	if run.Round != 1 || run.GroupCount != 7 {
		t.Fatalf("run grouping = %+v", run)
	}

	reversed := make([]int64, len(maleIDs))
	for i := range maleIDs {
		reversed[i] = maleIDs[len(maleIDs)-1-i]
	}
	if _, err := database.SelectGroupChoices(ctx, viewer.ID, activity.ActivityNo, reversed); !errors.Is(err, ErrGroupAlreadyDone) {
		t.Fatalf("select after grouping err = %v, want ErrGroupAlreadyDone", err)
	} else if !errors.Is(err, ErrActivityNotOpen) {
		t.Fatalf("select after grouping err = %v, want mapped ErrActivityNotOpen too", err)
	}
	var rawChoices []byte
	var storedRound int
	if err := pool.QueryRow(ctx,
		`SELECT choices, round FROM group_selections WHERE activity_id = $1 AND selector_id = $2`,
		activity.ID, viewer.ID).Scan(&rawChoices, &storedRound); err != nil {
		t.Fatal(err)
	}
	storedChoices, err := decodeChoiceIDs(rawChoices)
	if err != nil {
		t.Fatal(err)
	}
	if len(storedChoices) != len(maleIDs) || storedRound != 1 {
		t.Fatalf("stored selection after rejected resubmit = %v round=%d", storedChoices, storedRound)
	}
	for i := range maleIDs {
		if storedChoices[i] != maleIDs[i] {
			t.Fatalf("choices changed after rejected resubmit: %v, want %v", storedChoices, maleIDs)
		}
	}

	// group_status='已完成' 即使结果表被手工清空也必须拒绝。
	statusLocked := createGroupActivity(t, ctx, pool, false, 1, 1)
	if _, err := pool.Exec(ctx,
		`UPDATE activities SET group_status = '已完成' WHERE id = $1`, statusLocked.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SelectGroupChoices(ctx, viewer.ID, statusLocked.ActivityNo, maleIDs); !errors.Is(err, ErrGroupSelectionClosed) {
		t.Fatalf("select on completed status err = %v, want ErrGroupSelectionClosed", err)
	}

	// 并发两个不同志愿提交：锁内串行执行，最终只有一行且内容必须是某一次完整提交。
	concurrent := createGroupActivity(t, ctx, pool, false, 1, 1)
	addGroupSignup(t, ctx, pool, concurrent.ID, viewer.ID, SignupStatusSigned, AttendanceOnTime)
	for _, male := range males {
		addGroupSignup(t, ctx, pool, concurrent.ID, male.ID, SignupStatusSigned, AttendanceOnTime)
	}
	choicesA := append([]int64(nil), maleIDs...)
	choicesB := append([]int64(nil), reversed...)
	start := make(chan struct{})
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	for _, choices := range [][]int64{choicesA, choicesB} {
		wg.Add(1)
		go func(list []int64) {
			defer wg.Done()
			<-start
			_, err := database.SelectGroupChoices(ctx, viewer.ID, concurrent.ActivityNo, list)
			errCh <- err
		}(choices)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent select: %v", err)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM group_selections WHERE activity_id = $1 AND selector_id = $2`,
		concurrent.ID, viewer.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("concurrent selection rows = %d, want 1", rows)
	}
	if err := pool.QueryRow(ctx,
		`SELECT choices, round FROM group_selections WHERE activity_id = $1 AND selector_id = $2`,
		concurrent.ID, viewer.ID).Scan(&rawChoices, &storedRound); err != nil {
		t.Fatal(err)
	}
	finalChoices, err := decodeChoiceIDs(rawChoices)
	if err != nil {
		t.Fatal(err)
	}
	same := func(a, b []int64) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}
	if len(finalChoices) != 7 || storedRound != 1 || (!same(finalChoices, choicesA) && !same(finalChoices, choicesB)) {
		t.Fatalf("concurrent final selection = %v round=%d, want one complete submission", finalChoices, storedRound)
	}
}
