package face

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fillRect(img interface {
	Set(x, y int, c color.Color)
}, r image.Rectangle, c color.Color) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.Set(x, y, c)
		}
	}
}

func whiteNRGBA(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	fillRect(img, img.Bounds(), color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	return img
}

func assertMarginsNear(t *testing.T, got Margins, want Margins, tol float64) {
	t.Helper()
	if math.Abs(got.Top-want.Top) > tol || math.Abs(got.Bottom-want.Bottom) > tol ||
		math.Abs(got.Left-want.Left) > tol || math.Abs(got.Right-want.Right) > tol {
		t.Fatalf("margins = %+v, want %+v (tol %g)", got, want, tol)
	}
}

func TestDetectMarginsBars(t *testing.T) {
	black := color.NRGBA{R: 0, G: 0, B: 0, A: 255}
	img := whiteNRGBA(100, 100)
	fillRect(img, image.Rect(0, 0, 100, 10), black)   // top 10%
	fillRect(img, image.Rect(0, 80, 100, 100), black) // bottom 20%
	fillRect(img, image.Rect(0, 0, 5, 100), black)    // left 5%
	fillRect(img, image.Rect(85, 0, 100, 100), black) // right 15%
	want := Margins{Top: 0.1, Bottom: 0.2, Left: 0.05, Right: 0.15}
	assertMarginsNear(t, DetectMargins(img), want, 0.0001)

	// RGBA 走独立快速路径；不透明像素应与 NRGBA 结果一致。
	rgba := image.NewRGBA(image.Rect(0, 0, 100, 100))
	fillRect(rgba, rgba.Bounds(), color.RGBA{R: 255, G: 255, B: 255, A: 255})
	blackRGBA := color.RGBA{A: 255}
	fillRect(rgba, image.Rect(0, 0, 100, 10), blackRGBA)
	fillRect(rgba, image.Rect(0, 80, 100, 100), blackRGBA)
	fillRect(rgba, image.Rect(0, 0, 5, 100), blackRGBA)
	fillRect(rgba, image.Rect(85, 0, 100, 100), blackRGBA)
	assertMarginsNear(t, DetectMargins(rgba), want, 0.0001)

	// Paletted 走通用 color 路径。
	pal := color.Palette{color.NRGBA{R: 255, G: 255, B: 255, A: 255}, color.NRGBA{A: 255}}
	paletted := image.NewPaletted(image.Rect(0, 0, 100, 100), pal)
	for i := range paletted.Pix {
		paletted.Pix[i] = 0
	}
	fillRect(paletted, image.Rect(0, 0, 100, 10), pal[1])
	fillRect(paletted, image.Rect(0, 80, 100, 100), pal[1])
	fillRect(paletted, image.Rect(0, 0, 5, 100), pal[1])
	fillRect(paletted, image.Rect(85, 0, 100, 100), pal[1])
	assertMarginsNear(t, DetectMargins(paletted), want, 0.0001)
}

func TestDetectMarginsIgnoresSideOver45Percent(t *testing.T) {
	black := color.NRGBA{A: 255}
	cases := []struct {
		name string
		bar  image.Rectangle
	}{
		{"top", image.Rect(0, 0, 100, 50)},
		{"bottom", image.Rect(0, 50, 100, 100)},
		{"left", image.Rect(0, 0, 50, 100)},
		{"right", image.Rect(50, 0, 100, 100)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img := whiteNRGBA(100, 100)
			fillRect(img, tc.bar, black)
			assertMarginsNear(t, DetectMargins(img), Margins{}, 0.0001)
		})
	}

	// 恰好 45% 不放弃。
	img := whiteNRGBA(100, 100)
	fillRect(img, image.Rect(0, 0, 100, 45), black)
	assertMarginsNear(t, DetectMargins(img), Margins{Top: 0.45}, 0.0001)
}

func TestDetectMarginsThresholdAndZeroImages(t *testing.T) {
	// 最大亮度 < 16 才算黑边；15 暗、16 亮。
	gray := image.NewGray(image.Rect(0, 0, 20, 10))
	for y := 0; y < 10; y++ {
		v := uint8(16)
		if y < 2 {
			v = 15
		}
		for x := 0; x < 20; x++ {
			gray.SetGray(x, y, color.Gray{Y: v})
		}
	}
	assertMarginsNear(t, DetectMargins(gray), Margins{Top: 0.2}, 0.0001)

	white := whiteNRGBA(40, 30)
	assertMarginsNear(t, DetectMargins(white), Margins{}, 0.0001)

	allBlack := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	assertMarginsNear(t, DetectMargins(allBlack), Margins{}, 0.0001)

	if got := DetectMargins(nil); got != (Margins{}) {
		t.Fatalf("nil image margins = %+v, want zero", got)
	}
	if got := DetectMargins(image.NewNRGBA(image.Rect(0, 0, 0, 0))); got != (Margins{}) {
		t.Fatalf("empty image margins = %+v, want zero", got)
	}
}

