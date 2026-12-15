package httpserver

import (
	"math"
	"testing"

	"github.com/7310C7310C/yixianqian/internal/db"
)

func TestLegacyFaceItemMargins(t *testing.T) {
	value := func(v float64) *float64 { return &v }
	base := db.ProfilePhotoFace{
		MediaID: "m1", Checked: true, HasFace: true,
		CenterX: value(0.5), CenterY: value(0.4),
		BoxW: value(0.2), BoxH: value(0.3),
	}

	item, ok := legacyFaceItem(base).(map[string]any)
	if !ok {
		t.Fatal("checked face should render an object")
	}
	tb, _ := item["tb"].([]float64)
	lr, _ := item["lr"].([]float64)
	if len(tb) != 2 || tb[0] != 0 || tb[1] != 0 || len(lr) != 2 || lr[0] != 0 || lr[1] != 0 {
		t.Fatalf("nil margins tb/lr = %v/%v, want [0,0]/[0,0]", item["tb"], item["lr"])
	}

	base.MarginTop, base.MarginBottom = value(0.12), value(0.08)
	base.MarginLeft, base.MarginRight = value(0.05), value(0.15)
	item, ok = legacyFaceItem(base).(map[string]any)
	if !ok {
		t.Fatal("checked face with margins should render an object")
	}
	tb, _ = item["tb"].([]float64)
	lr, _ = item["lr"].([]float64)
	if len(tb) != 2 || math.Abs(tb[0]-0.12) > 1e-9 || math.Abs(tb[1]-0.08) > 1e-9 ||
		len(lr) != 2 || math.Abs(lr[0]-0.05) > 1e-9 || math.Abs(lr[1]-0.15) > 1e-9 {
		t.Fatalf("stored margins tb/lr = %v/%v", item["tb"], item["lr"])
	}

	if got := legacyFaceItem(db.ProfilePhotoFace{MediaID: "m2", Checked: true}); got != nil {
		t.Fatalf("no geometry should render nil, got %+v", got)
	}
	if got := legacyFaceItem(db.ProfilePhotoFace{MediaID: "m3"}); got != nil {
		t.Fatalf("unchecked should render nil, got %+v", got)
	}
}
