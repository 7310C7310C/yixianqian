package httpserver

import (
	"github.com/7310C7310C/yixianqian/internal/activityview"
	"github.com/7310C7310C/yixianqian/internal/db"
)

// ActivityView is the compatibility alias for the activityview projection.
type ActivityView = activityview.ActivityView

// The wrappers below keep the historical httpserver call sites stable after
// the pure projection/rules moved to internal/activityview.

// activityView builds the user-facing projection at the request clock. The
// stored status may lag behind end_at until the hourly close job runs, so the
// view derives the ended state from the schedule itself.
func (a *App) activityView(activity db.Activity) ActivityView {
	return activityview.BuildActivityView(activity, a.clock.Now())
}

func applySignupToView(v *ActivityView, status string, attendance db.Attendance) {
	activityview.ApplySignupToView(v, status, attendance)
}

func activityGateMessage(kind, status string) string {
	return activityview.ActivityGateMessage(kind, status)
}

func activityViewGateCode(kind, status string) string {
	return activityview.ActivityViewGateCode(kind, status)
}
