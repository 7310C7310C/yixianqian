package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// ErrWebPUnavailable means WEBP_ENABLED is off or the configured cwebp
	// binary is missing. Callers keep serving JPEG and never fail an upload.
	ErrWebPUnavailable = errors.New("media: webp encoder unavailable")
	// ErrWebPEncode means cwebp ran but failed, timed out or returned bytes
	// that are not a WebP image.
	ErrWebPEncode = errors.New("media: webp encode failed")
)

const (
	defaultWebPQuality = 80
	defaultWebPTimeout = 10 * time.Second
	// A 1024px thumbnail stays far below this; the cap only stops a runaway
	// converter from filling memory.
	maxWebPBytes = 8 << 20
)

// WebPEncoder turns JPEG thumbnails into WebP with an external cwebp process.
// The binary is resolved once; a missing binary latches ErrWebPUnavailable so
// request paths fall back to JPEG without retrying a failed lookup per photo.
type WebPEncoder struct {
	binary  string
	quality int
	timeout time.Duration

	once sync.Once
	path string
	err  error
}

// NewWebPEncoder normalises optional config values so directly-constructed
// test/tool configs behave like config.Load defaults.
func NewWebPEncoder(binary string, quality int, timeout time.Duration) *WebPEncoder {
	if strings.TrimSpace(binary) == "" {
		binary = "cwebp"
	}
	if quality < 1 || quality > 100 {
		quality = defaultWebPQuality
	}
	if timeout <= 0 {
		timeout = defaultWebPTimeout
	}
	return &WebPEncoder{binary: binary, quality: quality, timeout: timeout}
}

// Available reports whether the encoder binary can be run. Safe for concurrent
// use; the lookup happens at most once per encoder.
func (e *WebPEncoder) Available() bool {
	if e == nil {
		return false
	}
	e.once.Do(func() {
		e.path, e.err = resolveWebPBinary(e.binary)
	})
	return e.err == nil
}

func resolveWebPBinary(name string) (string, error) {
	if filepath.IsAbs(name) {
		info, err := os.Stat(name)
		if err != nil || info.IsDir() {
			return "", fmt.Errorf("%w: %s", ErrWebPUnavailable, name)
		}
		return name, nil
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrWebPUnavailable, name)
	}
	return path, nil
}

// Encode writes the JPEG to a temp file, runs cwebp with fixed flags and reads
// the WebP back. Temp files keep the converter away from request pipes and are
// removed on every path, including timeouts and failed runs. No shell is
// involved, so the file names cannot be interpreted as commands.
func (e *WebPEncoder) Encode(ctx context.Context, jpegData []byte) ([]byte, error) {
	if len(jpegData) == 0 {
		return nil, ErrUnsupportedImage
	}
	if !e.Available() {
		return nil, ErrWebPUnavailable
	}
	dir, err := os.MkdirTemp("", "yxq-webp-*")
	if err != nil {
		return nil, fmt.Errorf("%w: create temp dir: %v", ErrWebPEncode, err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	inPath := filepath.Join(dir, "in.jpg")
	outPath := filepath.Join(dir, "out.webp")
	if err := os.WriteFile(inPath, jpegData, 0o600); err != nil {
		return nil, fmt.Errorf("%w: write input: %v", ErrWebPEncode, err)
	}

	runCtx, cancel := context.WithTimeout(baseContext(ctx), e.timeout)
	defer cancel()
	// 复用 HEIC 的 prlimit 沙箱：限制内存/CPU/文件大小，且不继承服务环境变量。
	cmd := sandboxCommand(runCtx, e.path, []string{
		"-quiet",
		"-q", strconv.Itoa(e.quality),
		"-m", "6",
		"-metadata", "none",
		inPath,
		"-o", outPath,
	}, dir)
	if err := cmd.Run(); err != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("%w: %w", ErrWebPEncode, runCtx.Err())
		}
		return nil, ErrWebPEncode
	}
	return readWebPOutput(outPath)
}

func readWebPOutput(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxWebPBytes {
		return nil, ErrWebPEncode
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 12 {
		return nil, ErrWebPEncode
	}
	if string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, ErrWebPEncode
	}
	return data, nil
}

// WebPVariantKey returns the WebP derivative key next to a JPEG thumb key.
// width<=0 is the base thumbnail: a_thumb.jpg -> a_thumb.webp; 768 becomes
// a_thumb_768.webp. Keys without .jpg/.jpeg get .webp appended.
func WebPVariantKey(base string, width int) string {
	if base == "" {
		return ""
	}
	return replaceMediaExtension(ThumbVariantKey(base, width), ".webp")
}

// WebPBaseKey maps any thumb key, including _768 width variants, back to the
// shared base WebP key so uploads and backfill write one 512 derivative.
func WebPBaseKey(thumbKey string) string {
	if thumbKey == "" {
		return ""
	}
	base := replaceMediaExtension(thumbKey, "")
	if i := strings.LastIndex(base, "_"); i > 0 {
		if _, err := strconv.Atoi(base[i+1:]); err == nil {
			base = base[:i]
		}
	}
	return base + ".webp"
}

// WebPHeroKey returns the pre-generated 420px hero WebP key next to the base
// thumb: a_thumb.jpg -> a_thumb_hero.webp.
func WebPHeroKey(thumbKey string) string {
	base := WebPBaseKey(thumbKey)
	if base == "" {
		return ""
	}
	return strings.TrimSuffix(base, ".webp") + "_hero.webp"
}

func replaceMediaExtension(key, ext string) string {
	lower := strings.ToLower(key)
	for _, suffix := range []string{".jpeg", ".jpg"} {
		if strings.HasSuffix(lower, suffix) {
			return key[:len(key)-len(suffix)] + ext
		}
	}
	return key + ext
}
