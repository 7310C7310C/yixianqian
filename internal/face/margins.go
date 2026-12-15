package face

import (
	"errors"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
)

const (
	// marginDarkThreshold 与 v1 一致：边缘行/列最大亮度 < 16 视为黑边。
	marginDarkThreshold = 16
	// marginMaxSideRatio 与 v1 一致：单侧黑边超过 45% 视为整体过暗，放弃该侧。
	marginMaxSideRatio = 0.45
)

// Margins 是照片上下左右黑边占原图尺寸的比例（0~1，四位小数）。
// 与 v1 faces.tb / faces.lr 对应：Top/Bottom 是 tb，Left/Right 是 lr。
type Margins struct {
	Top    float64
	Bottom float64
	Left   float64
	Right  float64
}

// Round4 按 v1 的存储/输出精度保留四位小数。
func Round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

// DetectMargins 从解码后的图片检测连续黑边比例，算法移植自 v1
// _detect_content_margins：逐行/逐列取最大亮度，< 16 视为黑边；上下/左右
// 从边缘向中间扫描，底部/右侧不越过顶部/左侧已扫过的区域；任一方向黑边
// 超 45% 视为整体过暗，放弃该侧（置 0）。无脸照片同样会得到边距。
func DetectMargins(img image.Image) Margins {
	if img == nil {
		return Margins{}
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return Margins{}
	}

	rowMax := make([]uint8, h)
	colMax := make([]uint8, w)
	switch src := img.(type) {
	case *image.Gray:
		for y := 0; y < h; y++ {
			off := src.PixOffset(bounds.Min.X, bounds.Min.Y+y)
			for x := 0; x < w; x++ {
				updateMarginMax(rowMax, colMax, y, x, src.Pix[off+x])
			}
		}
	case *image.Gray16:
		for y := 0; y < h; y++ {
			off := src.PixOffset(bounds.Min.X, bounds.Min.Y+y)
			for x := 0; x < w; x++ {
				updateMarginMax(rowMax, colMax, y, x, src.Pix[off+2*x])
			}
		}
	case *image.YCbCr:
		for y := 0; y < h; y++ {
			off := src.YOffset(bounds.Min.X, bounds.Min.Y+y)
			for x := 0; x < w; x++ {
				updateMarginMax(rowMax, colMax, y, x, src.Y[off+x])
			}
		}
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			off := src.PixOffset(bounds.Min.X, bounds.Min.Y+y)
			for x := 0; x < w; x++ {
				i := off + x*4
				lum := luminance8(src.Pix[i], src.Pix[i+1], src.Pix[i+2])
				updateMarginMax(rowMax, colMax, y, x, lum)
			}
		}
	case *image.RGBA:
		for y := 0; y < h; y++ {
			off := src.PixOffset(bounds.Min.X, bounds.Min.Y+y)
			for x := 0; x < w; x++ {
				i := off + x*4
				lum := rgbaLuminance(src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3])
				updateMarginMax(rowMax, colMax, y, x, lum)
			}
		}
	default:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				nc := color.NRGBAModel.Convert(img.At(bounds.Min.X+x, bounds.Min.Y+y)).(color.NRGBA)
				lum := luminance8(nc.R, nc.G, nc.B)
				updateMarginMax(rowMax, colMax, y, x, lum)
			}
		}
	}

	top := 0
	for top < h && rowMax[top] < marginDarkThreshold {
		top++
	}
	bottom := 0
	for bottom < h-top-1 && rowMax[h-1-bottom] < marginDarkThreshold {
		bottom++
	}
	left := 0
	for left < w && colMax[left] < marginDarkThreshold {
		left++
	}
	right := 0
	for right < w-left-1 && colMax[w-1-right] < marginDarkThreshold {
		right++
	}
	if float64(top) > float64(h)*marginMaxSideRatio {
		top = 0
	}
	if float64(bottom) > float64(h)*marginMaxSideRatio {
		bottom = 0
	}
	if float64(left) > float64(w)*marginMaxSideRatio {
		left = 0
	}
	if float64(right) > float64(w)*marginMaxSideRatio {
		right = 0
	}
	return Margins{
		Top:    Round4(float64(top) / float64(h)),
		Bottom: Round4(float64(bottom) / float64(h)),
		Left:   Round4(float64(left) / float64(w)),
		Right:  Round4(float64(right) / float64(w)),
	}
}

func updateMarginMax(rowMax, colMax []uint8, y, x int, lum uint8) {
	if lum > rowMax[y] {
		rowMax[y] = lum
	}
	if lum > colMax[x] {
		colMax[x] = lum
	}
}

// luminance8 使用标准 ITU-R 601-2 亮度权重（与 color.GrayModel 同系数）。
func luminance8(r, g, b uint8) uint8 {
	y := (19595*int(r) + 38470*int(g) + 7471*int(b) + 1<<15) >> 16
	if y > 255 {
		return 255
	}
	return uint8(y)
}

// rgbaLuminance 处理 Go RGBA 的预乘 alpha：不透明时直接取 RGB；透明像素
// 视为白色（上传管线会把透明区域填白，不应被误判为黑边）。
func rgbaLuminance(r, g, b, a uint8) uint8 {
	switch a {
	case 255:
		return luminance8(r, g, b)
	case 0:
		return 255
	default:
		unpremul := func(v uint8) uint8 {
			out := (int(v)*255 + int(a)/2) / int(a)
			if out > 255 {
				return 255
			}
			return uint8(out)
		}
		return luminance8(unpremul(r), unpremul(g), unpremul(b))
	}
}

// DetectMarginsFromFile 解码本地 JPEG/PNG 文件并检测黑边比例。错误信息不含
// 文件路径，调用方只记录固定告警，不阻断上传/回填。
func DetectMarginsFromFile(path string) (Margins, error) {
	f, err := os.Open(path)
	if err != nil {
		return Margins{}, errors.New("face: open image failed")
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return Margins{}, errors.New("face: decode image failed")
	}
	return DetectMargins(img), nil
}

// ApplyFaceBounds 按 v1 _analyze_photo 的规则限制黑边不得侵入人脸附近：
// 顶部黑边 ≤ max(0, 框顶 - 0.15*框高)，底部黑边 ≤ max(0, 1 - (框底 + 0.15*框高))；
// 框顶 = cy - 框高/2，框底 = cy + 框高/2。center/box 为相对原图比例
// （[cx, cy] / [w, h]）；无脸或几何无效时原样返回（仅做四位小数取整）。
func ApplyFaceBounds(m Margins, center, box []float64) Margins {
	out := Margins{
		Top:    Round4(m.Top),
		Bottom: Round4(m.Bottom),
		Left:   Round4(m.Left),
		Right:  Round4(m.Right),
	}
	if len(center) != 2 || len(box) != 2 {
		return out
	}
	boxH := box[1]
	if boxH <= 0 || math.IsNaN(boxH) || math.IsInf(boxH, 0) ||
		math.IsNaN(center[1]) || math.IsInf(center[1], 0) {
		return out
	}
	boxTop := center[1] - boxH/2
	boxBottom := center[1] + boxH/2
	maxTop := math.Max(0, boxTop-0.15*boxH)
	maxBottom := math.Max(0, 1-(boxBottom+0.15*boxH))
	if out.Top > maxTop {
		out.Top = Round4(maxTop)
	}
	if out.Bottom > maxBottom {
		out.Bottom = Round4(maxBottom)
	}
	return out
}