func TestApplyFaceBounds(t *testing.T) {
	base := Margins{Top: 0.35, Bottom: 0.35, Left: 0.1, Right: 0.1}
	// 框高 0.2，中心 0.4：框顶 0.3、框底 0.5；顶上限 0.3-0.03=0.27，底上限 1-(0.5+0.03)=0.47。
	got := ApplyFaceBounds(base, []float64{0.5, 0.4}, []float64{0.2, 0.2})
	assertMarginsNear(t, got, Margins{Top: 0.27, Bottom: 0.35, Left: 0.1, Right: 0.1}, 0.0001)

	// 中心 0.6：框顶 0.5、框底 0.7；顶上限 0.47，底上限 1-(0.7+0.03)=0.27。
	got = ApplyFaceBounds(base, []float64{0.5, 0.6}, []float64{0.2, 0.2})
	assertMarginsNear(t, got, Margins{Top: 0.35, Bottom: 0.27, Left: 0.1, Right: 0.1}, 0.0001)

	// 框顶/框底超出 0 或 1 时上限 clamp 到 0。
	got = ApplyFaceBounds(base, []float64{0.5, 0.05}, []float64{0.2, 0.2})
	assertMarginsNear(t, got, Margins{Top: 0, Bottom: 0.35, Left: 0.1, Right: 0.1}, 0.0001)
	got = ApplyFaceBounds(base, []float64{0.5, 0.95}, []float64{0.2, 0.2})
	assertMarginsNear(t, got, Margins{Top: 0.35, Bottom: 0, Left: 0.1, Right: 0.1}, 0.0001)

	// 无脸或以 0/非法几何时只保留边距并取整，不丢弃无脸照片的边距。
	if got := ApplyFaceBounds(Margins{Top: 0.123456, Bottom: 0.2, Left: 0.00004, Right: 0.1}, nil, nil); got != (Margins{Top: 0.1235, Bottom: 0.2, Left: 0, Right: 0.1}) {
		t.Fatalf("no-face margins = %+v", got)
	}
	if got := ApplyFaceBounds(base, []float64{0.5, 0.5}, []float64{0.2, 0}); got != (Margins{Top: 0.35, Bottom: 0.35, Left: 0.1, Right: 0.1}) {
		t.Fatalf("zero box margins = %+v", got)
	}
}

func TestDetectMarginsFromFile(t *testing.T) {
	black := color.NRGBA{A: 255}
	img := whiteNRGBA(80, 80)
	fillRect(img, image.Rect(0, 0, 80, 10), black)
	fillRect(img, image.Rect(0, 70, 80, 80), black)
	fillRect(img, image.Rect(0, 0, 10, 80), black)
	fillRect(img, image.Rect(70, 0, 80, 80), black)

	dir := t.TempDir()
	pngPath := filepath.Join(dir, "margins.png")
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pngPath, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := DetectMarginsFromFile(pngPath)
	if err != nil {
		t.Fatalf("png detect: %v", err)
	}
	assertMarginsNear(t, got, Margins{Top: 0.125, Bottom: 0.125, Left: 0.125, Right: 0.125}, 0.0001)

	jpgImg := whiteNRGBA(100, 100)
	fillRect(jpgImg, image.Rect(0, 0, 100, 20), black)
	fillRect(jpgImg, image.Rect(0, 80, 100, 100), black)
	fillRect(jpgImg, image.Rect(0, 0, 20, 100), black)
	fillRect(jpgImg, image.Rect(80, 0, 100, 100), black)
	jpgPath := filepath.Join(dir, "margins.jpg")
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, jpgImg, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jpgPath, jpgBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = DetectMarginsFromFile(jpgPath)
	if err != nil {
		t.Fatalf("jpeg detect: %v", err)
	}
	assertMarginsNear(t, got, Margins{Top: 0.2, Bottom: 0.2, Left: 0.2, Right: 0.2}, 0.05)

	badPath := filepath.Join(dir, "bad.jpg")
	if err := os.WriteFile(badPath, []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = DetectMarginsFromFile(badPath)
	if err == nil {
		t.Fatal("corrupt image should fail")
	}
	if got != (Margins{}) {
		t.Fatalf("corrupt image margins = %+v, want zero", got)
	}
	if strings.Contains(err.Error(), badPath) {
		t.Fatalf("error must not leak path: %v", err)
	}
	if _, err := DetectMarginsFromFile(filepath.Join(dir, "missing.png")); err == nil {
		t.Fatal("missing file should fail")
	}
}
