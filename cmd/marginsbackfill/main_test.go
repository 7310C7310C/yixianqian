package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"testing"

	"github.com/7310C7310C/yixianqian/internal/db"
	"github.com/7310C7310C/yixianqian/internal/media"
)

type marginTestStore struct {
	objects map[string][]byte
}

func (s *marginTestStore) Put(context.Context, string, []byte, string) error { return nil }

func (s *marginTestStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	data, ok := s.objects[key]
	if !ok {
		return nil, media.ErrObjectNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *marginTestStore) Remove(context.Context, string) error { return nil }

type marginTestWriter struct {
	calls   []db.ProfilePhotoMargins
	mediaID string
	err     error
}

func (w *marginTestWriter) SetProfilePhotoMargins(_ context.Context, mediaID string, margins db.ProfilePhotoMargins) error {
	w.mediaID = mediaID
	w.calls = append(w.calls, margins)
	return w.err
}

func borderedPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			c := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
			if y < 30 || y >= 90 || x < 10 || x >= 90 {
				c = color.NRGBA{A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProcessCandidateAppliesFaceBoundsAndPersists(t *testing.T) {
	const key = "media/1/photo.png"
	store := &marginTestStore{objects: map[string][]byte{key: borderedPNG(t)}}
	writer := &marginTestWriter{}
	item := db.MarginBackfillCandidate{
		MediaID: "m1", ObjectKey: key, ContentType: "image/png",
		CenterX: 0.5, CenterY: 0.35, BoxW: 0.2, BoxH: 0.2,
	}
	if err := processCandidate(context.Background(), store, writer, t.TempDir(), item, 1<<20); err != nil {
		t.Fatalf("processCandidate: %v", err)
	}
	if len(writer.calls) != 1 || writer.mediaID != "m1" {
		t.Fatalf("writer calls = %+v media=%q", writer.calls, writer.mediaID)
	}
	got := writer.calls[0]
	// 黑边 top 0.30/right 0.10/left 0.10/bottom 0.10；框顶 0.25 把 top 限制到
	// 0.25 - 0.15*0.2 = 0.22。
	want := db.ProfilePhotoMargins{Top: 0.22, Bottom: 0.10, Left: 0.10, Right: 0.10}
	if math.Abs(got.Top-want.Top) > 1e-6 || math.Abs(got.Bottom-want.Bottom) > 1e-6 ||
		math.Abs(got.Left-want.Left) > 1e-6 || math.Abs(got.Right-want.Right) > 1e-6 {
		t.Fatalf("margins = %+v, want %+v", got, want)
	}
}

func TestProcessCandidateSkipsMissingObjectAndRow(t *testing.T) {
	item := db.MarginBackfillCandidate{MediaID: "m2", ObjectKey: "missing", ContentType: "image/jpeg"}
	store := &marginTestStore{objects: map[string][]byte{}}
	err := processCandidate(context.Background(), store, &marginTestWriter{}, t.TempDir(), item, 1<<20)
	if !errors.Is(err, errSkipCandidate) {
		t.Fatalf("missing object error = %v, want errSkipCandidate", err)
	}

	validStore := &marginTestStore{objects: map[string][]byte{"k": borderedPNG(t)}}
	item = db.MarginBackfillCandidate{
		MediaID: "m3", ObjectKey: "k", ContentType: "image/png",
		CenterX: 0.5, CenterY: 0.5, BoxW: 0.2, BoxH: 0.2,
	}
	writer := &marginTestWriter{err: db.ErrNotFound}
	err = processCandidate(context.Background(), validStore, writer, t.TempDir(), item, 1<<20)
	if !errors.Is(err, errSkipCandidate) {
		t.Fatalf("missing row error = %v, want errSkipCandidate", err)
	}
	if len(writer.calls) != 1 {
		t.Fatalf("writer calls = %d, want 1", len(writer.calls))
	}
}

func TestProcessCandidateDecodeFailureIsError(t *testing.T) {
	store := &marginTestStore{objects: map[string][]byte{"bad": []byte("not an image")}}
	writer := &marginTestWriter{}
	item := db.MarginBackfillCandidate{
		MediaID: "m4", ObjectKey: "bad", ContentType: "image/jpeg",
		CenterX: 0.5, CenterY: 0.5, BoxW: 0.2, BoxH: 0.2,
	}
	err := processCandidate(context.Background(), store, writer, t.TempDir(), item, 1<<20)
	if err == nil || errors.Is(err, errSkipCandidate) {
		t.Fatalf("decode error = %v, want non-skip failure", err)
	}
	if len(writer.calls) != 0 {
		t.Fatalf("writer should not be called on decode failure: %+v", writer.calls)
	}
}
