package httpserver

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/7310C7310C/yixianqian/internal/db"
)

// GroupMemberView is one group member with a public profile link.
type GroupMemberView struct {
	ID          int64  `json:"id"`
	OpenID      string `json:"open_id"`
	UserID      string `json:"user_id"`
	Nickname    string `json:"nickname"`
	DisplayName string `json:"display_name"`
	Gender      string `json:"gender"`
	PhotoURL    string `json:"photo"`
	ProfileURL  string `json:"profile_url"`
}

func groupPhotoURL(mediaID string, thumb bool) string {
	if strings.TrimSpace(mediaID) == "" {
		return ""
	}
	path := "/cards/photo/" + url.PathEscape(mediaID)
	if thumb {
		path += "?size=thumb"
	}
	return path
}

func groupProfileURL(legacyID string, userID int64) string {
	if strings.TrimSpace(legacyID) != "" {
		return "/u/" + url.PathEscape(legacyID)
	}
	if userID > 0 {
		return "/u/" + strconv.FormatInt(userID, 10)
	}
	return ""
}

func buildGroupMemberView(member db.GroupMember) GroupMemberView {
	nickname := member.Nickname
	if nickname == "" {
		nickname = member.UserName
	}
	return GroupMemberView{
		ID:          member.UserID,
		OpenID:      legacyOpenID(member.LegacyOpenID, member.LegacyUserID, member.UserID),
		UserID:      member.LegacyUserID,
		Nickname:    nickname,
		DisplayName: member.DisplayName(),
		Gender:      member.Gender,
		PhotoURL:    groupPhotoURL(member.PhotoID, true),
		ProfileURL:  groupProfileURL(member.LegacyUserID, member.UserID),
	}
}

func buildGroupMemberViews(members []db.GroupMember) []GroupMemberView {
	out := make([]GroupMemberView, 0, len(members))
	for _, member := range members {
		out = append(out, buildGroupMemberView(member))
	}
	return out
}

// AdminGroupView is one full group in the management API.
type AdminGroupView struct {
	GroupID int               `json:"group_id"`
	Members []GroupMemberView `json:"members"`
}

// AdminGroupResultView is the management result payload.
type AdminGroupResultView struct {
	ActivityID  int64            `json:"activity_id"`
	ActivityNo  string           `json:"activity_no"`
	Name        string           `json:"name"`
	GroupStatus string           `json:"group_status"`
	Round       int              `json:"round"`
	Rounds      []int            `json:"rounds"`
	Groups      []AdminGroupView `json:"groups"`
}

func buildAdminGroupResultView(result db.AdminGroupResult) AdminGroupResultView {
	groups := make([]AdminGroupView, 0, len(result.Groups))
	for _, group := range result.Groups {
		groups = append(groups, AdminGroupView{
			GroupID: group.GroupID,
			Members: buildGroupMemberViews(group.Members),
		})
	}
	return AdminGroupResultView{
		ActivityID:  result.ActivityID,
		ActivityNo:  result.ActivityNo,
		Name:        result.ActivityName,
		GroupStatus: result.GroupStatus,
		Round:       result.Round,
		Rounds:      result.Rounds,
		Groups:      groups,
	}
}

// GroupPreviewView is the admin preview payload. Field names mirror the legacy
// management endpoint so clients can migrate without learning a new shape.
type GroupPreviewView struct {
	ActivityID           int64    `json:"activity_id"`
	ActivityNo           string   `json:"activity_no"`
	Name                 string   `json:"name"`
	GroupStatus          string   `json:"group_status"`
	Round                int      `json:"round"`
	MalesPerGroup        int      `json:"males_per_group"`
	FemalesPerGroup      int      `json:"females_per_group"`
	MaleCount            int      `json:"male_count"`
	FemaleCount          int      `json:"female_count"`
	CheckedInMaleCount   int      `json:"checked_in_male_count"`
	CheckedInFemaleCount int      `json:"checked_in_female_count"`
	ParticipantCount     int      `json:"participant_count"`
	SkippedNoGender      int      `json:"skipped_no_gender"`
	ExpectedGroups       int      `json:"expected_groups"`
	ExistingRounds       []int    `json:"existing_rounds"`
	ExistingRoundResults int      `json:"existing_round_results"`
	HistoricalResults    int      `json:"historical_results"`
	CanExecute           bool     `json:"can_execute"`
	Blockers             []string `json:"blockers"`
}

func buildGroupPreviewView(preview db.GroupPreview) GroupPreviewView {
	return GroupPreviewView{
		ActivityID:           preview.ActivityID,
		ActivityNo:           preview.ActivityNo,
		Name:                 preview.ActivityName,
		GroupStatus:          preview.GroupStatus,
		Round:                preview.Round,
		MalesPerGroup:        preview.MalesPerGroup,
		FemalesPerGroup:      preview.FemalesPerGroup,
		MaleCount:            preview.MaleCount,
		FemaleCount:          preview.FemaleCount,
		CheckedInMaleCount:   preview.CheckedInMaleCount,
		CheckedInFemaleCount: preview.CheckedInFemaleCount,
		ParticipantCount:     preview.ParticipantCount,
		SkippedNoGender:      preview.SkippedNoGender,
		ExpectedGroups:       preview.ExpectedGroups,
		ExistingRounds:       preview.ExistingRounds,
		ExistingRoundResults: preview.ExistingRoundResults,
		HistoricalResults:    preview.HistoricalResults,
		CanExecute:           preview.CanExecute,
		Blockers:             preview.Blockers,
	}
}

// GroupRunView is the run response payload.
type GroupRunView struct {
	ActivityID       int64            `json:"activity_id"`
	ActivityNo       string           `json:"activity_no"`
	Name             string           `json:"name"`
	Round            int              `json:"round"`
	MalesPerGroup    int              `json:"males_per_group"`
	FemalesPerGroup  int              `json:"females_per_group"`
	GroupCount       int              `json:"group_count"`
	ParticipantCount int              `json:"participant_count"`
	Groups           []AdminGroupView `json:"groups"`
}

func buildGroupRunView(result db.GroupRunResult) GroupRunView {
	groups := make([]AdminGroupView, 0, len(result.Groups))
	for _, group := range result.Groups {
		groups = append(groups, AdminGroupView{
			GroupID: group.GroupID,
			Members: buildGroupMemberViews(group.Members),
		})
	}
	return GroupRunView{
		ActivityID:       result.ActivityID,
		ActivityNo:       result.ActivityNo,
		Name:             result.ActivityName,
		Round:            result.Round,
		MalesPerGroup:    result.MalesPerGroup,
		FemalesPerGroup:  result.FemalesPerGroup,
		GroupCount:       result.GroupCount,
		ParticipantCount: result.ParticipantCount,
		Groups:           groups,
	}
}
