package httpserver

import (
	"fmt"
	"strings"
	"time"

	"github.com/7310C7310C/yixianqian/internal/db"
)

// profileDisplayZone keeps rendered timestamps stable regardless of the host
// timezone. The product is used in China (UTC+8).
var profileDisplayZone = time.FixedZone("CST", 8*3600)

func profileBirthdayShort(t *time.Time) string {
	if t == nil {
		return ""
	}
	return fmt.Sprintf("%02d-%d", t.Year()%100, int(t.Month()))
}

func profileTimeValue(t time.Time) string {
	return t.In(profileDisplayZone).Format("2006-01-02 15:04")
}

func profileRegisteredAt(p db.Profile) *time.Time {
	if p.RegisteredAt != nil {
		return p.RegisteredAt
	}
	return &p.CreatedAt
}

func profileSelectWithNote(value, noteHave, noteNone string) string {
	if value == "" {
		return ""
	}
	note := noteNone
	if value == "有" {
		note = noteHave
	}
	note = strings.TrimSpace(note)
	if note == "" {
		return value
	}
	return value + " · " + note
}

func profileUpdateFieldNames(upd db.ProfileUpdate) []string {
	var names []string
	add := func(name string, present bool) {
		if present {
			names = append(names, name)
		}
	}
	add("nickname", upd.Nickname != nil)
	add("height_cm", upd.HeightCM != nil)
	add("birthday", upd.Birthday != nil)
	add("education", upd.Education != nil)
	add("city", upd.City != nil)
	add("church", upd.Church != nil)
	add("church_group", upd.ChurchGroup != nil)
	add("church_location", upd.ChurchLocation != nil)
	add("native_place", upd.NativePlace != nil)
	add("industry", upd.Industry != nil)
	add("position", upd.Position != nil)
	add("income", upd.Income != nil)
	add("house", upd.House != nil)
	add("driving", upd.Driving != nil)
	add("personality", upd.Personality != nil)
	add("family", upd.Family != nil)
	add("live_with_parents", upd.LiveWithParents != nil)
	add("partner_criteria", upd.PartnerCriteria != nil)
	add("self_traits", upd.SelfTraits != nil)
	add("self_hobbies", upd.SelfHobbies != nil)
	add("self_sports", upd.SelfSports != nil)
	add("mbti", upd.MBTI != nil)
	add("partner_traits", upd.PartnerTraits != nil)
	add("partner_hobbies", upd.PartnerHobbies != nil)
	add("partner_sports", upd.PartnerSports != nil)
	add("wechat", upd.Wechat != nil)
	add("phone", upd.Phone != nil)
	return names
}
