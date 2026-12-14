package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestWebPVariantKey(t *testing.T) {
	cases := []struct {
		base  string
		width int
		want  string
	}{
		{"media/1/a_thumb.jpg", 0, "media/1/a_thumb.webp"},
		{"media/1/a_thumb.jpg", 768, "media/1/a_thumb_768.webp"},
		{"media/1/a_thumb.JPEG", 1024, "media/1/a_thumb_1024.webp"},
		{"media/1/a_thumb", 768, "media/1/a_thumb_768.webp"},
		{"", 768, ""},
	}
	for _, tc := range cases {
		if got := WebPVariantKey(tc.base, tc.width); got != tc.want {
			t.Fatalf("WebPVariantKey(%q,%d)=%q want %q", tc.base, tc.width, got, tc.want)
		}
	}
}

func TestWebPBaseAndHeroKeys(t *testing.T) {
	cases := []struct {
		thumb string
		base  string
		hero  string
	}{
		{"media/1/a_thumb.jpg", "media/1/a_thumb.webp", "media/1/a_thumb_hero.webp"},
		{"media/1/a_thumb_768.jpg", "media/1/a_thumb.webp", "media/1/a_thumb_hero.webp"},
		{"media/1/a_thumb_1024.jpeg", "media/1/a_thumb.webp", "media/1/a_thumb_hero.webp"},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := WebPBaseKey(tc.thumb); got != tc.base {
			t.Fatalf("WebPBaseKey(%q)=%q want %q", tc.thumb, got, tc.base)
		}
		if got := WebPHeroKey(tc.thumb); got != tc.hero {
			t.Fatalf("WebPHeroKey(%q)=%q want %q", tc.thumb, got, tc.hero)
		}
	}
}

func TestWebPEncoderMissingBinary(t *testing.T) {
	enc := NewWebPEncoder(filepath.Join(t.TempDir(), "missing-cwebp"), 80, time.Second)
	if enc.Available() {
		t.Fatal("missing binary reported available")
	}
	if _, err := enc.Encode(context.Background(), []byte("jpeg")); !errors.Is(err, ErrWebPUnavailable) {
		t.Fatalf("err=%v want ErrWebPUnavailable", err)
	}
}

// writeFakeCWebP writes a shell stand-in that validates the fixed flags and
// copies fixture to the -o path, so the test does not need real cwebp.
func writeFakeCWebP(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cwebp")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWebPEncoderSuccessAndCleanup(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "fixture.webp")
	webpBytes := append([]byte("RIFF\x00\x00\x00\x00WEBP"), []byte("VP8 ")...)
	if err := os.WriteFile(fixture, webpBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "tmpdir")
	script := fmt.Sprintf(`[ "$1" = "-quiet" ] || exit 11
[ "$2" = "-q" ] || exit 12
[ "$3" = "80" ] || exit 13
[ "$4" = "-m" ] || exit 14
[ "$5" = "6" ] || exit 15
[ "$6" = "-metadata" ] || exit 16
[ "$7" = "none" ] || exit 17
[ -s "$8" ] || exit 18
echo "$PWD" > '%s'
cp '%s' "${10}"
`, record, fixture)
	enc := NewWebPEncoder(writeFakeCWebP(t, script), 80, 5*time.Second)
	out, err := enc.Encode(context.Background(), []byte("fake-jpeg-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, webpBytes) {
		t.Fatalf("output=%q", out)
	}
	tmpDir, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(string(bytes.TrimSpace(tmpDir))); !os.IsNotExist(err) {
		t.Fatalf("temp dir %s was not removed (err=%v)", tmpDir, err)
	}
}

func TestWebPEncoderCommandFailure(t *testing.T) {
	enc := NewWebPEncoder(writeFakeCWebP(t, "exit 7\n"), 80, time.Second)
	if _, err := enc.Encode(context.Background(), []byte("jpeg")); !errors.Is(err, ErrWebPEncode) {
		t.Fatalf("err=%v want ErrWebPEncode", err)
	}
}

func TestWebPEncoderRejectsGarbageOutput(t *testing.T) {
	enc := NewWebPEncoder(writeFakeCWebP(t, "printf 'not-a-webp' > \"${10}\"\n"), 80, time.Second)
	if _, err := enc.Encode(context.Background(), []byte("jpeg")); !errors.Is(err, ErrWebPEncode) {
		t.Fatalf("err=%v want ErrWebPEncode", err)
	}
}

func TestWebPEncoderTimeout(t *testing.T) {
	enc := NewWebPEncoder(writeFakeCWebP(t, "sleep 5\n"), 80, 100*time.Millisecond)
	start := time.Now()
	_, err := enc.Encode(context.Background(), []byte("jpeg"))
	if !errors.Is(err, ErrWebPEncode) {
		t.Fatalf("err=%v want ErrWebPEncode", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v should wrap DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
}

func TestWebPEncoderEmptyInput(t *testing.T) {
	enc := NewWebPEncoder(writeFakeCWebP(t, "exit 0\n"), 80, time.Second)
	if _, err := enc.Encode(context.Background(), nil); !errors.Is(err, ErrUnsupportedImage) {
		t.Fatalf("err=%v want ErrUnsupportedImage", err)
	}
}

func TestWebPEncoderRealCWebP(t *testing.T) {
	if _, err := exec.LookPath("cwebp"); err != nil {
		t.Skip("cwebp not installed")
	}
	src := benchImage(t, 96, 96)
	enc := NewWebPEncoder("cwebp", 80, 10*time.Second)
	out, err := enc.Encode(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) < 12 || string(out[0:4]) != "RIFF" || string(out[8:12]) != "WEBP" {
		t.Fatalf("output is not webp: %q", out[:min(16, len(out))])
	}
}
