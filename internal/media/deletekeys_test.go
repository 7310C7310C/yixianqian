package media

import (
	"reflect"
	"testing"
)

func TestMediaDeleteKeys(t *testing.T) {
	got := MediaDeleteKeys("media/7/orig.jpg", "media/7/orig_thumb.jpg")
	want := []string{
		"media/7/orig.jpg",
		"media/7/orig_thumb.jpg",
		"media/7/orig_thumb_768.jpg",
		"media/7/orig_thumb_1024.jpg",
		"media/7/orig_thumb_1280.jpg",
		"media/7/orig_thumb.webp",
		"media/7/orig_thumb_hero.webp",
		"media/7/orig_thumb_768.webp",
		"media/7/orig_thumb_1024.webp",
		"media/7/orig_thumb_1280.webp",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MediaDeleteKeys mismatch\n got: %v\nwant: %v", got, want)
	}
}

func TestMediaDeleteKeysDedupesAndSkipsEmpty(t *testing.T) {
	got := MediaDeleteKeys("same.jpg", "same.jpg")
	want := []string{
		"same.jpg",
		"same_768.jpg",
		"same_1024.jpg",
		"same_1280.jpg",
		"same.webp",
		"same_hero.webp",
		"same_768.webp",
		"same_1024.webp",
		"same_1280.webp",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MediaDeleteKeys dedupe mismatch\n got: %v\nwant: %v", got, want)
	}

	// A media row without a thumb only owns its original object.
	if got := MediaDeleteKeys("only.jpg", ""); !reflect.DeepEqual(got, []string{"only.jpg"}) {
		t.Fatalf("MediaDeleteKeys(only.jpg, \"\") = %v", got)
	}
	if got := MediaDeleteKeys("", ""); len(got) != 0 {
		t.Fatalf("MediaDeleteKeys(\"\", \"\") = %v, want empty", got)
	}
}
