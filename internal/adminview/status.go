package adminview

import "github.com/7310C7310C/yixianqian/internal/db"

// ActivityStatusDraft is kept for activities created as drafts by the previous
// admin.
const ActivityStatusDraft = "草稿"

// ActivityStatuses is the complete editable status set. The DB constants are
// the source of truth; 草稿 is kept for activities created as drafts by the
// previous admin. Callers must not mutate the slice.
var ActivityStatuses = []string{
	db.ActivityStatusOpen,
	db.ActivityStatusNotStarted,
	db.ActivityStatusFull,
	db.ActivityStatusFinished,
	db.ActivityStatusCancelled,
	ActivityStatusDraft,
}

// ActivityStatusKnown reports whether status is in ActivityStatuses.
func ActivityStatusKnown(status string) bool {
	return containsString(ActivityStatuses, status)
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
