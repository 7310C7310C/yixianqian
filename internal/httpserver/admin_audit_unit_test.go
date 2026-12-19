package httpserver

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSanitizeAdminAuditCSVCell(t *testing.T) {
	cases := map[string]string{
		"":              "",
		"normal":        "normal",
		"=SUM(A1)":      "'=SUM(A1)",
		"+1+1":          "'+1+1",
		"-2+3":          "'-2+3",
		"@cmd":          "'@cmd",
		"\t=1+1":        "'\t=1+1",
		"\r=1+1":        "'\r=1+1",
		"  =leading":    "  =leading",
		`{"note":"ok"}`: `{"note":"ok"}`,
		"203.0.113.10":  "203.0.113.10",
		"张三":            "张三",
	}
	for input, want := range cases {
		if got := sanitizeAdminAuditCSVCell(input); got != want {
			t.Errorf("sanitizeAdminAuditCSVCell(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAdminAuditPageNumberCapped(t *testing.T) {
	cases := map[string]int{
		"":       1,
		"0":      1,
		"-3":     1,
		"abc":    1,
		"42":     42,
		"100000": 100000,
		"100001": 100000,
		"999999": 100000,
	}
	for raw, want := range cases {
		if got := adminAuditPageNumber(raw); got != want {
			t.Errorf("adminAuditPageNumber(%q) = %d, want %d", raw, got, want)
		}
	}
}

func TestParseAdminAuditFilterClipsLongValues(t *testing.T) {
	long := strings.Repeat("长", 200)
	req := httptest.NewRequest("GET", "/admin/audit?actor="+url.QueryEscape(long)+
		"&action="+url.QueryEscape("=cmd"+long)+"&target_id="+url.QueryEscape(long), nil)
	_, form, _ := parseAdminAuditFilter(req)
	for name, value := range map[string]string{
		"actor":     form.Actor,
		"action":    form.Action,
		"target_id": form.TargetID,
	} {
		if got := len([]rune(value)); got != adminAuditFilterMaxRune {
			t.Fatalf("%s rune length = %d, want %d", name, got, adminAuditFilterMaxRune)
		}
	}
}

func TestAdminAuditFilterSummaryHasNoValues(t *testing.T) {
	keys := adminAuditFilterSummary(adminAuditFilterForm{
		Actor: "13800000000", Action: "admin.user.approve", TargetID: "42", From: "2026-01-01",
	})
	joined := strings.Join(keys, ",")
	for _, want := range []string{"actor", "action", "target_id", "from"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("summary %v missing %q", keys, want)
		}
	}
	for _, forbidden := range []string{"13800000000", "admin.user.approve", "42", "2026-01-01"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("summary leaked filter value %q: %v", forbidden, keys)
		}
	}
}
